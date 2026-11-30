//go:build linux

package linux

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

func (f *fakeShell) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func TestPlanOverlayMapsWindowToOutput(t *testing.T) {
	win := platform.Rect{X: 300, Y: 200, W: 800, H: 600}
	m, err := planOverlay(win, platform.Rect{X: 0, Y: 0, W: 1920, H: 1080},
		[]platform.Badge{{N: 1, Box: platform.Rect{X: 10, Y: 20, W: 18, H: 16}}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Op != "show" || m.X != 300 || m.Y != 200 || m.W != 800 || m.H != 600 {
		t.Errorf("surface %+v", m)
	}
	if len(m.Badges) != 1 || m.Badges[0] != (overlayBadge{N: 1, X: 10, Y: 20, W: 18, H: 16}) {
		t.Errorf("badges %+v", m.Badges)
	}
	// A second monitor to the right: the offset is from that output.
	m, err = planOverlay(platform.Rect{X: 2220, Y: 100, W: 500, H: 400}, platform.Rect{X: 1920, Y: 0, W: 1920, H: 1080},
		[]platform.Badge{{N: 3, Box: platform.Rect{X: 5, Y: 5, W: 18, H: 16}}})
	if err != nil || m.X != 300 || m.Y != 100 {
		t.Errorf("second output: %+v %v", m, err)
	}
	// With no output known the screen origin is the output's.
	m, err = planOverlay(win, platform.Rect{}, []platform.Badge{{N: 1, Box: platform.Rect{X: 0, Y: 0, W: 18, H: 16}}})
	if err != nil || m.X != 300 || m.Y != 200 {
		t.Errorf("unknown output: %+v %v", m, err)
	}
}

func TestPlanOverlayClipsToOutput(t *testing.T) {
	out := platform.Rect{X: 0, Y: 0, W: 1000, H: 800}
	// A window hanging off the left and bottom edges: the surface is the
	// part on screen, badges move with it, and badges off it are dropped.
	m, err := planOverlay(platform.Rect{X: -100, Y: 600, W: 400, H: 400}, out, []platform.Badge{
		{N: 1, Box: platform.Rect{X: 10, Y: 10, W: 18, H: 16}},   // x -90: off screen
		{N: 2, Box: platform.Rect{X: 150, Y: 10, W: 18, H: 16}},  // on screen
		{N: 3, Box: platform.Rect{X: 150, Y: 300, W: 18, H: 16}}, // y 900: off screen
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.X != 0 || m.Y != 600 || m.W != 300 || m.H != 200 {
		t.Errorf("surface %+v", m)
	}
	if len(m.Badges) != 1 || m.Badges[0].N != 2 || m.Badges[0].X != 50 || m.Badges[0].Y != 10 {
		t.Errorf("badges %+v", m.Badges)
	}
	// Entirely off screen, or no position: an error, never a wrong place.
	if _, err := planOverlay(platform.Rect{X: 5000, Y: 0, W: 100, H: 100}, out, nil); err == nil {
		t.Error("off-screen window planned")
	}
	if _, err := planOverlay(platform.Rect{}, out, nil); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("unknown window: %v", err)
	}
}

func TestParseGeometry(t *testing.T) {
	w, o, err := parseGeometry("10,20,300,400;0,0,1920,1080")
	if err != nil || w != (platform.Rect{X: 10, Y: 20, W: 300, H: 400}) || o != (platform.Rect{W: 1920, H: 1080}) {
		t.Errorf("%+v %+v %v", w, o, err)
	}
	for _, bad := range []string{"", "1,2,3,4", "1,2,3;4,5,6,7", "a,b,c,d;1,2,3,4"} {
		if _, _, err := parseGeometry(bad); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}
}

func TestRenderBadges(t *testing.T) {
	px := renderBadges(60, 30, []overlayBadge{{N: 7, X: 5, Y: 4, W: 18, H: 16}, {N: 12, X: 30, Y: 4, W: 30, H: 16}})
	if len(px) != 60*30*4 {
		t.Fatalf("%d bytes", len(px))
	}
	alpha := func(x, y int) byte { return px[(y*60+x)*4+3] }
	if alpha(0, 0) != 0 || alpha(59, 29) != 0 || alpha(25, 25) != 0 {
		t.Error("outside the badges is not transparent")
	}
	if alpha(5, 4) == 0 || alpha(30, 4) == 0 {
		t.Error("badges are not drawn")
	}
	// Digits show up as dark ink inside the plate: more than one colour.
	seen := map[[3]byte]bool{}
	for y := 4; y < 20; y++ {
		for x := 5; x < 23; x++ {
			i := (y*60 + x) * 4
			seen[[3]byte{px[i], px[i+1], px[i+2]}] = true
		}
	}
	if len(seen) < 3 {
		t.Errorf("badge has %d colours: no digit drawn", len(seen))
	}
	// A badge outside the surface draws nothing and does not panic.
	renderBadges(10, 10, []overlayBadge{{N: 5, X: 50, Y: 50, W: 18, H: 16}, {N: 5, X: -30, Y: -30, W: 18, H: 16}})
}

// ---- the daemon side of the protocol, with a fake helper ----

// fakeHelper plays the helper on pipes: it answers like the real one, or
// fails the way a desktop without a layer shell does.
type fakeHelper struct {
	cmds    chan overlayMsg
	failing string // "", "unsupported", "other", "silent", "exit"
	stopped chan struct{}
}

func (h *fakeHelper) spawn(context.Context) (*helperProc, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h.stopped = make(chan struct{})
	go func() {
		defer func() { _ = outW.Close(); close(h.stopped) }()
		enc := json.NewEncoder(outW)
		switch h.failing {
		case "unsupported":
			_ = enc.Encode(overlayEvent{Event: "error", Error: "the compositor has no zwlr_layer_shell_v1", Unsupported: true})
			return
		case "exit":
			return
		case "silent":
			_, _ = io.Copy(io.Discard, inR)
			return
		}
		_ = enc.Encode(overlayEvent{Event: "ready"})
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var m overlayMsg
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			h.cmds <- m
			if h.failing == "other" {
				_ = enc.Encode(overlayEvent{Event: "error", Error: "the compositor closed the overlay"})
				return
			}
			_ = enc.Encode(overlayEvent{Event: "shown"})
		}
	}()
	return &helperProc{in: inW, ev: bufio.NewScanner(outR), stop: func() { _ = inW.Close(); <-h.stopped }}, nil
}

func newTestClient(h *fakeHelper) *overlayClient {
	h.cmds = make(chan overlayMsg, 8)
	return &overlayClient{spawn: h.spawn}
}

func TestOverlayClientShowAndHide(t *testing.T) {
	h := &fakeHelper{}
	c := newTestClient(h)
	m := overlayMsg{Op: "show", X: 10, Y: 20, W: 300, H: 200, Badges: []overlayBadge{{N: 1, X: 1, Y: 2, W: 18, H: 16}}}
	if err := c.show(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	got := <-h.cmds
	if got.Op != "show" || got.W != 300 || len(got.Badges) != 1 || got.Badges[0].N != 1 {
		t.Errorf("helper got %+v", got)
	}
	// A second show replaces the first helper.
	first := h.stopped
	if err := c.show(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Error("the first helper was not stopped")
	}
	c.hide()
	select {
	case <-h.stopped:
	case <-time.After(2 * time.Second):
		t.Error("hide did not stop the helper")
	}
	c.hide() // harmless twice
}

func TestOverlayClientFailures(t *testing.T) {
	m := overlayMsg{Op: "show", W: 10, H: 10}
	h := &fakeHelper{failing: "unsupported"}
	if err := newTestClient(h).show(context.Background(), m); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("no layer shell: %v", err)
	}
	h = &fakeHelper{failing: "other"}
	c := newTestClient(h)
	err := c.show(context.Background(), m)
	if err == nil || errors.Is(err, platform.ErrUnsupported) || !strings.Contains(err.Error(), "closed the overlay") {
		t.Errorf("helper error: %v", err)
	}
	h = &fakeHelper{failing: "exit"}
	if err := newTestClient(h).show(context.Background(), m); err == nil || !strings.Contains(err.Error(), "helper stopped") {
		t.Errorf("helper exit: %v", err)
	}
	// A helper that never answers is cut off by the context.
	h = &fakeHelper{failing: "silent"}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := newTestClient(h).show(ctx, m); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("silent helper: %v", err)
	}
}

// ---- the real helper against a fake compositor ----

type helperRun struct {
	in     *io.PipeWriter
	events *bufio.Scanner
	done   chan error
}

func startHelper(t *testing.T, socket string) *helperRun {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := &helperRun{in: inW, events: bufio.NewScanner(outR), done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = inW.Close() })
	go func() {
		err := runOverlayHelper(ctx, inR, outW, socket)
		_ = outW.Close()
		h.done <- err
	}()
	return h
}

func (h *helperRun) event(t *testing.T) overlayEvent {
	t.Helper()
	ch := make(chan overlayEvent, 1)
	go func() {
		if h.events.Scan() {
			var ev overlayEvent
			_ = json.Unmarshal(h.events.Bytes(), &ev)
			ch <- ev
			return
		}
		ch <- overlayEvent{Event: "eof"}
	}()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event from the helper")
		return overlayEvent{}
	}
}

func (h *helperRun) send(t *testing.T, m overlayMsg) {
	t.Helper()
	line, _ := json.Marshal(m)
	if _, err := h.in.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func TestHelperDrawsClickThroughLayerSurface(t *testing.T) {
	comp := newFakeShell(t, false)
	h := startHelper(t, comp.socket)
	if ev := h.event(t); ev.Event != "ready" {
		t.Fatalf("first event %+v", ev)
	}
	h.send(t, overlayMsg{Op: "show", X: 300, Y: 200, W: 120, H: 80,
		Badges: []overlayBadge{{N: 7, X: 10, Y: 10, W: 18, H: 16}}})
	if ev := h.event(t); ev.Event != "shown" {
		t.Fatalf("show answered %+v", ev)
	}
	comp.with(func() {
		if comp.layer != 3 || comp.namespace != "footman-numbers" {
			t.Errorf("layer %d namespace %q: want the overlay layer", comp.layer, comp.namespace)
		}
		if comp.size != [2]uint32{120, 80} || comp.anchor != 5 || comp.margin != [4]int32{200, 0, 0, 300} {
			t.Errorf("size %v anchor %d margin %v", comp.size, comp.anchor, comp.margin)
		}
		if comp.keyboard != 0 {
			t.Errorf("keyboard interactivity %d: the overlay must not take focus", comp.keyboard)
		}
		if comp.exclusive != -1 {
			t.Errorf("exclusive zone %d", comp.exclusive)
		}
		// Click-through: an input region was set, it is empty, and it was
		// set before the first commit (the one that maps the surface).
		if comp.regionAtFirst == 0 || comp.regionAtFirst != comp.inputRegion || comp.regionAdds[comp.inputRegion] != 0 {
			t.Errorf("input region %d at first commit %d, %d rectangles: want an empty region set before the first commit",
				comp.inputRegion, comp.regionAtFirst, comp.regionAdds[comp.inputRegion])
		}
		if !comp.acked || len(comp.committedAt) != 2 || comp.committedAt[0] != "bare" || comp.committedAt[1] != "buffer" {
			t.Errorf("acked %v commits %v: want a bare commit, the ack, then a buffer", comp.acked, comp.committedAt)
		}
		if comp.bufW != 120 || comp.bufH != 80 || comp.bufStride != 480 || comp.bufFormat != 0 {
			t.Errorf("buffer %dx%d stride %d format %d", comp.bufW, comp.bufH, comp.bufStride, comp.bufFormat)
		}
		alpha := func(x, y int) byte { return comp.pixels[(y*120+x)*4+3] }
		if len(comp.pixels) != 120*80*4 || alpha(10, 10) == 0 || alpha(100, 70) != 0 {
			t.Errorf("pixels: %d bytes, badge alpha %d, elsewhere %d", len(comp.pixels), alpha(10, 10), alpha(100, 70))
		}
	})

	// Showing again replaces the surface; hiding destroys it.
	h.send(t, overlayMsg{Op: "show", X: 0, Y: 0, W: 50, H: 40, Badges: []overlayBadge{{N: 2, X: 0, Y: 0, W: 18, H: 16}}})
	if ev := h.event(t); ev.Event != "shown" {
		t.Fatalf("second show %+v", ev)
	}
	h.send(t, overlayMsg{Op: "hide"})
	if ev := h.event(t); ev.Event != "hidden" {
		t.Fatalf("hide answered %+v", ev)
	}
	comp.with(func() {
		if comp.destroyed["layer"] != 2 || comp.destroyed["surface"] != 2 || comp.destroyed["buffer"] != 2 {
			t.Errorf("destroyed %v", comp.destroyed)
		}
	})
	// Closing its input ends the helper.
	_ = h.in.Close()
	select {
	case err := <-h.done:
		if err != nil {
			t.Errorf("helper ended with %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("the helper did not exit when its input closed")
	}
}

func TestHelperWithoutLayerShellIsUnsupported(t *testing.T) {
	comp := newFakeShell(t, true)
	h := startHelper(t, comp.socket)
	ev := h.event(t)
	if ev.Event != "error" || !ev.Unsupported || !strings.Contains(ev.Error, "zwlr_layer_shell_v1") {
		t.Errorf("event %+v", ev)
	}
	if err := <-h.done; !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("exit error %v", err)
	}
	// And no display at all.
	h = startHelper(t, "")
	if ev := h.event(t); ev.Event != "error" || !ev.Unsupported {
		t.Errorf("no display: %+v", ev)
	}
}

func TestHelperRejectsBadCommands(t *testing.T) {
	comp := newFakeShell(t, false)
	h := startHelper(t, comp.socket)
	h.event(t) // ready
	h.send(t, overlayMsg{Op: "show", W: 0, H: 10})
	if ev := h.event(t); ev.Event != "error" || !strings.Contains(ev.Error, "size") {
		t.Errorf("bad size: %+v", ev)
	}
	h.send(t, overlayMsg{Op: "dance"})
	if ev := h.event(t); ev.Event != "error" {
		t.Errorf("unknown op: %+v", ev)
	}
	h.send(t, overlayMsg{Op: "quit"})
	if err := <-h.done; err != nil {
		t.Errorf("quit: %v", err)
	}
}

// The platform's own methods: with an empty window and no KWin the position
// is unknown, which is unsupported rather than a wrong place.
func TestPlatformShowBadgesNeedsWindowPosition(t *testing.T) {
	h := &fakeHelper{}
	p := &Platform{overlay: newTestClient(h), windows: &Windows{bus: &bus{dial: failDial}, runtimeDir: func() string { return t.TempDir() }}}
	err := p.ShowBadges(context.Background(), platform.BadgeSet{Badges: []platform.Badge{{N: 1, Box: platform.Rect{W: 18, H: 16}}}})
	if !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("no KWin: %v", err)
	}
	// With the window known the helper is told where to draw.
	err = p.ShowBadges(context.Background(), platform.BadgeSet{
		Window: platform.Rect{X: 50, Y: 60, W: 400, H: 300},
		Badges: []platform.Badge{{N: 4, Box: platform.Rect{X: 3, Y: 4, W: 18, H: 16}}}})
	if err != nil {
		t.Fatal(err)
	}
	if m := <-h.cmds; m.X != 50 || m.Y != 60 || m.Badges[0].N != 4 || m.Badges[0].X != 3 {
		t.Errorf("helper got %+v", m)
	}
	if err := p.HideBadges(context.Background()); err != nil {
		t.Error(err)
	}
}

func failDial(...dbus.ConnOption) (*dbus.Conn, error) { return nil, errors.New("no bus") }
