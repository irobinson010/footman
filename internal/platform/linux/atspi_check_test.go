//go:build linux

package linux

import (
	"errors"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/platform"
)

func TestCheckBusReportsAppsWithoutText(t *testing.T) {
	x := newFixture(t, nil)
	x.f.enabled = true
	x.kate()
	root := x.f.addApp(":1.60", "brave-browser", "Chromium", 600, unitRunes)
	fr := x.f.add(root, roleFrame, "SECRET-TITLE", []int{stShowing, stActive})
	x.f.add(fr, rolePanel, "SECRET-TOOLBAR", []int{stShowing, stEnabled})
	root2 := x.f.addApp(":1.61", "code", "Chromium", 601, unitRunes)
	fr2 := x.f.add(root2, roleFrame, "VS", []int{stShowing, stActive})
	x.f.add(fr2, roleDocWeb, "page", []int{stShowing, stEnabled}, "Text")
	x.f.addApp(":1.62", "dolphin", "Qt", 602, unitUTF16) // no windows
	x.setWindow(platform.Window{ID: "w6", App: "brave-browser", PID: 600})

	rep := checkWith(bg(), x.a)
	if !rep.BusUp || !rep.SwitchKnown || !rep.SwitchOn {
		t.Fatalf("report = %+v", rep)
	}
	by := map[string]platform.AccessApp{}
	for _, a := range rep.Apps {
		by[a.App] = a
	}
	if len(rep.Apps) != 4 {
		t.Fatalf("apps = %+v", rep.Apps)
	}
	if b := by["brave-browser"]; !b.Chromium || b.Document || b.NoTree == "" || !b.Active || b.Frames != 1 {
		t.Errorf("brave = %+v", b)
	}
	if rep.Apps[0].App != "brave-browser" {
		t.Errorf("active app is not first: %+v", rep.Apps[0])
	}
	if c := by["code"]; !c.Chromium || !c.Document || c.NoTree != "" {
		t.Errorf("code = %+v", c)
	}
	if d := by["dolphin"]; d.Frames != 0 || d.NoTree == "" {
		t.Errorf("dolphin = %+v", d)
	}
	if k := by["kate"]; k.Toolkit != "Qt" || k.NoTree != "" {
		t.Errorf("kate = %+v", k)
	}
	if rep.Active == nil || rep.Active.App != "brave-browser" {
		t.Errorf("active = %+v", rep.Active)
	}
	// Nothing in the report may carry a name or text.
	if s := strings.Join([]string{rep.Active.App, rep.BusError}, ""); strings.Contains(s, "SECRET") {
		t.Errorf("leak: %s", s)
	}
	if got := x.f.setCalls; len(got) != 0 {
		t.Errorf("check changed the switch: %v", got)
	}
}

func TestCheckBusModeOffNeverSetsSwitch(t *testing.T) {
	x := newFixture(t, func(o *AtspiOptions) { o.Mode = AccessibilityOff })
	x.kate()
	rep := checkWith(bg(), x.a)
	if !rep.BusUp || !rep.SwitchKnown || rep.SwitchOn {
		t.Fatalf("report = %+v", rep)
	}
	if len(x.f.setCalls) != 0 {
		t.Errorf("setCalls = %v", x.f.setCalls)
	}
}

func TestCheckBusNoBus(t *testing.T) {
	x := newFixture(t, func(o *AtspiOptions) { o.Mode = AccessibilityOff })
	x.f.dialErr = errors.New("no bus")
	rep := checkWith(bg(), x.a)
	if rep.BusUp || rep.BusError == "" || rep.Active != nil || len(rep.Apps) != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestReachableApps(t *testing.T) {
	x := newFixture(t, nil)
	x.kate()
	x.f.addApp(":1.60", "brave-browser", "Chromium", 600, unitRunes)
	n, on, err := x.a.Reach(bg())
	if err != nil || n != 2 || !on { // auto mode turns the switch on when it connects
		t.Fatalf("Reach = %d, %v, %v", n, on, err)
	}
}

func TestWithAccessibilityModes(t *testing.T) {
	p := newPlatform(nil, nil)
	if got := p.WithAccessibility(platform.AccessibilityOptions{Mode: "off"}); got != platform.Platform(p) {
		t.Errorf("off should return the platform itself, got %T", got)
	}
	got := p.WithAccessibility(platform.AccessibilityOptions{Mode: "auto"})
	if _, ok := got.(platform.Accessibility); !ok {
		t.Fatalf("auto: %T has no Accessibility", got)
	}
	if _, ok := got.(platform.SystemInfo); !ok {
		t.Errorf("auto: SystemInfo lost")
	}
	if _, ok := got.(platform.Notifications); !ok {
		t.Errorf("auto: Notifications lost")
	}
	if _, ok := got.(platform.AccessibilityReach); !ok {
		t.Errorf("auto: no AccessibilityReach")
	}
	// The plain platform does not implement Accessibility: the interface only
	// appears when the key is on.
	if _, ok := platform.Platform(p).(platform.Accessibility); ok {
		t.Error("plain Platform implements Accessibility")
	}
}
