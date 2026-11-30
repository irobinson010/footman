package fake

import (
	"context"
	"fmt"
	"slices"

	"github.com/irobinson010/footman/internal/platform"
)

// WindowOpCall is one WindowControl call, for tests: Op is a platform.WindowOp,
// "cycle-next", "cycle-prev", "goto-desktop" or "move-desktop".
type WindowOpCall struct {
	Op string
	// ID is the window the call acted on.
	ID string
	// N is the desktop number for the desktop calls.
	N int
}

var _ platform.WindowControl = (*Windows)(nil)

// Ops returns the WindowControl calls so far, in order.
func (w *Windows) Ops() []WindowOpCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ops)
}

// SetDesktops sets how many desktops there are (default 4).
func (w *Windows) SetDesktops(n int) {
	w.mu.Lock()
	w.desktops = n
	w.mu.Unlock()
}

// DesktopOf returns the desktop a window was moved to, or 0 if never moved.
func (w *Windows) DesktopOf(id string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.onDesk[id]
}

func (w *Windows) count() int {
	if w.desktops == 0 {
		return 4
	}
	return w.desktops
}

// target resolves "" to the active window.
func (w *Windows) target(id string) (platform.Window, error) {
	if id == "" {
		id = w.active
	}
	return w.find(id)
}

// Do implements platform.WindowControl. Close removes the window.
func (w *Windows) Do(ctx context.Context, id string, op platform.WindowOp) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ControlErr != nil {
		return w.ControlErr
	}
	win, err := w.target(id)
	if err != nil {
		return err
	}
	w.ops = append(w.ops, WindowOpCall{Op: string(op), ID: win.ID})
	if op == platform.WindowClose {
		w.windows = slices.DeleteFunc(w.windows, func(x platform.Window) bool { return x.ID == win.ID })
		if w.active == win.ID {
			w.active = ""
			if len(w.windows) > 0 {
				w.active = w.windows[0].ID
			}
		}
	}
	return nil
}

// Cycle implements platform.WindowControl: it walks the list in order.
func (w *Windows) Cycle(ctx context.Context, forward bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ControlErr != nil {
		return w.ControlErr
	}
	if len(w.windows) < 2 {
		return fmt.Errorf("fake windows: nothing to switch to: %w", platform.ErrNotFound)
	}
	i := slices.IndexFunc(w.windows, func(x platform.Window) bool { return x.ID == w.active })
	step, op := 1, "cycle-next"
	if !forward {
		step, op = len(w.windows)-1, "cycle-prev"
	}
	w.ops = append(w.ops, WindowOpCall{Op: op})
	w.active = w.windows[(i+step+len(w.windows))%len(w.windows)].ID
	return nil
}

// Desktops implements platform.WindowControl.
func (w *Windows) Desktops(ctx context.Context) (platform.Desktops, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ControlErr != nil {
		return platform.Desktops{}, w.ControlErr
	}
	cur := w.current
	if cur == 0 {
		cur = 1
	}
	return platform.Desktops{Count: w.count(), Current: cur}, nil
}

// GoToDesktop implements platform.WindowControl.
func (w *Windows) GoToDesktop(ctx context.Context, n int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ControlErr != nil {
		return w.ControlErr
	}
	if n < 1 || n > w.count() {
		return fmt.Errorf("fake windows: desktop %d: %w", n, platform.ErrRange)
	}
	w.ops = append(w.ops, WindowOpCall{Op: "goto-desktop", N: n})
	w.current = n
	return nil
}

// MoveToDesktop implements platform.WindowControl.
func (w *Windows) MoveToDesktop(ctx context.Context, id string, n int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ControlErr != nil {
		return w.ControlErr
	}
	if n < 1 || n > w.count() {
		return fmt.Errorf("fake windows: desktop %d: %w", n, platform.ErrRange)
	}
	win, err := w.target(id)
	if err != nil {
		return err
	}
	w.ops = append(w.ops, WindowOpCall{Op: "move-desktop", ID: win.ID, N: n})
	if w.onDesk == nil {
		w.onDesk = map[string]int{}
	}
	w.onDesk[win.ID] = n
	return nil
}
