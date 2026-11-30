//go:build linux

package linux

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// The numbered overlay on Linux (ADR-0068): platform.Overlay over a helper
// process that draws on a wlr-layer-shell surface. This file is the daemon
// side: the line protocol, the helper's lifetime, and the mapping from
// window coordinates to the surface. overlay_helper.go is the helper.
//
// The protocol is one JSON object per line. The daemon sends
//
//	{"op":"show","x":X,"y":Y,"w":W,"h":H,"badges":[{"n":7,"x":..,"y":..,"w":..,"h":..}]}
//	{"op":"hide"}
//	{"op":"quit"}
//
// where x and y are the surface's offset from the top-left of its output
// and the badges are relative to the surface; the helper answers with
// {"event":"ready"} once it is connected, then "shown" or "hidden" for each
// command, or {"event":"error","error":"...","unsupported":true|false}.

// overlayBadge is one badge on the wire: a number and its box relative to
// the surface.
type overlayBadge struct {
	N int `json:"n"`
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// overlayMsg is a command from the daemon to the helper.
type overlayMsg struct {
	Op     string         `json:"op"`
	X      int            `json:"x,omitempty"`
	Y      int            `json:"y,omitempty"`
	W      int            `json:"w,omitempty"`
	H      int            `json:"h,omitempty"`
	Badges []overlayBadge `json:"badges,omitempty"`
}

// overlayEvent is an answer from the helper.
type overlayEvent struct {
	Event       string `json:"event"`
	Error       string `json:"error,omitempty"`
	Unsupported bool   `json:"unsupported,omitempty"`
}

// overlayWaitTimeout is how long the daemon waits for the helper to answer.
const overlayWaitTimeout = 6 * time.Second

// planOverlay maps a badge set, whose boxes are in window coordinates, onto
// the surface the helper must create. win is the window's rectangle in
// screen (compositor) coordinates and output the rectangle of the output the
// surface will be on, in the same space; an empty output means unknown, and
// the screen origin is then taken as the output's. The surface covers the
// part of the window that is on the output; boxes outside it are dropped, and
// ones that cross its edge are clipped.
func planOverlay(win, output platform.Rect, badges []platform.Badge) (overlayMsg, error) {
	if win.Empty() {
		return overlayMsg{}, fmt.Errorf("linux overlay: the window's position is unknown: %w", platform.ErrUnsupported)
	}
	x0, y0 := win.X-output.X, win.Y-output.Y // window origin on the output
	surf := platform.Rect{X: x0, Y: y0, W: win.W, H: win.H}
	if !output.Empty() {
		surf = intersect(surf, platform.Rect{W: output.W, H: output.H})
	} else {
		surf = intersect(surf, platform.Rect{X: 0, Y: 0, W: x0 + win.W, H: y0 + win.H})
	}
	if surf.Empty() {
		return overlayMsg{}, errors.New("linux overlay: the window is not on the screen")
	}
	m := overlayMsg{Op: "show", X: surf.X, Y: surf.Y, W: surf.W, H: surf.H}
	for _, b := range badges {
		// Window to output, then to the surface.
		box := platform.Rect{X: x0 + b.Box.X - surf.X, Y: y0 + b.Box.Y - surf.Y, W: b.Box.W, H: b.Box.H}
		if !intersect(box, platform.Rect{W: surf.W, H: surf.H}).Empty() {
			m.Badges = append(m.Badges, overlayBadge{N: b.N, X: box.X, Y: box.Y, W: box.W, H: box.H}) // the surface clips it
		}
	}
	if len(m.Badges) == 0 {
		return overlayMsg{}, errors.New("linux overlay: no number is inside the window")
	}
	return m, nil
}

func intersect(a, b platform.Rect) platform.Rect {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.W, b.X+b.W), min(a.Y+a.H, b.Y+b.H)
	if x1 <= x0 || y1 <= y0 {
		return platform.Rect{}
	}
	return platform.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// helperProc is a running helper, however it was started.
type helperProc struct {
	in   io.WriteCloser
	ev   *bufio.Scanner
	stop func() // closes in and reaps the process; kills it if it is slow
}

// overlayClient owns the helper while numbers show: it starts one for each
// show and stops it on hide, so nothing outlives a numbering.
type overlayClient struct {
	// spawn starts a helper. Tests replace it with a fake.
	spawn func(ctx context.Context) (*helperProc, error)

	mu  sync.Mutex
	cur *helperProc
}

func (c *overlayClient) stopLocked() {
	if c.cur != nil {
		c.cur.stop()
		c.cur = nil
	}
}

// show starts a helper, waits for it, and has it draw m.
func (c *overlayClient) show(ctx context.Context, m overlayMsg) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
	hp, err := c.spawn(ctx)
	if err != nil {
		return err
	}
	c.cur = hp
	fail := func(err error) error {
		c.stopLocked()
		return err
	}
	if ev, err := waitEvent(ctx, hp, "ready"); err != nil {
		return fail(err)
	} else if ev.Event == "error" {
		return fail(helperError(ev))
	}
	line, _ := json.Marshal(m)
	if _, err := hp.in.Write(append(line, '\n')); err != nil {
		return fail(fmt.Errorf("linux overlay: %w", err))
	}
	ev, err := waitEvent(ctx, hp, "shown")
	if err != nil {
		return fail(err)
	}
	if ev.Event == "error" {
		return fail(helperError(ev))
	}
	return nil
}

// hide stops the helper, which takes the surface with it.
func (c *overlayClient) hide() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
}

func helperError(ev overlayEvent) error {
	if ev.Unsupported {
		return fmt.Errorf("linux overlay: %s: %w", ev.Error, platform.ErrUnsupported)
	}
	return fmt.Errorf("linux overlay: %s", ev.Error)
}

// waitEvent reads events until it sees want or an error event.
func waitEvent(ctx context.Context, hp *helperProc, want string) (overlayEvent, error) {
	type res struct {
		ev  overlayEvent
		err error
	}
	ch := make(chan res, 1)
	go func() {
		for hp.ev.Scan() {
			var ev overlayEvent
			if err := json.Unmarshal(hp.ev.Bytes(), &ev); err != nil {
				continue
			}
			if ev.Event == want || ev.Event == "error" {
				ch <- res{ev: ev}
				return
			}
		}
		err := hp.ev.Err()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		ch <- res{err: fmt.Errorf("linux overlay: the helper stopped: %w", err)}
	}()
	select {
	case r := <-ch:
		return r.ev, r.err
	case <-time.After(overlayWaitTimeout):
		return overlayEvent{}, errors.New("linux overlay: the helper did not answer in time")
	case <-ctx.Done():
		return overlayEvent{}, ctx.Err()
	}
}

// execHelper starts `<this program> overlay-helper`.
func execHelper(ctx context.Context) (*helperProc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("linux overlay: %w", err)
	}
	cmd := exec.Command(exe, "overlay-helper") //nolint:gosec // our own binary
	cmd.Stderr = nil
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("linux overlay: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("linux overlay: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("linux overlay: starting the helper: %w", err)
	}
	return &helperProc{in: in, ev: bufio.NewScanner(out), stop: func() {
		_ = in.Close() // the helper exits when its input ends
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}}, nil
}

// ShowBadges implements platform.Overlay: it places the badges on the active
// window (asking KWin where it is when s.Window is empty) and has a helper
// draw them. It returns an error wrapping platform.ErrUnsupported when the
// compositor has no layer shell or the window's position cannot be found.
func (p *Platform) ShowBadges(ctx context.Context, s platform.BadgeSet) error {
	win, output := s.Window, platform.Rect{}
	if win.Empty() {
		var err error
		if win, output, err = p.windows.ActiveGeometry(ctx); err != nil {
			return err
		}
	}
	m, err := planOverlay(win, output, s.Badges)
	if err != nil {
		return err
	}
	return p.overlay.show(ctx, m)
}

// HideBadges implements platform.Overlay.
func (p *Platform) HideBadges(context.Context) error {
	p.overlay.hide()
	return nil
}

var _ platform.Overlay = (*Platform)(nil)

// ActiveGeometry asks KWin where the active window's content is and which
// output it is on, both in compositor coordinates. Under Wayland an
// application cannot know this, so the accessibility bounds, which are
// relative to the window, need it (ADR-0068).
func (w *Windows) ActiveGeometry(ctx context.Context) (win, output platform.Rect, err error) {
	raw, err := w.run(ctx, activeGeometryScript)
	if err != nil {
		return platform.Rect{}, platform.Rect{}, err
	}
	if len(raw) != 1 {
		return platform.Rect{}, platform.Rect{}, errors.New("linux overlay: bad geometry answer from KWin")
	}
	return parseGeometry(raw[0].Geo)
}

// activeGeometryScript reports the active window's client geometry (without
// server-side decorations, which is where the application's own coordinates
// start) and its output's geometry as "x,y,w,h;x,y,w,h".
const activeGeometryScript = `
var t = workspace.activeWindow;
if (!t) { fail = true; }
else {
  var g = t.clientGeometry;
  var o = t.output ? t.output.geometry : { x: 0, y: 0, width: 0, height: 0 };
  out.push({ geo: [g.x, g.y, g.width, g.height].map(Math.round).join(",") + ";" +
                  [o.x, o.y, o.width, o.height].map(Math.round).join(",") });
}
`

// parseGeometry reads "x,y,w,h;x,y,w,h".
func parseGeometry(s string) (win, output platform.Rect, err error) {
	a, b, ok := strings.Cut(s, ";")
	if !ok {
		return win, output, fmt.Errorf("linux overlay: bad geometry %q from KWin", s)
	}
	rect := func(v string) (platform.Rect, bool) {
		f := strings.Split(v, ",")
		if len(f) != 4 {
			return platform.Rect{}, false
		}
		var n [4]int
		for i := range n {
			x, err := strconv.Atoi(f[i])
			if err != nil {
				return platform.Rect{}, false
			}
			n[i] = x
		}
		return platform.Rect{X: n[0], Y: n[1], W: n[2], H: n[3]}, true
	}
	win, ok1 := rect(a)
	output, ok2 := rect(b)
	if !ok1 || !ok2 {
		return platform.Rect{}, platform.Rect{}, fmt.Errorf("linux overlay: bad geometry %q from KWin", s)
	}
	return win, output, nil
}
