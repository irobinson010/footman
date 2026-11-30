//go:build linux

package linux

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// Enabling and diagnosing the backend (#128, ADR-0062): the wrapper that
// gives the Linux platform the Accessibility interface, and the read-only
// reports behind `footman a11y check` and `footman status`.

// checkBudget bounds the whole bus report: apps are inspected in turn until it
// runs out, and the ones not reached are left out rather than guessed at.
const (
	checkBudget  = 3 * time.Second
	checkAppWalk = 1500 // nodes per app
)

// BusReport is what CheckBus finds on the accessibility bus.
type BusReport struct {
	// SwitchKnown and SwitchOn are org.a11y.Status.IsEnabled.
	SwitchKnown, SwitchOn bool
	// Apps are the applications on the bus, in bus order.
	Apps []AppCheck
	// Truncated is true when the time budget ran out before every app was
	// inspected.
	Truncated bool
}

// CheckBus lists the applications on the accessibility bus and, for each, its
// toolkit, window count and whether a document is in its tree. It reads roles
// and states only, never text or names, and never turns the switch on (unless
// the backend was built with a mode that does at connect).
func (a *Atspi) CheckBus(ctx context.Context) (BusReport, error) {
	var rep BusReport
	if on, err := a.tr.Enabled(ctx); err == nil {
		rep.SwitchKnown, rep.SwitchOn = true, on
	}
	if _, err := a.connect(ctx); err != nil {
		return rep, err
	}
	apps, err := a.children(ctx, a11yRegistryRoot)
	if err != nil {
		return rep, err
	}
	deadline := a.opt.Now().Add(checkBudget)
	for _, r := range apps {
		if a.opt.Now().After(deadline) || ctx.Err() != nil {
			rep.Truncated = true
			break
		}
		info := a.app(ctx, r.Bus)
		c := AppCheck{App: info.name, Toolkit: info.toolkit, OnBus: true,
			Chromium: chromiumLike(info.name, info.toolkit)}
		frames, err := a.children(ctx, info.root)
		if err == nil {
			c.Frames = len(frames)
		}
		if len(frames) > 0 {
			res := a.walk(ctx, frames, checkAppWalk, a.opt.Now().Add(400*time.Millisecond),
				func(a11yRef, a11yStates, uint32) (bool, bool) { return true, false })
			c.Document = res.sawDocument
			if c.Chromium && !c.Document && !res.truncated {
				c.Err = &NoTreeError{App: info.name, Toolkit: info.toolkit, Chromium: true, Reason: "the page content is not exposed"}
			}
		} else {
			c.Err = &NoTreeError{App: info.name, Toolkit: info.toolkit, Chromium: c.Chromium, Reason: "the application has no windows"}
		}
		rep.Apps = append(rep.Apps, c)
	}
	return rep, nil
}

// Reach counts the applications on the accessibility bus (one call; no
// walk) and reports the desktop-wide switch. It connects the backend if it is
// not connected, which in modes auto and on also sets the switch.
func (a *Atspi) Reach(ctx context.Context) (apps int, switchOn bool, err error) {
	_, cerr := a.connect(ctx)
	if on, err := a.tr.Enabled(ctx); err == nil {
		switchOn = on
	}
	if cerr != nil {
		return 0, switchOn, cerr
	}
	kids, err := a.children(ctx, a11yRegistryRoot)
	return len(kids), switchOn, err
}

// accessApp converts an AppCheck for the platform-neutral report.
func accessApp(c AppCheck) platform.AccessApp {
	out := platform.AccessApp{App: c.App, Toolkit: c.Toolkit, OnBus: c.OnBus, Frames: c.Frames,
		Document: c.Document, Chromium: c.Chromium}
	var nt *NoTreeError
	if errors.As(c.Err, &nt) {
		out.NoTree = nt.Reason
	} else if c.Err != nil {
		out.NoTree = c.Err.Error()
	}
	return out
}

// buildReport merges the bus report and the focused app's check.
func buildReport(bus BusReport, busErr error, active AppCheck, activeErr error) platform.AccessReport {
	rep := platform.AccessReport{SwitchKnown: bus.SwitchKnown, SwitchOn: bus.SwitchOn, Apps: []platform.AccessApp{}}
	if busErr != nil {
		rep.BusError = busErr.Error()
	} else {
		rep.BusUp = true
	}
	if activeErr == nil && active.App != "" {
		aa := accessApp(active)
		aa.Active = true
		rep.Active = &aa
	}
	for _, c := range bus.Apps {
		app := accessApp(c)
		if rep.Active != nil && namesMatch(c.App, rep.Active.App) {
			app.Active = true
		}
		rep.Apps = append(rep.Apps, app)
	}
	sort.SliceStable(rep.Apps, func(i, j int) bool { return rep.Apps[i].Active && !rep.Apps[j].Active })
	return rep
}

// CheckAccessibility implements platform.AccessibilityChecker. It builds a
// private backend in mode off, so it never changes the desktop-wide switch,
// and closes it again.
func (p *Platform) CheckAccessibility(ctx context.Context) (platform.AccessReport, error) {
	a := p.NewAccessibility(AtspiOptions{Mode: AccessibilityOff, PollEvery: -1})
	defer func() { _ = a.Close() }()
	return checkWith(ctx, a), nil
}

func checkWith(ctx context.Context, a *Atspi) platform.AccessReport {
	bus, busErr := a.CheckBus(ctx)
	var active AppCheck
	var activeErr error
	if busErr == nil {
		active, activeErr = a.CheckActive(ctx)
	}
	return buildReport(bus, busErr, active, activeErr)
}

// accessiblePlatform is the Linux platform plus the AT-SPI backend. It embeds
// both, so every optional extension of *Platform is kept and the Accessibility
// interface is added.
type accessiblePlatform struct {
	*Platform
	*Atspi
}

var (
	_ platform.Platform             = (*accessiblePlatform)(nil)
	_ platform.Accessibility        = (*accessiblePlatform)(nil)
	_ platform.SystemInfo           = (*accessiblePlatform)(nil)
	_ platform.Notifications        = (*accessiblePlatform)(nil)
	_ platform.AccessibilityReach   = (*accessiblePlatform)(nil)
	_ platform.AccessibilityChecker = (*accessiblePlatform)(nil)
)

// Reach implements platform.AccessibilityReach with a private backend in mode
// off, so asking for the status never turns the switch on.
func (p *accessiblePlatform) Reach(ctx context.Context) (int, bool, error) {
	a := p.NewAccessibility(AtspiOptions{Mode: AccessibilityOff, PollEvery: -1})
	defer func() { _ = a.Close() }()
	return a.Reach(ctx)
}

// Close closes the backend first (restoring the accessibility switch if it
// was set), then the platform.
func (p *accessiblePlatform) Close() error { return errors.Join(p.Atspi.Close(), p.Platform.Close()) }

// WithAccessibility implements platform.AccessibilityProvider. Mode "off"
// returns p itself. Mode "on" connects in the background right away, so the
// session-wide switch is set before the owner starts other apps; "auto"
// waits for the first hands-free command.
func (p *Platform) WithAccessibility(o platform.AccessibilityOptions) platform.Platform {
	mode := AccessibilityMode(o.Mode)
	if mode == AccessibilityOff {
		return p
	}
	a := p.NewAccessibility(AtspiOptions{Mode: mode, Sensitive: o.Sensitive})
	if mode == AccessibilityOn {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = a.connect(ctx)
		}()
	}
	return &accessiblePlatform{Platform: p, Atspi: a}
}
