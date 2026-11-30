package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/platform"
)

// Screen control wiring (ADR-0046 section 2, ADR-0062). With
// handsfree.accessibility "off" (the default) the platform is used as it is,
// so it does not implement platform.Accessibility and the hands-free tools
// stay out of the tool list. Otherwise the platform is replaced by one that
// carries the accessibility backend, with the sensitive-field guard from the
// config injected. The key takes effect at start (ADR-0062), so the mode is
// read once; the guard follows live changes to the secret words and denied
// apps.

// withAccessibility returns p with the accessibility backend when the config
// asks for it and the platform can provide one.
func withAccessibility(p platform.Platform, current func() *config.Config, logf func(string, ...any)) platform.Platform {
	mode := current().String(install.ConfigKeyAccessibility)
	if mode == "" || mode == "off" {
		return p
	}
	prov, ok := p.(platform.AccessibilityProvider)
	if !ok {
		logf("accessibility: handsfree.accessibility = %s, but this platform has no accessibility backend", mode)
		return p
	}
	logf("accessibility: screen control on (mode %s)", mode)
	return prov.WithAccessibility(platform.AccessibilityOptions{Mode: mode, Sensitive: liveGuard(current)})
}

// liveGuard is permissions.Guard.SensitiveElement over the current config,
// rebuilt only when the config changes.
func liveGuard(current func() *config.Config) func(app, role, name string) bool {
	var mu sync.Mutex
	var cfg *config.Config
	var g *permissions.Guard
	return func(app, role, name string) bool {
		mu.Lock()
		if c := current(); c != cfg || g == nil {
			cfg, g = c, permissions.NewGuard(c)
		}
		guard := g
		mu.Unlock()
		return guard.SensitiveElement(app, role, name)
	}
}

// accessibilityStatus is the status line for `footman status`: off, or the
// mode with how many apps are reachable and which Chromium based apps still
// lack the launch flag. It never changes the desktop switch.
func accessibilityStatus(p platform.Platform, current func() *config.Config, env install.A11yEnv) func(context.Context) string {
	mode := current().String(install.ConfigKeyAccessibility)
	return func(ctx context.Context) string {
		if mode == "" || mode == "off" {
			return "off (turn on with `footman a11y enable`)"
		}
		parts := []string{mode}
		r, ok := p.(platform.AccessibilityReach)
		if !ok {
			return mode + ", not available on this desktop"
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		n, on, err := r.Reach(rctx)
		switch {
		case err != nil:
			parts = append(parts, "accessibility bus not reachable")
		case !on:
			parts = append(parts, "desktop switch off until you use it")
		default:
			parts = append(parts, fmt.Sprintf("%d apps reachable", n))
		}
		if names := install.Unflagged(env); len(names) > 0 {
			parts = append(parts, "Chromium without the flag: "+strings.Join(names, ", ")+" (run `footman a11y enable`)")
		}
		return strings.Join(parts, ", ")
	}
}
