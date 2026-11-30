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
	"sync"
	"syscall"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// The overlay helper (ADR-0068): a separate process, `footman overlay-helper`,
// that owns the Wayland surface of the numbered overlay. It speaks the
// line protocol of overlay.go on stdin and stdout, draws badges on one
// wlr-layer-shell surface with the pure-Go client of input_wayland.go, and
// exits when its stdin closes, so a daemon that dies takes the overlay with
// it. The surface is click-through (an empty input region) and never takes
// the keyboard.

// The Wayland objects and opcodes of the protocols the helper uses.
const (
	wlCompositorCreateSurface = 0
	wlCompositorCreateRegion  = 1

	wlSurfaceDestroy        = 0
	wlSurfaceAttach         = 1
	wlSurfaceSetInputRegion = 5
	wlSurfaceCommit         = 6
	wlSurfaceDamageBuffer   = 9

	wlRegionDestroy = 0

	wlShmCreatePool      = 0
	wlShmPoolCreateBuf   = 0
	wlShmPoolDestroy     = 1
	wlBufferDestroy      = 0
	wlShmFormatARGB8888  = 0
	layerShellGetSurface = 0

	layerSurfaceSetSize         = 0
	layerSurfaceSetAnchor       = 1
	layerSurfaceSetExclusive    = 2
	layerSurfaceSetMargin       = 3
	layerSurfaceSetKeyboard     = 4
	layerSurfaceAckConfigure    = 6
	layerSurfaceDestroy         = 7
	layerSurfaceEventConfigure  = 0
	layerSurfaceEventClosed     = 1
	layerOverlay                = 3
	anchorTop, anchorLeft       = 1, 4
	keyboardNone                = 0
	overlayNamespace            = "footman-numbers"
	overlayConfigureWait        = 3 * time.Second
	overlayMaxPixels            = 8192 * 8192
	overlayLayerShellMinVersion = 1
)

// RunOverlayHelper is the body of `footman overlay-helper`: it reads
// commands from in, writes events to out, and returns when in closes or ctx
// ends.
func RunOverlayHelper(ctx context.Context, in io.Reader, out io.Writer) error {
	return runOverlayHelper(ctx, in, out, waylandSocket())
}

// overlayErrUnsupported marks an event as "this desktop cannot do it".
type overlayEmit struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (e *overlayEmit) send(ev overlayEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.enc.Encode(ev)
}

func runOverlayHelper(ctx context.Context, in io.Reader, out io.Writer, socket string) error {
	em := &overlayEmit{enc: json.NewEncoder(out)}
	h := &overlayHelper{em: em}
	defer h.close()
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := h.connect(cctx, socket)
	cancel()
	if err != nil {
		em.send(overlayEvent{Event: "error", Error: err.Error(), Unsupported: errors.Is(err, platform.ErrUnsupported)})
		return err
	}
	em.send(overlayEvent{Event: "ready"})
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lines := make(chan string)
	go func() {
		defer close(lines)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-h.conn.done:
			return h.conn.failed()
		case line, ok := <-lines:
			if !ok {
				return nil
			}
			var m overlayMsg
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				em.send(overlayEvent{Event: "error", Error: "bad command: " + err.Error()})
				continue
			}
			switch m.Op {
			case "show":
				sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
				err := h.show(sctx, m)
				scancel()
				if err != nil {
					em.send(overlayEvent{Event: "error", Error: err.Error(), Unsupported: errors.Is(err, platform.ErrUnsupported)})
					continue
				}
				em.send(overlayEvent{Event: "shown"})
			case "hide":
				hctx, hcancel := context.WithTimeout(ctx, 3*time.Second)
				_ = h.hide(hctx)
				hcancel()
				em.send(overlayEvent{Event: "hidden"})
			case "quit":
				return nil
			default:
				em.send(overlayEvent{Event: "error", Error: "unknown op " + m.Op})
			}
		}
	}
}

// overlayHelper holds the connection and the objects of the one surface.
type overlayHelper struct {
	em   *overlayEmit
	conn *wlConn

	compositor, shm, layerShell uint32

	// The surface that is up, if any.
	surface, layer, pool, buffer uint32
	configure                    chan [3]uint32
	closed                       chan struct{}
}

func (h *overlayHelper) connect(ctx context.Context, socket string) error {
	w, err := dialWayland(ctx, socket)
	if err != nil {
		return fmt.Errorf("%w: %w", platform.ErrUnsupported, err)
	}
	h.conn = w
	need := func(iface string, ver uint32) (uint32, error) {
		g, ok := w.global(iface)
		if !ok {
			return 0, fmt.Errorf("the compositor has no %s: %w", iface, platform.ErrUnsupported)
		}
		id, _, err := w.bind(g, ver)
		return id, err
	}
	if h.compositor, err = need("wl_compositor", 4); err != nil {
		return err
	}
	if h.shm, err = need("wl_shm", 1); err != nil {
		return err
	}
	if h.layerShell, err = need("zwlr_layer_shell_v1", overlayLayerShellMinVersion); err != nil {
		return err
	}
	return w.roundtrip(ctx)
}

func (h *overlayHelper) close() {
	if h.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = h.hide(ctx)
		cancel()
		h.conn.close()
	}
}

// hide destroys the surface, if there is one.
func (h *overlayHelper) hide(ctx context.Context) error {
	w := h.conn
	if h.layer == 0 {
		return nil
	}
	var errs []error
	send := func(obj uint32, op uint16) {
		errs = append(errs, w.send(obj, op, nil))
	}
	send(h.layer, layerSurfaceDestroy)
	send(h.surface, wlSurfaceDestroy)
	if h.buffer != 0 {
		send(h.buffer, wlBufferDestroy)
	}
	h.layer, h.surface, h.buffer, h.pool = 0, 0, 0, 0
	errs = append(errs, w.roundtrip(ctx))
	return errors.Join(errs...)
}

// show replaces the surface with a new one for m.
func (h *overlayHelper) show(ctx context.Context, m overlayMsg) error {
	if m.W <= 0 || m.H <= 0 || m.W*m.H > overlayMaxPixels {
		return fmt.Errorf("bad overlay size %dx%d", m.W, m.H)
	}
	if err := h.hide(ctx); err != nil {
		return err
	}
	w := h.conn
	u := func(v int) []byte { return wlUint(uint32(int32(v))) }

	// A click-through surface: an empty input region.
	region, surface, layer := w.newID(), w.newID(), w.newID()
	h.configure = make(chan [3]uint32, 4)
	h.closed = make(chan struct{})
	configure, closed := h.configure, h.closed
	w.handle(layer, func(op uint16, body []byte, _ func() int) {
		r := wlReader{b: body}
		switch op {
		case layerSurfaceEventConfigure:
			select {
			case configure <- [3]uint32{r.uint(), r.uint(), r.uint()}:
			default:
			}
		case layerSurfaceEventClosed:
			select {
			case <-closed:
			default:
				close(closed)
			}
		}
	})
	steps := []error{
		w.send(h.compositor, wlCompositorCreateRegion, nil, wlUint(region)),
		w.send(h.compositor, wlCompositorCreateSurface, nil, wlUint(surface)),
		w.send(surface, wlSurfaceSetInputRegion, nil, wlUint(region)),
		w.send(region, wlRegionDestroy, nil),
		w.send(h.layerShell, layerShellGetSurface, nil, wlUint(layer), wlUint(surface), wlUint(0), wlUint(layerOverlay), wlString(overlayNamespace)),
		w.send(layer, layerSurfaceSetSize, nil, u(m.W), u(m.H)),
		w.send(layer, layerSurfaceSetAnchor, nil, wlUint(anchorTop|anchorLeft)),
		w.send(layer, layerSurfaceSetExclusive, nil, u(-1)),
		w.send(layer, layerSurfaceSetMargin, nil, u(m.Y), u(0), u(0), u(m.X)),
		w.send(layer, layerSurfaceSetKeyboard, nil, wlUint(keyboardNone)),
		w.send(surface, wlSurfaceCommit, nil),
	}
	h.surface, h.layer = surface, layer
	if err := errors.Join(steps...); err != nil {
		return err
	}
	var cfg [3]uint32
	select {
	case cfg = <-configure:
	case <-closed:
		return errors.New("the compositor closed the overlay")
	case <-w.done:
		return w.failed()
	case <-time.After(overlayConfigureWait):
		return errors.New("the compositor did not configure the overlay")
	case <-ctx.Done():
		return ctx.Err()
	}
	// The compositor may size the surface itself; keep ours.
	pixels := renderBadges(m.W, m.H, m.Badges)
	fd, err := shmFile(pixels)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(fd) }()
	pool, buffer := w.newID(), w.newID()
	fdp := fd
	steps = []error{
		w.send(layer, layerSurfaceAckConfigure, nil, wlUint(cfg[0])),
		w.send(h.shm, wlShmCreatePool, &fdp, wlUint(pool), wlUint(uint32(len(pixels)))),
		w.send(pool, wlShmPoolCreateBuf, nil, wlUint(buffer), u(0), u(m.W), u(m.H), u(4*m.W), wlUint(wlShmFormatARGB8888)),
		w.send(pool, wlShmPoolDestroy, nil),
		w.send(surface, wlSurfaceAttach, nil, wlUint(buffer), u(0), u(0)),
		w.send(surface, wlSurfaceDamageBuffer, nil, u(0), u(0), u(m.W), u(m.H)),
		w.send(surface, wlSurfaceCommit, nil),
	}
	h.buffer = buffer
	if err := errors.Join(steps...); err != nil {
		return err
	}
	return w.roundtrip(ctx)
}

// shmFile returns a file descriptor for an unlinked file holding pixels, for
// wl_shm.create_pool. The caller closes it.
func shmFile(pixels []byte) (int, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	f, err := os.CreateTemp(dir, "footman-overlay-")
	if err != nil {
		return -1, fmt.Errorf("overlay buffer: %w", err)
	}
	_ = os.Remove(f.Name())
	if _, err := f.Write(pixels); err != nil {
		_ = f.Close()
		return -1, fmt.Errorf("overlay buffer: %w", err)
	}
	fd, err := syscall.Dup(int(f.Fd()))
	_ = f.Close()
	if err != nil {
		return -1, fmt.Errorf("overlay buffer: %w", err)
	}
	return fd, nil
}
