//go:build linux

package linux

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/irobinson010/footman/internal/platform"
)

// The KWin scripts behind platform.WindowControl (ADR-0064). They are written
// for the Plasma 6 scripting API: workspace.windowList(), window.minimized,
// setMaximize(), fullScreen, closeWindow(), window.desktops and
// workspace.desktops / currentDesktop. Each is a body for Windows.source, so
// it may set fail (no such window), refused (the window cannot do that) or
// range (no such desktop). Window titles are never read here.

// pickWindow finds the target window t: the one with the given internal ID,
// or the active window when id is "".
func pickWindow(id string) string {
	q, _ := json.Marshal(id)
	return `
var want = ` + string(q) + `;
var t = null;
if (want === "") { t = workspace.activeWindow; }
else {
  var all = workspace.windowList();
  for (var i = 0; i < all.length; i++) {
    if (String(all[i].internalId) === want) { t = all[i]; }
  }
}
if (!t) { fail = true; }
`
}

// opScript is the body for a state change of one window.
func opScript(id string, op platform.WindowOp) (string, bool) {
	var act string
	switch op {
	case platform.WindowMinimize:
		act = `if (t.minimizable) { t.minimized = true; } else { refused = true; }`
	case platform.WindowMaximize:
		act = `if (t.maximizable) { t.minimized = false; t.setMaximize(true, true); } else { refused = true; }`
	case platform.WindowRestore:
		act = `t.minimized = false; if (t.fullScreen) { t.fullScreen = false; } t.setMaximize(false, false);`
	case platform.WindowFullScreen:
		act = `if (t.fullScreenable) { t.minimized = false; t.fullScreen = true; } else { refused = true; }`
	case platform.WindowClose:
		act = `if (t.closeable) { t.closeWindow(); } else { refused = true; }`
	default:
		return "", false
	}
	return pickWindow(id) + "if (!fail) {\n" + act + "\n}\n", true
}

// cycleScript activates the next or previous window in the order of use:
// workspace.stackingOrder lists windows bottom to top, so the next window is
// the one least recently used and the previous is the one just under the top.
// Windows on other desktops and ones kept out of the task switcher are left
// out, as Alt+Tab leaves them out.
func cycleScript(forward bool) string {
	pick := "cand.length - 2"
	if forward {
		pick = "0"
	}
	return `
var st = workspace.stackingOrder;
var cand = [];
for (var i = 0; i < st.length; i++) {
  var x = st[i];
  if (!x.normalWindow || x.skipSwitcher) { continue; }
  if (!x.onAllDesktops && x.desktops.indexOf(workspace.currentDesktop) < 0) { continue; }
  cand.push(x);
}
if (cand.length < 2) { fail = true; }
else {
  var n = ` + pick + `;
  cand[n].minimized = false;
  workspace.activeWindow = cand[n];
}
`
}

const desktopsScript = `
var cur = 0;
for (var i = 0; i < workspace.desktops.length; i++) {
  if (workspace.desktops[i] === workspace.currentDesktop) { cur = i + 1; }
}
out.push({ n: String(workspace.desktops.length), cur: String(cur) });
`

func gotoDesktopScript(n int) string {
	return `
var n = ` + strconv.Itoa(n) + `;
if (n < 1 || n > workspace.desktops.length) { range = true; }
else { workspace.currentDesktop = workspace.desktops[n - 1]; }
`
}

func moveDesktopScript(id string, n int) string {
	return pickWindow(id) + `
var n = ` + strconv.Itoa(n) + `;
if (!fail) {
  if (n < 1 || n > workspace.desktops.length) { range = true; }
  else { t.desktops = [workspace.desktops[n - 1]]; }
}
`
}

// Do changes the window with the given ID, or the active window when id is "".
func (w *Windows) Do(ctx context.Context, id string, op platform.WindowOp) error {
	body, ok := opScript(id, op)
	if !ok {
		return fmt.Errorf("linux windows: unknown operation %q: %w", op, platform.ErrUnsupported)
	}
	_, err := w.run(ctx, body)
	return err
}

// Cycle activates the next or previous window.
func (w *Windows) Cycle(ctx context.Context, forward bool) error {
	_, err := w.run(ctx, cycleScript(forward))
	return err
}

// Desktops reports the number of virtual desktops and the shown one.
func (w *Windows) Desktops(ctx context.Context) (platform.Desktops, error) {
	raw, err := w.run(ctx, desktopsScript)
	if err != nil {
		return platform.Desktops{}, err
	}
	if len(raw) != 1 {
		return platform.Desktops{}, fmt.Errorf("linux windows: bad desktop answer from KWin")
	}
	n, _ := strconv.Atoi(raw[0].N)
	cur, _ := strconv.Atoi(raw[0].Cur)
	return platform.Desktops{Count: n, Current: cur}, nil
}

// GoToDesktop shows desktop n (1-based).
func (w *Windows) GoToDesktop(ctx context.Context, n int) error {
	_, err := w.run(ctx, gotoDesktopScript(n))
	return err
}

// MoveToDesktop moves the window to desktop n (1-based).
func (w *Windows) MoveToDesktop(ctx context.Context, id string, n int) error {
	_, err := w.run(ctx, moveDesktopScript(id, n))
	return err
}

var _ platform.WindowControl = (*Windows)(nil)
