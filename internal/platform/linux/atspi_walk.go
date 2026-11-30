//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// Tree walks: finding the focused element when no focus event has been seen
// (AT-SPI has no "get focused" call), and listing the actionable elements of
// the active window. Both are bounded by a node count and a deadline.

const (
	// findNodes and findTime bound the search for the focused element.
	findNodes = 2000
	findTime  = 500 * time.Millisecond
	// actionableNodes bounds how many nodes Actionable visits.
	actionableNodes = 4000
)

// walkResult says how a walk ended.
type walkResult struct {
	visited     int
	truncated   bool // stopped at the node or time bound
	sawDocument bool // a document role was reached (a page tree exists)
}

// walkVisit is called for each showing node in reading order (parents before
// children, siblings in order). It returns whether to descend and whether to
// stop the walk.
type walkVisit func(ref a11yRef, st a11yStates, role uint32) (descend, stop bool)

// walk walks the trees under roots depth first, so the visit order is the
// reading order. Nodes that are not showing are skipped with their subtrees,
// except the roots themselves. A node that vanished is skipped.
func (a *Atspi) walk(ctx context.Context, roots []a11yRef, maxNodes int, deadline time.Time, visit walkVisit) walkResult {
	var res walkResult
	type item struct {
		ref  a11yRef
		root bool
	}
	stack := make([]item, 0, 64)
	for i := len(roots) - 1; i >= 0; i-- {
		stack = append(stack, item{roots[i], true})
	}
	for len(stack) > 0 {
		if ctx.Err() != nil || res.visited >= maxNodes || a.opt.Now().After(deadline) {
			res.truncated = true
			return res
		}
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		st, err := a.states(ctx, it.ref)
		if err != nil || st.has(stDefunct) {
			continue
		}
		if !it.root && !st.has(stShowing) {
			continue
		}
		role, err := a.role(ctx, it.ref)
		if err != nil {
			continue
		}
		res.visited++
		switch mapRole(role, st) {
		case platform.RoleDocument:
			res.sawDocument = true
		}
		descend, stop := visit(it.ref, st, role)
		if stop {
			return res
		}
		if !descend {
			continue
		}
		kids, err := a.children(ctx, it.ref)
		if err != nil {
			continue
		}
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, item{kids[i], false})
		}
	}
	return res
}

// target is the application and frames of the active window.
type target struct {
	win    platform.Window
	app    appInfo
	frames []a11yRef
}

// activeTarget finds the AT-SPI application for the active window (by
// process, then by name) and its active frame(s). It reports NoTreeError when
// the application is not on the accessibility bus or has no window.
func (a *Atspi) activeTarget(ctx context.Context) (target, error) {
	if a.opt.ActiveWindow == nil {
		return target{}, fmt.Errorf("linux atspi: no way to find the active window: %w", platform.ErrUnsupported)
	}
	win, err := a.opt.ActiveWindow(ctx)
	if err != nil {
		return target{}, err
	}
	apps, err := a.children(ctx, a11yRegistryRoot)
	if err != nil {
		return target{}, err
	}
	var byName *appInfo
	var found *appInfo
	for _, r := range apps {
		info := a.app(ctx, r.Bus)
		if win.PID != 0 && info.pid == win.PID {
			found = &info
			break
		}
		if byName == nil && namesMatch(info.name, win.App) {
			i := info
			byName = &i
		}
	}
	if found == nil {
		found = byName
	}
	if found == nil {
		return target{}, &NoTreeError{App: win.App, Reason: "not on the accessibility bus", Chromium: chromiumLike(win.App)}
	}
	t := target{win: win, app: *found}
	kids, err := a.children(ctx, found.root)
	if err != nil {
		return target{}, err
	}
	var frames []a11yRef
	for _, k := range kids {
		if st, err := a.states(ctx, k); err == nil && st.has(stActive) {
			frames = append(frames, k)
		}
	}
	if len(frames) == 0 {
		frames = kids
	}
	if len(frames) == 0 {
		return target{}, &NoTreeError{App: win.App, Toolkit: found.toolkit, Reason: "the application has no windows",
			Chromium: chromiumLike(win.App, found.name, found.toolkit)}
	}
	t.frames = frames
	return t, nil
}

// namesMatch compares an AT-SPI application name with a window's app id, both
// loosely: "konsole" matches "org.kde.konsole".
func namesMatch(atspi, winApp string) bool {
	x, y := squashName(atspi), squashName(winApp)
	if x == "" || y == "" {
		return false
	}
	return x == y || strings.Contains(y, x) || strings.Contains(x, y)
}

func squashName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// noPageTree is the error for a Chromium-like app whose frame holds browser
// chrome but no page document: renderer accessibility is off.
func noPageTree(t target) error {
	return &NoTreeError{App: t.win.App, Toolkit: t.app.toolkit, Chromium: true,
		Reason: "the page content is not exposed"}
}

// searchFocused walks the active window for the element with the focused
// state. It returns ErrNotFound when the tree is there but nothing in it has
// focus, and NoTreeError when there is no usable tree.
func (a *Atspi) searchFocused(ctx context.Context) (platform.Element, error) {
	t, err := a.activeTarget(ctx)
	if err != nil {
		return platform.Element{}, err
	}
	var found a11yRef
	var foundSt a11yStates
	var foundRole uint32
	res := a.walk(ctx, t.frames, findNodes, a.opt.Now().Add(findTime), func(ref a11yRef, st a11yStates, role uint32) (bool, bool) {
		if st.has(stFocused) {
			found, foundSt, foundRole = ref, st, role
			return false, true
		}
		return true, false
	})
	if found == (a11yRef{}) {
		if !res.truncated && !res.sawDocument && chromiumLike(t.win.App, t.app.name, t.app.toolkit) {
			return platform.Element{}, noPageTree(t)
		}
		return platform.Element{}, fmt.Errorf("linux atspi: no focused element in %s: %w", t.win.App, platform.ErrNotFound)
	}
	el, err := a.describeWith(ctx, found, foundSt, foundRole)
	if err != nil {
		return el, err
	}
	el.Window = t.win.ID
	return el, nil
}

// Actionable implements platform.Accessibility.
func (a *Atspi) Actionable(ctx context.Context, q platform.ActionableQuery) (platform.ActionableResult, error) {
	if q.Max <= 0 {
		q.Max = platform.DefaultActionableMax
	}
	if q.Timeout <= 0 {
		q.Timeout = platform.DefaultActionableTimeout
	}
	t, err := a.activeTarget(ctx)
	if err != nil {
		return platform.ActionableResult{}, err
	}
	if a.isSensitive(t.app.name, platform.RoleApp, "") {
		return platform.ActionableResult{}, fmt.Errorf("linux atspi: %w", platform.ErrSensitive)
	}
	var out platform.ActionableResult
	res := a.walk(ctx, t.frames, actionableNodes, a.opt.Now().Add(q.Timeout), func(ref a11yRef, st a11yStates, role uint32) (bool, bool) {
		if !mapRole(role, st).IsActionable() || !st.has(stShowing) || !st.portable().Has(platform.StateEnabled) {
			return true, false
		}
		el, err := a.describeWith(ctx, ref, st, role)
		if err != nil || el.Sensitive {
			return false, false
		}
		el.Window = t.win.ID
		out.Elements = append(out.Elements, el)
		if len(out.Elements) >= q.Max {
			out.Truncated = true
			return false, true
		}
		return true, false
	})
	if res.truncated {
		out.Truncated = true
	}
	if len(out.Elements) == 0 && !res.truncated && !res.sawDocument && chromiumLike(t.win.App, t.app.name, t.app.toolkit) {
		return out, noPageTree(t)
	}
	return out, nil
}

// AppCheck is what CheckActive reports about the active window's application,
// for diagnostics (`footman a11y check`, #128).
type AppCheck struct {
	// App is the window's app id and Toolkit the AT-SPI toolkit name.
	App, Toolkit string
	// OnBus is false when the app is not on the accessibility bus.
	OnBus bool
	// Frames is how many top-level windows the app exposes.
	Frames int
	// Document is true when a document (page, file) is in the tree.
	Document bool
	// Chromium is true for Chromium and Electron based apps.
	Chromium bool
	// Err is a NoTreeError when there is no usable tree.
	Err error
}

// CheckActive inspects the active window's application. The walk is bounded
// like Actionable's. It reads roles and states only, never text or names.
func (a *Atspi) CheckActive(ctx context.Context) (AppCheck, error) {
	t, err := a.activeTarget(ctx)
	var nt *NoTreeError
	if errors.As(err, &nt) {
		return AppCheck{App: nt.App, Toolkit: nt.Toolkit, Chromium: nt.Chromium, OnBus: nt.Reason != "not on the accessibility bus", Err: err}, nil
	}
	if err != nil {
		return AppCheck{}, err
	}
	res := a.walk(ctx, t.frames, actionableNodes, a.opt.Now().Add(platform.DefaultActionableTimeout*2), func(a11yRef, a11yStates, uint32) (bool, bool) {
		return true, false
	})
	c := AppCheck{App: t.win.App, Toolkit: t.app.toolkit, OnBus: true, Frames: len(t.frames), Document: res.sawDocument,
		Chromium: chromiumLike(t.win.App, t.app.name, t.app.toolkit)}
	if c.Chromium && !res.truncated && !res.sawDocument {
		c.Err = noPageTree(t)
	}
	return c, nil
}
