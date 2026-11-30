package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

// plainPlat hides every optional extension of the platform it wraps, as the
// Linux platform does while handsfree.accessibility is off.
type plainPlat struct{ platform.Platform }

// provPlat can add accessibility, like the Linux platform.
type provPlat struct {
	plainPlat
	got    platform.AccessibilityOptions
	report platform.AccessReport
	reach  func() (int, bool, error)
}

type accPlat struct {
	*provPlat
	platform.Accessibility
}

func (p *provPlat) WithAccessibility(o platform.AccessibilityOptions) platform.Platform {
	p.got = o
	return &accPlat{provPlat: p, Accessibility: fake.NewAccessibility()}
}

func (p *provPlat) CheckAccessibility(context.Context) (platform.AccessReport, error) {
	return p.report, nil
}

func (p *provPlat) Reach(context.Context) (int, bool, error) { return p.reach() }

func newProv(t *testing.T) *provPlat {
	t.Helper()
	fp, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return &provPlat{plainPlat: plainPlat{fp}}
}

func cfgFrom(t *testing.T, src string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWithAccessibilityOffLeavesThePlatformAlone(t *testing.T) {
	p := newProv(t)
	cfg := cfgFrom(t, "")
	got := withAccessibility(p, func() *config.Config { return cfg }, func(string, ...any) {})
	if got != platform.Platform(p) {
		t.Fatal("platform was replaced with the key off")
	}
	if _, ok := got.(platform.Accessibility); ok {
		t.Error("Accessibility present with the key off")
	}
	if p.got.Mode != "" {
		t.Error("the backend was asked for with the key off")
	}
}

func TestWithAccessibilityWiresBackendAndGuard(t *testing.T) {
	p := newProv(t)
	cfg := cfgFrom(t, "[handsfree]\naccessibility = \"auto\"\n")
	got := withAccessibility(p, func() *config.Config { return cfg }, func(string, ...any) {})
	if _, ok := got.(platform.Accessibility); !ok {
		t.Fatalf("%T has no Accessibility with the key on", got)
	}
	if p.got.Mode != "auto" || p.got.Sensitive == nil {
		t.Fatalf("options = %+v", p.got)
	}
	s := p.got.Sensitive
	if !s("keepassxc", "text", "x") || !s("kate", "password text", "x") || !s("kate", "text", "Card number") {
		t.Error("guard does not mark the default sensitive cases")
	}
	if s("kate", "text", "Editor") {
		t.Error("guard marks an ordinary field")
	}
	// A config change (a new denied app) reaches the guard without a restart.
	cfg = cfgFrom(t, "[handsfree]\naccessibility = \"auto\"\ndeny_apps = [\"kate\"]\n")
	if !s("kate", "text", "Editor") {
		t.Error("guard did not follow the config")
	}
}

func TestWithAccessibilityOnAPlatformWithoutABackend(t *testing.T) {
	fp, _ := fake.New(registry.Map{"root": t.TempDir()})
	p := plainPlat{fp}
	cfg := cfgFrom(t, "[handsfree]\naccessibility = \"on\"\n")
	var logged string
	got := withAccessibility(p, func() *config.Config { return cfg }, func(f string, a ...any) { logged = f })
	if got != platform.Platform(p) || !strings.Contains(logged, "no accessibility backend") {
		t.Errorf("got %T, logged %q", got, logged)
	}
}

func TestAccessibilityStatusLine(t *testing.T) {
	root := t.TempDir()
	sys := filepath.Join(root, "sys")
	writeFile(t, filepath.Join(sys, "brave-browser.desktop"), "[Desktop Entry]\nExec=/usr/bin/brave %U\n")
	env := install.A11yEnv{UserApps: filepath.Join(root, "user"), SystemApps: []string{sys}}
	line := func(cfgSrc string, reach func() (int, bool, error)) string {
		p := newProv(t)
		p.reach = reach
		cfg := cfgFrom(t, cfgSrc)
		return accessibilityStatus(p, func() *config.Config { return cfg }, env)(context.Background())
	}
	if got := line("", nil); !strings.HasPrefix(got, "off") {
		t.Errorf("off = %q", got)
	}
	got := line("[handsfree]\naccessibility = \"auto\"\n", func() (int, bool, error) { return 7, true, nil })
	if !strings.Contains(got, "auto, 7 apps reachable") || !strings.Contains(got, "Chromium without the flag: Brave") {
		t.Errorf("on = %q", got)
	}
	if got := line("[handsfree]\naccessibility = \"on\"\n", func() (int, bool, error) { return 0, false, errors.New("x") }); !strings.Contains(got, "not reachable") {
		t.Errorf("bus down = %q", got)
	}
	// Once Footman's override is in place the Chromium note goes away.
	if _, err := install.EnableFlags(install.A11yEnv{DataDir: filepath.Join(root, "data"), UserApps: env.UserApps, SystemApps: env.SystemApps}); err != nil {
		t.Fatal(err)
	}
	if got := line("[handsfree]\naccessibility = \"auto\"\n", func() (int, bool, error) { return 2, true, nil }); strings.Contains(got, "without the flag") {
		t.Errorf("flagged = %q", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sampleReport is Brave with no page tree focused, Kate and Code fine, Slack
// not on the bus at all. Names that must never be printed are in the app's
// structure only, never in the report.
func sampleReport() platform.AccessReport {
	brave := platform.AccessApp{App: "brave-browser", Toolkit: "Chromium", OnBus: true, Frames: 1, Chromium: true, Active: true, NoTree: "the page content is not exposed"}
	return platform.AccessReport{
		BusUp: true, SwitchKnown: true, SwitchOn: true,
		Active: &brave,
		Apps: []platform.AccessApp{
			brave,
			{App: "kate", Toolkit: "Qt", OnBus: true, Frames: 2},
			{App: "code", Toolkit: "Chromium", OnBus: true, Frames: 1, Chromium: true, Document: true},
			{App: "dolphin", Toolkit: "Qt", OnBus: true, NoTree: "the application has no windows"},
		},
	}
}

func a11yTestEnv(t *testing.T) install.A11yEnv {
	root := t.TempDir()
	sys := filepath.Join(root, "sys")
	writeFile(t, filepath.Join(sys, "brave-browser.desktop"), "[Desktop Entry]\nExec=/usr/bin/brave %U\n")
	return install.A11yEnv{ConfigPath: filepath.Join(root, "config.toml"), DataDir: filepath.Join(root, "data"),
		UserApps: filepath.Join(root, "user"), SystemApps: []string{sys}}
}

func TestRenderA11yReport(t *testing.T) {
	env := a11yTestEnv(t)
	var b bytes.Buffer
	renderA11yReport(&b, sampleReport(), a11yView{Mode: "auto", Env: env})
	out := b.String()
	for _, want := range []string{
		"Accessibility bus:       running",
		"Desktop switch:          on",
		"handsfree.accessibility = auto",
		"Focused app:",
		"brave-browser (Chromium-based, Chromium): browser buttons and menus yes, page text no",
		"Fix: Run `footman a11y enable`, then quit Brave completely and open it again from the menu.",
		"Other apps on the bus (3):",
		"kate (Qt): buttons and text fields yes",
		"code (Chromium-based, Chromium): buttons yes, page text yes.",
		"dolphin (Qt): on the bus but shows no windows.",
		"Open a window in it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "brave-browser") != 1 {
		t.Errorf("the focused app is listed twice:\n%s", out)
	}

	// With the override in place the fix says to restart instead.
	if _, err := install.EnableFlags(env); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	renderA11yReport(&b, sampleReport(), a11yView{Mode: "auto", Env: env})
	if !strings.Contains(b.String(), "already set for Brave. Quit it completely") {
		t.Errorf("flagged report:\n%s", b.String())
	}
}

func TestRenderA11yReportBusDownAndSwitchOff(t *testing.T) {
	env := a11yTestEnv(t)
	var b bytes.Buffer
	renderA11yReport(&b, platform.AccessReport{BusError: "no accessibility bus"}, a11yView{Mode: "off", Env: env})
	out := b.String()
	if !strings.Contains(out, "NOT reachable (no accessibility bus)") || !strings.Contains(out, "at-spi2-core") || !strings.Contains(out, "Desktop switch:          unknown") ||
		!strings.Contains(out, "run `footman a11y enable`") || strings.Contains(out, "Focused app") {
		t.Errorf("bus down:\n%s", out)
	}
	b.Reset()
	rep := sampleReport()
	rep.SwitchOn = false
	rep.Active = nil
	renderA11yReport(&b, rep, a11yView{Mode: "auto", Env: env})
	if out := b.String(); !strings.Contains(out, "Desktop switch:          off") || !strings.Contains(out, "could not tell which window has focus") {
		t.Errorf("switch off:\n%s", out)
	}
}

func TestRenderA11yReportAppFilter(t *testing.T) {
	env := a11yTestEnv(t)
	var b bytes.Buffer
	renderA11yReport(&b, sampleReport(), a11yView{Mode: "auto", Env: env, Filter: "kat"})
	out := b.String()
	if !strings.Contains(out, "kate (Qt)") || strings.Contains(out, "brave") || strings.Contains(out, "code") {
		t.Errorf("filter kat:\n%s", out)
	}
	// A Chromium app that is not on the bus at all gets the exact fix.
	b.Reset()
	rep := platform.AccessReport{BusUp: true, SwitchKnown: true, SwitchOn: true}
	renderA11yReport(&b, rep, a11yView{Mode: "auto", Env: env, Filter: "brave"})
	if out := b.String(); !strings.Contains(out, `No app matching "brave"`) || !strings.Contains(out, "footman a11y enable") {
		t.Errorf("missing app:\n%s", out)
	}
	b.Reset()
	renderA11yReport(&b, rep, a11yView{Mode: "auto", Env: env, Filter: "blender"})
	if out := b.String(); !strings.Contains(out, "Is it running?") {
		t.Errorf("unknown app:\n%s", out)
	}
}

func TestA11yFixesForOtherToolkitsAndUnknownChromium(t *testing.T) {
	v := a11yView{Mode: "auto", Env: a11yTestEnv(t)}
	if f := v.fix(platform.AccessApp{App: "kate", OnBus: false}); !strings.Contains(f, "QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1") {
		t.Errorf("qt fix = %q", f)
	}
	if f := v.fix(platform.AccessApp{App: "some-chromium-fork", Chromium: true, OnBus: true, Frames: 1}); !strings.Contains(f, "--force-renderer-accessibility") {
		t.Errorf("generic chromium fix = %q", f)
	}
	if f := v.fix(platform.AccessApp{App: "kate", OnBus: true, Frames: 1}); f != "" {
		t.Errorf("fine app got a fix: %q", f)
	}
}

func TestA11yCheckCommand(t *testing.T) {
	_, _ = installEnv(t, "")
	p := newProv(t)
	p.report = sampleReport()
	env := a11yTestEnv(t)
	oldPlat, oldEnv := newPlatform, a11yEnvFor
	t.Cleanup(func() { newPlatform, a11yEnvFor = oldPlat, oldEnv })
	newPlatform = func() (platform.Platform, error) { return p, nil }
	a11yEnvFor = func(platform.Platform) install.A11yEnv { return env }
	writeFile(t, env.ConfigPath, "version = 1\n[handsfree]\naccessibility = \"auto\"\n")

	code, out, errs := runCmd("a11y", "check")
	if code != 0 || !strings.Contains(out, "page text no") || errs != "" {
		t.Fatalf("check = %d %q %q", code, out, errs)
	}
	code, out, _ = runCmd("a11y", "check", "--app", "code")
	if code != 0 || strings.Contains(out, "brave") || !strings.Contains(out, "code (") {
		t.Fatalf("--app = %d %q", code, out)
	}
	code, out, _ = runCmd("a11y", "check", "--json")
	if code != 0 {
		t.Fatalf("--json = %d", code)
	}
	var got struct {
		Setting string `json:"setting"`
		BusUp   bool   `json:"bus_up"`
		Apps    []struct {
			App      string `json:"app"`
			Document bool   `json:"document"`
		} `json:"apps"`
		Fixes []struct{ App, Fix string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if got.Setting != "auto" || !got.BusUp || len(got.Apps) != 4 || len(got.Fixes) != 2 {
		t.Errorf("json = %+v", got)
	}
	if code, _, _ := runCmd("a11y", "check", "extra"); code != 2 {
		t.Errorf("extra arg = %d", code)
	}
	if code, _, _ := runCmd("a11y"); code != 2 {
		t.Errorf("no subcommand = %d", code)
	}
	if code, _, _ := runCmd("a11y", "nope"); code != 2 {
		t.Errorf("bad subcommand = %d", code)
	}
}

func TestA11yEnableDisableCommands(t *testing.T) {
	home, p := installEnv(t, "")
	_ = p
	env := a11yTestEnv(t)
	env.ConfigPath = filepath.Join(home, "config", "config.toml")
	env.DataDir = filepath.Join(home, "data")
	oldEnv := a11yEnvFor
	t.Cleanup(func() { a11yEnvFor = oldEnv })
	a11yEnvFor = func(platform.Platform) install.A11yEnv { return env }
	writeFile(t, env.ConfigPath, "version = 1\n")

	code, out, errs := runCmd("a11y", "enable")
	if code != 0 {
		t.Fatalf("enable = %d %q %q", code, out, errs)
	}
	cfg, err := config.Load(env.ConfigPath)
	if err != nil || cfg.String("handsfree.accessibility") != "auto" {
		t.Fatalf("config: %v %q", err, cfg.String("handsfree.accessibility"))
	}
	override := filepath.Join(env.UserApps, "brave-browser.desktop")
	if b, err := os.ReadFile(override); err != nil || !strings.Contains(string(b), install.A11yFlag) {
		t.Fatalf("override: %v", err)
	}
	if !strings.Contains(out, "Quit these apps completely") || !strings.Contains(out, "Restart Footman") {
		t.Errorf("enable output:\n%s", out)
	}

	code, out, errs = runCmd("a11y", "disable")
	if code != 0 {
		t.Fatalf("disable = %d %q %q", code, out, errs)
	}
	cfg, _ = config.Load(env.ConfigPath)
	if cfg.String("handsfree.accessibility") != "off" {
		t.Error("config not turned off")
	}
	if _, err := os.Stat(override); !errors.Is(err, os.ErrNotExist) {
		t.Error("override still there after disable")
	}

	// --no-flags writes no launcher files.
	if code, _, _ := runCmd("a11y", "enable", "--no-flags"); code != 0 {
		t.Fatal("enable --no-flags failed")
	}
	if _, err := os.Stat(override); err == nil {
		t.Error("--no-flags wrote an override")
	}
}

func TestSetupScreenControlFlag(t *testing.T) {
	home, _ := installEnv(t, "")
	// The fake platform has no AccessibilityProvider here, so the flag is refused.
	if code, _, errs := runCmd("setup", "--non-interactive", "--screen-control", "--no-service", "--skip-models", "--name", "A", "--provider", "ollama"); code != 2 || !strings.Contains(errs, "no accessibility backend") {
		t.Errorf("setup --screen-control on a plain platform = %d %q", code, errs)
	}
	_ = home
}
