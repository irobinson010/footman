//go:build linux && atspi_live

package linux

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// Read-only checks of the AT-SPI backend against the live accessibility bus
// (issue #117, the owner's check). Not run by CI or by agents. The session
// guard (ADR-0031) refuses the real session unless the integration tag is also
// set, so run it on the desktop with both tags:
//
//	go test -tags 'atspi_live integration' -count=1 -v -run TestLiveAccessibility ./internal/platform/linux/
//
// Focus the app under test within the delay (FOOTMAN_ATSPI_DELAY, a Go
// duration, default 8s). It prints roles, capabilities and lengths, never text
// or names, and does not edit, press or focus anything. It leaves
// org.a11y.Status alone (mode off).
//
// For the offset check, type exactly: a, a grinning-face emoji, b into a
// scratch field first. TextLen should print 3 in GTK, Qt and Chromium alike,
// and "offset unit" says what the toolkit counted in.
func TestLiveAccessibility(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	a := p.NewAccessibility(AtspiOptions{Mode: AccessibilityOff})
	defer a.Close()

	delay := 8 * time.Second
	if d, err := time.ParseDuration(os.Getenv("FOOTMAN_ATSPI_DELAY")); err == nil {
		delay = d
	}
	t.Logf("focus the app under test now; reading in %v", delay)
	time.Sleep(delay)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	chk, err := a.CheckActive(ctx)
	t.Logf("CheckActive: app=%q toolkit=%q onBus=%v frames=%d document=%v chromium=%v tree-err=%v err=%v",
		chk.App, chk.Toolkit, chk.OnBus, chk.Frames, chk.Document, chk.Chromium, chk.Err, err)

	el, err := a.Focused(ctx)
	if err != nil {
		t.Fatalf("Focused: %v", err)
	}
	t.Logf("focused: role=%s caps=%b states=%b sensitive=%v bounds=%+v", el.Role, el.Caps, el.States, el.Sensitive, el.Bounds)
	if !el.Sensitive && el.Caps.Has(platform.CapText) {
		n, err := a.TextLen(ctx, el.Ref)
		t.Logf("TextLen (runes) = %d, err = %v", n, err)
		if c, err := a.Caret(ctx, el.Ref); err == nil {
			t.Logf("caret = %d", c)
		}
		if s, ok, err := a.Selection(ctx, el.Ref); err == nil {
			t.Logf("selection = %v (selected=%v)", s, ok)
		}
		if ref, err := parseElementRef(el.Ref); err == nil {
			t.Logf("offset unit for %s: %v", ref.Bus, a.units.get(ref.Bus))
		}
	}
	res, err := a.Actionable(ctx, platform.ActionableQuery{})
	t.Logf("Actionable: %d elements truncated=%v err=%v", len(res.Elements), res.Truncated, err)
}
