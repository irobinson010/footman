package install_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/install"
)

// sampleBrave is shaped like a real Chromium launcher: a main Exec with %U,
// two actions with their own Exec lines (one already has an argument), and
// translated names that must be copied untouched.
const sampleBrave = `[Desktop Entry]
Version=1.0
Name=Brave Web Browser
Name[de]=Brave Webbrowser
Exec=/usr/bin/brave-browser-stable %U
Terminal=false
Type=Application
Actions=new-window;new-private-window;

[Desktop Action new-window]
Name=New Window
Exec=/usr/bin/brave-browser-stable

[Desktop Action new-private-window]
Name=New Incognito Window
Exec=/usr/bin/brave-browser-stable --incognito
`

func TestOverrideDesktop(t *testing.T) {
	r := install.OverrideDesktop(sampleBrave)
	if r.Changed != 3 || r.Already != 0 || r.Unsupported != 0 {
		t.Fatalf("counts = %+v", r)
	}
	lines := strings.Split(r.Out, "\n")
	if lines[0] != install.A11yMarker || lines[1] != "[Desktop Entry]" {
		t.Errorf("marker or group header misplaced: %q %q", lines[0], lines[1])
	}
	for _, want := range []string{
		"Exec=/usr/bin/brave-browser-stable --force-renderer-accessibility %U",
		"Exec=/usr/bin/brave-browser-stable --force-renderer-accessibility\n",
		"Exec=/usr/bin/brave-browser-stable --force-renderer-accessibility --incognito",
		"Name[de]=Brave Webbrowser",
		"[Desktop Action new-private-window]",
	} {
		if !strings.Contains(r.Out, want) {
			t.Errorf("output missing %q:\n%s", want, r.Out)
		}
	}
	if strings.Count(r.Out, install.A11yFlag) != 3 {
		t.Errorf("flag count in\n%s", r.Out)
	}
	// Everything but the marker and the three Exec lines is byte for byte the original.
	strip := func(s string) string {
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasPrefix(l, "Exec=") && !strings.HasPrefix(l, "# footman") {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "\n")
	}
	if strip(r.Out) != strip(sampleBrave) {
		t.Error("lines other than Exec changed")
	}

	// Idempotent: feeding the output back changes nothing and keeps one marker.
	again := install.OverrideDesktop(r.Out)
	if again.Changed != 0 || again.Already != 3 || again.Out != r.Out {
		t.Errorf("second pass changed things: %+v", again)
	}
}

func TestOverrideDesktopAlreadyFlaggedAndOddExecs(t *testing.T) {
	r := install.OverrideDesktop("[Desktop Entry]\nExec=code --force-renderer-accessibility --unity-launch %F\n")
	if r.Changed != 0 || r.Already != 1 {
		t.Errorf("already flagged: %+v", r)
	}
	for exec, want := range map[string]string{
		`Exec="/opt/Some App/app" %U`:                     `Exec="/opt/Some App/app" --force-renderer-accessibility %U`,
		`Exec=env BAMF_DESKTOP_FILE_HINT=x /opt/a/app %U`: `Exec=env BAMF_DESKTOP_FILE_HINT=x /opt/a/app --force-renderer-accessibility %U`,
		`Exec=/opt/Signal/signal-desktop %U`:              `Exec=/opt/Signal/signal-desktop --force-renderer-accessibility %U`,
	} {
		got := install.OverrideDesktop("[Desktop Entry]\n" + exec + "\n")
		if got.Changed != 1 || !strings.Contains(got.Out, want+"\n") {
			t.Errorf("%s -> %q (%+v)", exec, got.Out, got)
		}
	}
	for _, exec := range []string{
		"Exec=/usr/bin/flatpak run --branch=stable com.brave.Browser @@u %U @@",
		`Exec=sh -c "brave --foo"`,
		"Exec=snap run chromium",
	} {
		got := install.OverrideDesktop("[Desktop Entry]\n" + exec + "\n")
		if got.Changed != 0 || got.Unsupported != 1 || strings.Contains(got.Out, install.A11yFlag) {
			t.Errorf("%s: %+v", exec, got)
		}
	}
	// CRLF files keep their line endings.
	got := install.OverrideDesktop("[Desktop Entry]\r\nExec=/usr/bin/x %U\r\n")
	if !strings.Contains(got.Out, "Exec=/usr/bin/x --force-renderer-accessibility %U\r\n") {
		t.Errorf("crlf: %q", got.Out)
	}
}

func TestTargetFor(t *testing.T) {
	for app, want := range map[string]string{
		"brave-browser": "Brave", "Brave-browser": "Brave", "google-chrome": "Google Chrome", "chromium": "Chromium",
		"code": "Visual Studio Code", "Code - OSS": "Visual Studio Code", "slack": "Slack", "signal": "Signal Desktop",
		"teams-for-linux": "Microsoft Teams", "org.kde.kate": "", "xcode": "", "": "",
	} {
		got := ""
		if tg := install.TargetFor(app); tg != nil {
			got = tg.Name
		}
		if got != want {
			t.Errorf("TargetFor(%q) = %q, want %q", app, got, want)
		}
	}
}

// a11yEnv builds temp system and user application folders with a Brave launcher,
// a Signal launcher, a flatpak-style launcher and an app that needs nothing.
func a11yEnv(t *testing.T, e *env) install.A11yEnv {
	t.Helper()
	sys := filepath.Join(e.home, "usr", "share", "applications")
	user := filepath.Join(e.home, ".local", "share", "applications")
	e.write(filepath.Join(sys, "brave-browser.desktop"), sampleBrave)
	e.write(filepath.Join(sys, "signal-desktop.desktop"), "[Desktop Entry]\nName=Signal\nExec=/opt/Signal/signal-desktop %U\n")
	e.write(filepath.Join(sys, "slack.desktop"), "[Desktop Entry]\nName=Slack\nExec=flatpak run com.slack.Slack\n")
	e.write(filepath.Join(sys, "org.kde.kate.desktop"), "[Desktop Entry]\nName=Kate\nExec=kate %U\n")
	return install.A11yEnv{
		ConfigPath: filepath.Join(e.paths().Config(), "config.toml"),
		DataDir:    e.paths().Data(),
		UserApps:   user,
		SystemApps: []string{filepath.Join(e.home, "nowhere"), sys},
	}
}

func TestEnableAndDisableFlagsRoundTrip(t *testing.T) {
	e := newEnv(t)
	env := a11yEnv(t, e)
	e.setup(fullSetup())

	res, err := install.EnableFlags(env)
	if err != nil {
		t.Fatal(err)
	}
	brave := filepath.Join(env.UserApps, "brave-browser.desktop")
	signal := filepath.Join(env.UserApps, "signal-desktop.desktop")
	if len(res.Written) != 2 || !e.exists(brave) || !e.exists(signal) {
		t.Fatalf("written = %v\n%s", res.Written, strings.Join(res.Lines, "\n"))
	}
	if e.exists(filepath.Join(env.UserApps, "slack.desktop")) || e.exists(filepath.Join(env.UserApps, "org.kde.kate.desktop")) {
		t.Error("wrote an override for a flatpak launcher or an unrelated app")
	}
	out := strings.Join(res.Lines, "\n")
	if !strings.Contains(out, "wrapper") || !strings.Contains(out, "Quit these apps") {
		t.Errorf("lines:\n%s", out)
	}
	if b, _ := os.ReadFile(brave); !strings.HasPrefix(string(b), install.A11yMarker) {
		t.Error("override has no marker")
	}
	// The system files are untouched.
	if b, _ := os.ReadFile(filepath.Join(env.SystemApps[1], "brave-browser.desktop")); string(b) != sampleBrave {
		t.Error("system launcher was modified")
	}

	// Every file is on the receipt.
	rec, err := install.LoadReceipt(install.ReceiptPath(e.paths()))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{brave, signal} {
		found := false
		for _, en := range rec.Entries {
			found = found || (en.Kind == install.KindFile && en.Path == p)
		}
		if !found {
			t.Errorf("receipt lacks %s", p)
		}
	}

	// Running again changes nothing and does not duplicate receipt entries.
	n := len(rec.Entries)
	if _, err := install.EnableFlags(env); err != nil {
		t.Fatal(err)
	}
	rec2, _ := install.LoadReceipt(install.ReceiptPath(e.paths()))
	if len(rec2.Entries) != n {
		t.Errorf("receipt grew from %d to %d", n, len(rec2.Entries))
	}
	for _, fi := range install.ScanFlags(env) {
		if !fi.Flagged && fi.Target.Name != "Slack" {
			t.Errorf("%s not flagged", fi.ID)
		}
	}

	dis, err := install.DisableFlags(env)
	if err != nil || len(dis.Removed) != 2 {
		t.Fatalf("disable: %+v, %v", dis, err)
	}
	if e.exists(brave) || e.exists(signal) {
		t.Error("override still there")
	}
	// The receipt keeps everything else and loses the overrides.
	rec3, _ := install.LoadReceipt(install.ReceiptPath(e.paths()))
	for _, en := range rec3.Entries {
		if en.Note != "" {
			t.Errorf("override entry left on the receipt: %+v", en)
		}
	}
	if !e.exists(env.UserApps) {
		t.Error("the applications folder should stay until uninstall")
	}
	// Disabling twice is quiet.
	if _, err := install.DisableFlags(env); err != nil {
		t.Error(err)
	}
}

func TestEnableFlagsLeavesUsersOwnOverride(t *testing.T) {
	e := newEnv(t)
	env := a11yEnv(t, e)
	own := filepath.Join(env.UserApps, "brave-browser.desktop")
	e.write(own, "[Desktop Entry]\nName=My Brave\nExec=brave --my-flag\n")
	res, err := install.EnableFlags(env)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(own); !strings.Contains(string(b), "My Brave") || strings.Contains(string(b), install.A11yFlag) {
		t.Error("user's own override was changed")
	}
	if !strings.Contains(strings.Join(res.Lines, "\n"), "your own launcher") {
		t.Errorf("lines: %v", res.Lines)
	}
}

func TestUninstallRemovesOverridesButNotOnesYouReplaced(t *testing.T) {
	e := newEnv(t)
	env := a11yEnv(t, e)
	before := e.snapshot()
	e.setup(fullSetup())
	if _, err := install.EnableFlags(env); err != nil {
		t.Fatal(err)
	}
	// The user later replaced the Signal override with their own file.
	signal := filepath.Join(env.UserApps, "signal-desktop.desktop")
	e.write(signal, "[Desktop Entry]\nName=Mine\nExec=signal\n")

	if _, err := install.Uninstall(ctx, install.UninstallOptions{Platform: e.p, Purge: true}); err != nil {
		t.Fatal(err)
	}
	if e.exists(filepath.Join(env.UserApps, "brave-browser.desktop")) {
		t.Error("Brave override survived uninstall")
	}
	if b, err := os.ReadFile(signal); err != nil || !strings.Contains(string(b), "Mine") {
		t.Error("uninstall removed a file Footman did not write")
	}
	// Only the replaced file (and the folders it sits in) differ from before.
	for _, d := range diff(before, e.snapshot()) {
		if !strings.Contains(d, "signal-desktop.desktop") && !strings.HasSuffix(d, "/") {
			t.Errorf("unexpected difference: %s", d)
		}
	}
}

func TestSetupScreenControl(t *testing.T) {
	e := newEnv(t)
	env := a11yEnv(t, e)

	// Not asked for: no config key, no overrides.
	res := e.setup(fullSetup())
	cfg, _ := config.Load(res.ConfigPath)
	if cfg.String("handsfree.accessibility") != "off" || e.exists(env.UserApps) {
		t.Fatalf("screen control touched without being asked: %q", cfg.String("handsfree.accessibility"))
	}

	o := fullSetup()
	o.ScreenControl = true
	o.A11y = &env
	var out bytes.Buffer
	o.Out = &out
	res = e.setup(o)
	cfg, _ = config.Load(res.ConfigPath)
	if cfg.String("handsfree.accessibility") != "auto" {
		t.Errorf("accessibility = %q", cfg.String("handsfree.accessibility"))
	}
	if !e.exists(filepath.Join(env.UserApps, "brave-browser.desktop")) {
		t.Error("no Brave override")
	}
	if !strings.Contains(out.String(), "screen control") {
		t.Errorf("setup output:\n%s", out.String())
	}
	// The setup's own receipt save kept the override entries.
	rec, _ := install.LoadReceipt(res.ReceiptPath)
	n := 0
	for _, en := range rec.Entries {
		if en.Note != "" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("receipt has %d override entries, want 2", n)
	}
	if _, err := install.Uninstall(ctx, install.UninstallOptions{Platform: e.p, Purge: true}); err != nil {
		t.Fatal(err)
	}
	if e.exists(filepath.Join(env.UserApps, "brave-browser.desktop")) {
		t.Error("override left after uninstall")
	}
}

func TestPrompterOffersScreenControl(t *testing.T) {
	ask := func(offer bool, answers string) install.SetupOptions {
		var out bytes.Buffer
		p := install.NewPrompter(strings.NewReader(answers), &out, nil)
		o := install.SetupOptions{Name: "A", Persona: "b", Provider: "ollama", Hotkey: "F8", OfferScreenControl: offer}
		if err := p.AskSetup(&o); err != nil {
			t.Fatal(err)
		}
		if offer && !strings.Contains(out.String(), "accessibility service") {
			t.Errorf("no explanation shown:\n%s", out.String())
		}
		return o
	}
	if !ask(true, "y\n").ScreenControl {
		t.Error("yes did not turn it on")
	}
	if ask(true, "\n").ScreenControl {
		t.Error("the default must be no")
	}
	if ask(false, "y\n").ScreenControl {
		t.Error("asked when not offered")
	}
}
