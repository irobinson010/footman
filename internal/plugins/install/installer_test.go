package install

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	coreinstall "github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// A test world: a plugin source folder, a data folder, a config file, a fake
// keychain and a local server standing in for a download site. The plugin's
// program is the test binary itself (see main_test.go); its required
// program is a tiny shell script served over TLS from the loopback address.

const toolScript = "#!/bin/sh\necho tool 1.4.2\n"

type world struct {
	t       *testing.T
	src     string // the plugin source folder
	data    string
	cfgPath string
	setupTo string // where the fake setup step writes what it saw
	ins     *Installer
	out     *bytes.Buffer
	errs    *bytes.Buffer
	srv     *httptest.Server
	hits    int
	script  []byte

	setupUnless string
}

type worldOpts struct {
	setupExit int
	// setupUnless makes the setup step fail until this file exists.
	setupUnless string
	noRequires  bool
	noSetup     bool
	toolPath    bool // the required program is already on the user's PATH
	// keeps adds a secret the plugin keeps itself (a refresh token,
	// ADR-0087), which the fake setup step then leaves for the installer.
	keeps bool
}

func newWorld(t *testing.T, o worldOpts) *world {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}
	w := &world{t: t, src: t.TempDir(), data: t.TempDir(), out: &bytes.Buffer{}, errs: &bytes.Buffer{}, script: []byte(toolScript)}
	w.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	w.setupTo = filepath.Join(t.TempDir(), "setup-saw.txt")
	w.srv = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hits++
		_, _ = rw.Write(w.script)
	}))
	t.Cleanup(w.srv.Close)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifestText := `[plugin]
id = "mail"
name = "Mail"
version = "1.0.0"
description = "Read your mail by voice"
footman = ">=0.1"

[run]
command = ["./bin/plug", "--testplugin"]

[permissions]
network = ["imap.example.com"]
filesystem = { read = ["~/Mail"], write = [] }

[config]
host  = { type = "string", required = true, prompt = "Your mail server" }
token = { type = "secret", required = true, prompt = "App password" }

[[tools]]
name = "echo"
permission = "read"

[[tools]]
name = "sleep"
permission = "outward"
`
	if !o.noRequires {
		manifestText += fmt.Sprintf(`
[[requires]]
name = "tool"
description = "a helper"
check = { command = ["tool", "--version"], version_regex = 'tool (\d+\.\d+\.\d+)', min_version = "1.2.0" }

[[requires.install]]
os = %q
arch = %q
url = %q
sha256 = %q
format = "binary"
`, runtime.GOOS, runtime.GOARCH, w.srv.URL+"/tool", sum(w.script))
	}
	if !o.noSetup {
		code := strconv.Itoa(o.setupExit)
		if o.setupUnless != "" {
			code = "unless:" + o.setupUnless
		}
		manifestText += fmt.Sprintf("\n[setup]\ncommand = [\"./bin/plug\", %q, %q, %q]\ndescription = \"links your account\"\n", fakeSetupFlag, w.setupTo, code)
	}
	if o.keeps {
		manifestText += "\n[config.refresh_token]\ntype = \"secret\"\ndescription = \"Kept by the plugin after you sign in\"\n"
	}
	w.setupUnless = o.setupUnless
	w.write("footman.toml", manifestText)
	w.write("main.go", "package main\n") // makes it a program to build
	w.write("README.md", "docs")
	w.write("main_test.go", "package main\n")
	w.write("testdata/x", "x")

	searchPath := t.TempDir()
	if o.toolPath {
		if err := os.WriteFile(filepath.Join(searchPath, "tool"), w.script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sec := keychain(t)
	w.ins = &Installer{
		DataDir: w.data, ConfigPath: w.cfgPath, Secrets: sec, CoreVersion: "0.1.0",
		PluginDirs: []string{filepath.Dir(w.src)},
		Out:        w.out, Err: w.errs, Stdin: strings.NewReader(""),
		Fetcher:    &Fetcher{Client: w.srv.Client()},
		SearchPath: searchPath,
		// "Building" the plugin copies the test binary, which is a plugin.
		Build: func(_ context.Context, _, out string) error {
			b, err := os.ReadFile(exe)
			if err != nil {
				return err
			}
			return os.WriteFile(out, b, 0o700)
		},
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
	}
	return w
}

func (w *world) write(rel, body string) {
	w.t.Helper()
	p := filepath.Join(w.src, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) input(s string) { w.ins.In = bufio.NewReader(strings.NewReader(s)) }

func (w *world) state() string { return filepath.Join(w.data, "plugins") }

func (w *world) install(input string, o Options) (*Result, error) {
	w.t.Helper()
	w.input(input)
	return w.ins.Install(context.Background(), w.src, o)
}

func (w *world) config() map[string]any {
	w.t.Helper()
	cfg, err := config.Load(w.cfgPath)
	if err != nil {
		w.t.Fatal(err)
	}
	return cfg.Plugin("mail")
}

func (w *world) receipt() *coreinstall.Receipt {
	w.t.Helper()
	r, err := coreinstall.LoadReceipt(filepath.Join(w.data, coreinstall.ReceiptFile))
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func (w *world) saw() map[string]string {
	w.t.Helper()
	b, err := os.ReadFile(w.setupTo)
	if err != nil {
		w.t.Fatalf("the setup step did not run: %v", err)
	}
	return envMap(strings.Split(strings.TrimSpace(string(b)), "\n"))
}

func mustContain(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, x := range want {
		if !strings.Contains(s, x) {
			t.Errorf("output lacks %q:\n%s", x, s)
		}
	}
}

func TestInstallEndToEnd(t *testing.T) {
	w := newWorld(t, worldOpts{})
	// y to the approval, then host, then the app password.
	res, err := w.install("y\nmail.example.com\nhunter2\nhello from the user\n", Options{})
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, w.out, w.errs)
	}
	if !res.Enabled || res.ID != "mail" {
		t.Errorf("result = %+v", res)
	}
	out := w.out.String()
	// What the user is told before saying yes.
	mustContain(t, out,
		"Mail 1.0.0", "Read your mail by voice",
		"only to: imap.example.com",
		"reads files in ~/Mail",
		"It needs the program tool (a helper)", "127.0.0.1",
		"It will ask you for: Your mail server, App password (kept in your OS keychain)",
		"setup step in this window: links your account.",
		"echo: only looks, changes nothing",
		"sleep: sends something out of your computer for you",
		"Do you want to install Mail? [y/N]",
		"Downloading tool", "Installed tool 1.4.2",
		"hello from the setup step",
		"Footman can see", "Mail is installed and switched on.", "Restart Footman")

	// The folders: app (without source or tests), deps, data, record, cache.
	state := w.state()
	app := host.AppDir(state, "mail")
	for _, p := range []string{"footman.toml", "README.md", "bin/plug"} {
		if _, err := os.Stat(filepath.Join(app, p)); err != nil {
			t.Errorf("app folder lacks %s: %v", p, err)
		}
	}
	for _, p := range []string{"main.go", "main_test.go", "testdata"} {
		if _, err := os.Stat(filepath.Join(app, p)); err == nil {
			t.Errorf("app folder has %s, which is not needed to run", p)
		}
	}
	if st, err := os.Stat(filepath.Join(host.DepsDir(state, "mail"), "tool")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("deps/tool: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(state, "mail", "tools.json")); err != nil {
		t.Errorf("no tool cache: %v", err)
	}

	// Settings: secret in the keychain, nothing secret in the config file.
	tbl := w.config()
	if tbl["host"] != "mail.example.com" || tbl["token"] != "keychain:plugin.mail.token" || tbl["enabled"] != true {
		t.Errorf("config = %v", tbl)
	}
	if v, _ := w.ins.Secrets.Get(context.Background(), "plugin.mail.token"); v != "hunter2" {
		t.Errorf("keychain = %q", v)
	}
	raw, _ := os.ReadFile(w.cfgPath)
	if strings.Contains(string(raw), "hunter2") || strings.Contains(out, "hunter2") {
		t.Error("the secret leaked")
	}

	// The setup step ran in the plugin's world: its environment, the deps on
	// PATH, the config as FOOTMAN_CONFIG_*, the user's stdin.
	saw := w.saw()
	if saw["FOOTMAN_CONFIG_HOST"] != "mail.example.com" || saw["FOOTMAN_CONFIG_TOKEN"] != "hunter2" {
		t.Errorf("setup step config env: %v", saw)
	}
	deps := host.DepsDir(state, "mail")
	if !strings.HasPrefix(saw["PATH"], deps+string(os.PathListSeparator)) {
		t.Errorf("PATH = %q, want the deps folder first", saw["PATH"])
	}
	if saw["HOME"] != host.DataDir(state, "mail") || saw["FOOTMAN_PLUGIN_DATA"] != saw["HOME"] || saw["FOOTMAN_PLUGIN_ID"] != "mail" || saw["FOOTMAN_PLUGIN_DIR"] != app || saw["PWD"] != app {
		t.Errorf("setup step environment: %v", saw)
	}
	if saw["STDIN"] != "hello from the user" {
		t.Errorf("setup step stdin = %q", saw["STDIN"])
	}
	if saw["FOOTMAN_VERSION"] != "0.1.0" {
		t.Errorf("FOOTMAN_VERSION = %q", saw["FOOTMAN_VERSION"])
	}

	// The install record holds the approval.
	rec, err := LoadRecord(state, "mail")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Approval.By != "terminal prompt" || rec.Approval.At.IsZero() || len(rec.Approval.Summary) == 0 || !rec.SetupDone || !rec.Built {
		t.Errorf("record = %+v", rec)
	}
	if r, ok := rec.Requirement("tool"); !ok || r.Source != "download" || r.Version != "1.4.2" || r.SHA256 != sum(w.script) {
		t.Errorf("requirement record = %+v", r)
	}
	if rec.ProgramSHA256 == "" || rec.Program != "bin/plug" || len(rec.Secrets) != 1 {
		t.Errorf("record = %+v", rec)
	}

	// The install receipt: the plugins folder, the plugin with what was
	// approved, and the secret by name only.
	r := w.receipt()
	var plug, secret, tree bool
	for _, e := range r.Entries {
		switch {
		case e.Kind == coreinstall.KindPlugin && e.Name == "mail":
			plug = true
			mustContain(t, e.Note, "approved", "terminal prompt", "connects to the internet, only to: imap.example.com", "program tool 1.4.2 (download)")
		case e.Kind == coreinstall.KindSecret && e.Name == "plugin.mail.token" && e.Group == coreinstall.GroupSecrets:
			secret = true
		case e.Kind == coreinstall.KindTree && e.Path == state:
			tree = true
		}
	}
	if !plug || !secret || !tree {
		t.Errorf("receipt entries = %+v", r.Entries)
	}
	if b, _ := os.ReadFile(filepath.Join(w.data, coreinstall.ReceiptFile)); bytes.Contains(b, []byte("hunter2")) {
		t.Error("the receipt holds the secret")
	}

	// What the daemon does at start: it loads the plugin and hands it its
	// settings.
	cfg, _ := config.Load(w.cfgPath)
	if got := Enabled(cfg); len(got) != 1 || got[0] != "mail" {
		t.Fatalf("Enabled = %v", got)
	}
	h, err := host.New(host.Config{
		Installed: Enabled(cfg), StateDir: state, CoreVersion: "0.1.0",
		Verify: Verifier(state), EnvFor: EnvFunc(cfg, w.ins.Secrets),
		ExtraEnv: []string{"GORACE=atexit_sleep_ms=0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	var echo bool
	for _, tl := range h.Tools() {
		echo = echo || tl.Spec().Name == "mail__env"
		if name := tl.Spec().Name; name == "mail__env" {
			res, err := tl.Run(context.Background(), []byte(`{"name":"FOOTMAN_CONFIG_TOKEN"}`))
			if err != nil || res.Text != "hunter2" {
				t.Errorf("the plugin's FOOTMAN_CONFIG_TOKEN = %q, %v", res.Text, err)
			}
		}
	}
	if !echo {
		t.Error("the installed plugin's tools did not load")
	}
}

func TestInstallDeclined(t *testing.T) {
	w := newWorld(t, worldOpts{})
	_, err := w.install("n\n", Options{})
	if !errors.Is(err, ErrDeclined) {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.state(), "mail")); err == nil {
		t.Error("a declined install left a folder behind")
	}
	if w.hits != 0 {
		t.Error("something was downloaded before the user said yes")
	}
	if _, err := os.Stat(w.cfgPath); err == nil {
		t.Error("the config was written")
	}
	mustContain(t, w.out.String(), "Nothing was installed.")
}

func TestInstallWithNoTerminalAsksForYes(t *testing.T) {
	w := newWorld(t, worldOpts{})
	_, err := w.install("", Options{})
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.state(), "mail")); err == nil {
		t.Error("a folder was left behind")
	}
}

func TestInstallWithYesRecordsThat(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("mail.example.com\nhunter2\n\n", Options{Yes: true}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	rec, _ := LoadRecord(w.state(), "mail")
	if rec.Approval.By != "--yes flag" {
		t.Errorf("approval = %+v", rec.Approval)
	}
	if strings.Contains(w.out.String(), "[y/N]") {
		t.Error("it asked although --yes was given")
	}
}

func TestInstallUsesAProgramThatIsAlreadyThere(t *testing.T) {
	w := newWorld(t, worldOpts{toolPath: true})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if w.hits != 0 {
		t.Error("it downloaded a program that was already installed")
	}
	mustContain(t, w.out.String(), "tool 1.4.2 is already installed", "Using it.")
	rec, _ := LoadRecord(w.state(), "mail")
	if r, _ := rec.Requirement("tool"); r.Source != "path" || r.Version != "1.4.2" {
		t.Errorf("requirement record = %+v", r)
	}
	// It is linked into deps, so the plugin finds it whatever PATH the
	// daemon has.
	link := filepath.Join(host.DepsDir(w.state(), "mail"), "tool")
	if _, err := os.Stat(link); err != nil {
		t.Errorf("no link in deps: %v", err)
	}
}

func TestInstallReplacesATooOldProgram(t *testing.T) {
	w := newWorld(t, worldOpts{toolPath: true})
	old := filepath.Join(w.ins.SearchPath, "tool")
	if err := os.WriteFile(old, []byte("#!/bin/sh\necho tool 1.0.0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "tool 1.0.0 is too old (need 1.2.0 or newer)", "Downloading tool")
	if b, _ := os.ReadFile(old); !strings.Contains(string(b), "1.0.0") {
		t.Error("the user's own copy was touched")
	}
	rec, _ := LoadRecord(w.state(), "mail")
	if r, _ := rec.Requirement("tool"); r.Source != "download" || r.Version != "1.4.2" {
		t.Errorf("requirement record = %+v", r)
	}
}

func TestInstallRefusesADownloadThatDoesNotMatchItsChecksum(t *testing.T) {
	w := newWorld(t, worldOpts{})
	w.script = []byte("#!/bin/sh\necho swapped by someone\n")
	_, err := w.install("y\n", Options{})
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.state(), "mail", "deps", "tool")); err == nil {
		t.Error("the bad download was installed")
	}
	if _, err := os.Stat(host.AppDir(w.state(), "mail")); err == nil {
		t.Error("a first install that failed left the app behind")
	}
	if _, err := LoadRecord(w.state(), "mail"); err == nil {
		t.Error("a record was written for a failed install")
	}
}

func TestInstallSaysWhenAProgramCannotBeFetchedForThisPlatform(t *testing.T) {
	w := newWorld(t, worldOpts{})
	w.ins.GOOS, w.ins.GOARCH = "plan9", "mips"
	// The manifest does not run on plan9 at all unless it lists no platforms;
	// it lists none, so only the program is the problem.
	_, err := w.install("y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "no download of it for plan9/mips") {
		t.Fatalf("error = %v", err)
	}
}

func TestInstallFailedSetupLeavesItInstalledButOff(t *testing.T) {
	w := newWorld(t, worldOpts{setupUnless: filepath.Join(t.TempDir(), "phone-linked")})
	_, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "exit 3") || !strings.Contains(err.Error(), "footman plugin setup mail") {
		t.Fatalf("error = %v", err)
	}
	rec, err := LoadRecord(w.state(), "mail")
	if err != nil || rec.SetupDone {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	if on, _ := w.config()["enabled"].(bool); on {
		t.Error("it was switched on although setup failed")
	}
	// Not loadable until setup finishes.
	man := mustRead(filepath.Join(host.AppDir(w.state(), "mail"), "footman.toml"))
	if err := Verifier(w.state())("mail", man); err == nil || !strings.Contains(err.Error(), "setup did not finish") {
		t.Errorf("Verify = %v", err)
	}
	if err := w.ins.Enable(context.Background(), "mail"); err == nil || !strings.Contains(err.Error(), "was not set up") {
		t.Errorf("Enable = %v", err)
	}
	if entries, _ := w.ins.List(); len(entries) != 1 || entries[0].State != "needs setup" {
		t.Errorf("list = %+v", entries)
	}
	// What exists is already in the receipt, so uninstall finds it: the
	// plugin and the secret that was stored.
	var gotPlugin, gotSecret bool
	for _, e := range w.receipt().Entries {
		gotPlugin = gotPlugin || (e.Kind == coreinstall.KindPlugin && e.Name == "mail")
		gotSecret = gotSecret || (e.Kind == coreinstall.KindSecret && e.Name == "plugin.mail.token")
	}
	if !gotPlugin || !gotSecret {
		t.Errorf("receipt after a failed setup = %+v", w.receipt().Entries)
	}

	// The user does what the step needed (links the phone), runs setup
	// again, and then it works.
	if err := os.WriteFile(w.setupUnless, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.out.Reset()
	w.input("\n\n\n")
	res, err := w.ins.Setup(context.Background(), "mail")
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if res.Enabled {
		t.Error("setup switched it on by itself")
	}
	mustContain(t, w.out.String(), "footman plugin enable mail")
	if err := Verifier(w.state())("mail", man); err != nil {
		t.Errorf("Verify after setup = %v", err)
	}
	if err := w.ins.Enable(context.Background(), "mail"); err != nil {
		t.Errorf("Enable = %v", err)
	}
}

func TestReinstallKeepsSettingsAndRefreshesTheNote(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	w.out.Reset()
	// Everything is offered back: Enter, Enter, Enter, then the setup line.
	if _, err := w.install("y\n\n\n\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "Mail 1.0.0 is already installed", "[mail.example.com]", "already stored; press Enter to keep it")
	if w.hits != 1 {
		t.Errorf("downloads = %d, want the one from the first install (the program is in deps)", w.hits)
	}
	if v, _ := w.ins.Secrets.Get(context.Background(), "plugin.mail.token"); v != "hunter2" {
		t.Errorf("secret = %q", v)
	}
	plugins := 0
	for _, e := range w.receipt().Entries {
		if e.Kind == coreinstall.KindPlugin {
			plugins++
		}
	}
	if plugins != 1 {
		t.Errorf("the receipt has %d plugin entries, want 1", plugins)
	}
}

func TestVerifierRefusesChangedFiles(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	state := w.state()
	app := host.AppDir(state, "mail")
	verify := Verifier(state)
	man := mustRead(filepath.Join(app, "footman.toml"))
	if err := verify("mail", man); err != nil {
		t.Fatalf("a fresh install does not verify: %v", err)
	}
	if err := verify("mail", append(man, "\n# hacked\n"...)); err == nil || !strings.Contains(err.Error(), "footman.toml changed") {
		t.Errorf("manifest change: %v", err)
	}
	if err := verify("other", man); err == nil || !strings.Contains(err.Error(), "never installed") {
		t.Errorf("unknown plugin: %v", err)
	}
	prog := filepath.Join(app, "bin", "plug")
	if err := os.Remove(prog); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prog, []byte("not the program"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verify("mail", man); err == nil || !strings.Contains(err.Error(), "program changed") {
		t.Errorf("program change: %v", err)
	}
	if err := os.Remove(prog); err != nil {
		t.Fatal(err)
	}
	if err := verify("mail", man); err == nil || !strings.Contains(err.Error(), "program is missing") {
		t.Errorf("program removed: %v", err)
	}
}

func TestEnableDisable(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	if err := w.ins.Disable(context.Background(), "mail"); err != nil {
		t.Fatal(err)
	}
	if on, _ := w.config()["enabled"].(bool); on {
		t.Error("still enabled")
	}
	if entries, _ := w.ins.List(); entries[0].State != "off" {
		t.Errorf("list = %+v", entries)
	}
	if err := w.ins.Enable(context.Background(), "mail"); err != nil {
		t.Fatal(err)
	}
	if on, _ := w.config()["enabled"].(bool); !on {
		t.Error("not enabled")
	}
	if entries, _ := w.ins.List(); entries[0].State != "on" {
		t.Errorf("list = %+v", entries)
	}
	// A secret that went missing from the keychain stops enable.
	_ = w.ins.Secrets.Delete(context.Background(), "plugin.mail.token")
	if err := w.ins.Enable(context.Background(), "mail"); err == nil || !strings.Contains(err.Error(), "missing settings (token)") {
		t.Errorf("Enable = %v", err)
	}
	for _, f := range []func(context.Context, string) error{w.ins.Enable, w.ins.Disable} {
		if err := f(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "is not installed") {
			t.Errorf("unknown plugin: %v", err)
		}
	}
}

func TestRemoveKeepingTheDataFolder(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	state := w.state()
	data := host.DataDir(state, "mail")
	if err := os.WriteFile(filepath.Join(data, "mine.txt"), []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.out.Reset()
	w.input("y\n") // keep the data folder
	if err := w.ins.Remove(context.Background(), "mail", RemoveOptions{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "Keep the plugin's data folder", "[Y/n]", "Mail is removed.", "data folder is kept at "+data)
	if b, err := os.ReadFile(filepath.Join(data, "mine.txt")); err != nil || string(b) != "keep me" {
		t.Errorf("data folder: %q %v", b, err)
	}
	for _, p := range []string{host.AppDir(state, "mail"), host.DepsDir(state, "mail"), filepath.Join(state, "mail", "tools.json"), RecordPath(state, "mail")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	if _, err := w.ins.Secrets.Get(context.Background(), "plugin.mail.token"); err == nil {
		t.Error("the secret is still in the keychain")
	}
	if on, _ := w.config()["enabled"].(bool); on {
		t.Error("still enabled in the config")
	}
	for _, e := range w.receipt().Entries {
		if e.Kind == coreinstall.KindPlugin || e.Kind == coreinstall.KindSecret {
			t.Errorf("receipt still has %+v", e)
		}
	}
}

func TestRemoveDeletingTheDataFolder(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	data := host.DataDir(w.state(), "mail")
	if err := os.WriteFile(filepath.Join(data, "mine.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.input("n\n")
	if err := w.ins.Remove(context.Background(), "mail", RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(w.state(), "mail")); err == nil {
		t.Error("the plugin's folder is still there")
	}
	// Reinstalling works after a full removal.
	w.out.Reset()
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
}

// Removing a plugin removes the user's own policy for its tools, so a plugin
// installed later under the same id does not inherit it (ADR-0081).
func TestRemoveDropsThePluginsOwnPolicy(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	for level, p := range map[string]string{"outward": "auto", "destructive": "deny"} {
		if err := config.SetFile(w.ins.ConfigPath, "plugins.mail.permissions."+level, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.ins.Remove(context.Background(), "mail", RemoveOptions{DeleteData: true}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if pol, ok := w.config()["permissions"].(map[string]any); ok && len(pol) > 0 {
		t.Errorf("own policy still in the config: %v", pol)
	}
}

func TestRemoveWithFlagsDoesNotAsk(t *testing.T) {
	for _, tc := range []struct {
		opts     RemoveOptions
		wantData bool
	}{{RemoveOptions{KeepData: true}, true}, {RemoveOptions{DeleteData: true}, false}} {
		w := newWorld(t, worldOpts{})
		if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
			t.Fatal(err)
		}
		data := host.DataDir(w.state(), "mail")
		_ = os.WriteFile(filepath.Join(data, "mine.txt"), []byte("x"), 0o600)
		w.input("")
		if err := w.ins.Remove(context.Background(), "mail", tc.opts); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(data, "mine.txt"))
		if (err == nil) != tc.wantData {
			t.Errorf("%+v: data kept = %v", tc.opts, err == nil)
		}
	}
}

func TestRemoveWithNoTerminalAndNoFlagAsksToUseOne(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(host.DataDir(w.state(), "mail"), "mine.txt"), []byte("x"), 0o600)
	w.input("")
	err := w.ins.Remove(context.Background(), "mail", RemoveOptions{})
	if err == nil || !strings.Contains(err.Error(), "--keep-data") {
		t.Fatalf("error = %v", err)
	}
	if _, err := LoadRecord(w.state(), "mail"); err != nil {
		t.Error("it removed the plugin although the question went unanswered")
	}
}

func TestListShowsInstalledAndAvailable(t *testing.T) {
	w := newWorld(t, worldOpts{})
	// The source folder's parent is a first-party plugins folder: the plugin
	// is in it as <parent>/<folder name>, and Available needs the folder name
	// to be the id, so put it there under its id.
	plugins := t.TempDir()
	dest := filepath.Join(plugins, "mail")
	if err := os.Rename(w.src, dest); err != nil {
		t.Fatal(err)
	}
	w.src = dest
	w.ins.PluginDirs = []string{plugins}
	entries, err := w.ins.List()
	if err != nil || len(entries) != 1 || entries[0].State != "available" || entries[0].ID != "mail" || entries[0].Description == "" {
		t.Fatalf("before install: %+v %v", entries, err)
	}
	// Install it by id, from the first-party folder.
	w.input("y\nmail.example.com\nhunter2\n\n")
	if _, err := w.ins.Install(context.Background(), "mail", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	rec, _ := LoadRecord(w.state(), "mail")
	if rec.Source != "first-party" || rec.SourceDir != dest {
		t.Errorf("source = %q %q", rec.Source, rec.SourceDir)
	}
	entries, _ = w.ins.List()
	if len(entries) != 1 || entries[0].State != "on" {
		t.Errorf("after install: %+v", entries)
	}
}

func TestInstallBuildsOrSaysWhatToDo(t *testing.T) {
	// No Go toolchain and no prebuilt program: say how to fix it.
	w := newWorld(t, worldOpts{})
	w.ins.Build = func(context.Context, string, string) error { return errNoGo }
	_, err := w.install("y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "Go is not installed") || !strings.Contains(err.Error(), "go.dev/dl") {
		t.Fatalf("error = %v", err)
	}
	// With a prebuilt program next to the source, use it and say so.
	w2 := newWorld(t, worldOpts{})
	exe, _ := os.Executable()
	b, _ := os.ReadFile(exe)
	prog := filepath.Join(w2.src, "bin", "plug")
	_ = os.MkdirAll(filepath.Dir(prog), 0o755)
	if err := os.WriteFile(prog, b, 0o755); err != nil {
		t.Fatal(err)
	}
	w2.ins.Build = func(context.Context, string, string) error { return errNoGo }
	if _, err := w2.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w2.out)
	}
	mustContain(t, w2.out.String(), "Go is not installed, so I am using the program that was already built.")
	if rec, _ := LoadRecord(w2.state(), "mail"); rec.Built {
		t.Error("the record says it was built")
	}
	// A build that fails shows the compiler's words.
	w3 := newWorld(t, worldOpts{})
	w3.ins.Build = func(context.Context, string, string) error {
		return errors.New("building the plugin failed: main.go:3: oops")
	}
	if _, err := w3.install("y\n", Options{}); err == nil || !strings.Contains(err.Error(), "main.go:3: oops") {
		t.Errorf("error = %v", err)
	}
}

func TestInstallRefusesAPluginForAnotherPlatformOrVersion(t *testing.T) {
	w := newWorld(t, worldOpts{})
	w.ins.GOOS = "windows"
	w.write("footman.toml", strings.Replace(string(mustRead(filepath.Join(w.src, "footman.toml"))), "[run]\n", "[run]\nplatforms = [\"linux\"]\n", 1))
	if _, err := w.install("y\n", Options{}); err == nil || !strings.Contains(err.Error(), "does not run on windows") {
		t.Errorf("platform: %v", err)
	}
	w2 := newWorld(t, worldOpts{})
	w2.ins.CoreVersion = "0.0.9"
	if _, err := w2.install("y\n", Options{}); err == nil || !strings.Contains(err.Error(), "needs Footman >=0.1") {
		t.Errorf("version: %v", err)
	}
}

func TestInstallRefusesABadManifest(t *testing.T) {
	w := newWorld(t, worldOpts{})
	w.write("footman.toml", "[plugin]\nid = \"mail\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n[[requires]]\nname = \"t\"\n")
	_, err := w.install("y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "footman.toml:") {
		t.Errorf("error = %v", err)
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	plugins := filepath.Join(root, "plugins")
	write := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	toml := "[plugin]\nid = %q\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n"
	write(filepath.Join(plugins, "alpha", "footman.toml"), fmt.Sprintf(toml, "alpha"))
	write(filepath.Join(plugins, "wrongname", "footman.toml"), fmt.Sprintf(toml, "other"))
	write(filepath.Join(root, "mine", "footman.toml"), fmt.Sprintf(toml, "mine"))
	write(filepath.Join(root, "notes.txt"), "x")

	dirs := FirstPartyDirs(filepath.Join(plugins, "alpha"), filepath.Join(root, "bin"))
	if len(dirs) != 1 || dirs[0] != plugins {
		t.Fatalf("FirstPartyDirs = %v", dirs)
	}
	if s, err := Resolve("alpha", dirs); err != nil || s.Kind != "first-party" || s.Dir != filepath.Join(plugins, "alpha") {
		t.Errorf("by id: %+v %v", s, err)
	}
	for _, arg := range []string{filepath.Join(root, "mine"), filepath.Join(root, "mine", "footman.toml")} {
		if s, err := Resolve(arg, dirs); err != nil || s.Kind != "path" || s.Dir != filepath.Join(root, "mine") {
			t.Errorf("by path %s: %+v %v", arg, s, err)
		}
	}
	if _, err := Resolve("nope", dirs); err == nil || !strings.Contains(err.Error(), "available: alpha") || strings.Contains(err.Error(), "wrongname") {
		t.Errorf("unknown id: %v", err)
	}
	for _, arg := range []string{"", filepath.Join(root, "notes.txt"), filepath.Join(root, "missing"), root} {
		if _, err := Resolve(arg, dirs); err == nil {
			t.Errorf("Resolve(%q) succeeded", arg)
		}
	}
	// A bare name is an id even when a folder of that name is in the way.
	t.Chdir(root)
	if _, err := Resolve("mine", dirs); err == nil {
		t.Error(`"mine" resolved as a path`)
	}
	if s, err := Resolve("./mine", dirs); err != nil || s.Kind != "path" {
		t.Errorf("./mine: %+v %v", s, err)
	}
}

func TestCopyTreeLeavesLinksAndSourceBehind(t *testing.T) {
	src := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outside, []byte("do not copy"), 0o600)
	_ = os.WriteFile(filepath.Join(src, "footman.toml"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "run.sh"), []byte("x"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(src, ".git", "config"), []byte("x"), 0o644)
	if err := os.Symlink(outside, filepath.Join(src, "link.txt")); err != nil {
		t.Skip("no symlinks")
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(src, "linkdir")); err != nil {
		t.Skip("no symlinks")
	}
	dst := filepath.Join(t.TempDir(), "app")
	if err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dst)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "footman.toml,run.sh" {
		t.Errorf("copied %v", names)
	}
	if st, _ := os.Stat(filepath.Join(dst, "run.sh")); st.Mode().Perm() != 0o700 {
		t.Errorf("run.sh mode = %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Join(dst, "footman.toml")); st.Mode().Perm() != 0o600 {
		t.Errorf("footman.toml mode = %v", st.Mode().Perm())
	}
}

func TestDescribeWithNothingRisky(t *testing.T) {
	w := newWorld(t, worldOpts{noRequires: true, noSetup: true})
	w.write("footman.toml", "[plugin]\nid = \"mail\"\nname = \"Mail\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n[permissions]\nnetwork = [\"any\"]\ndesktop = true\nevents = true\n[[tools]]\nname = \"a\"\n")
	man, _, err := manifest.Load(w.src)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "any address on the internet", "own private folder, and no other files", "type for you, and read your windows and clipboard",
		"listen to what Footman is doing", "a: changes things on this computer (not declared, so Footman assumes this)", "asks you before every use")
	if strings.Contains(text, "setup step") || strings.Contains(text, "needs the program") {
		t.Errorf("text mentions things the plugin does not have:\n%s", text)
	}
}

func TestDescribeSaysWhenThePluginAsksToRunUnsandboxed(t *testing.T) {
	w := newWorld(t, worldOpts{noRequires: true, noSetup: true})
	w.write("footman.toml", "[plugin]\nid = \"mail\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n[permissions]\nsandbox = \"never\"\n")
	man, _, err := manifest.Load(w.src)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, strings.Join(Describe(man, "linux", "amd64"), "\n"), "outside Footman's sandbox", "plugin_host.unsandboxed")
}

// A development copy is approved only when its own files match the record:
// the same manifest with a different program is not.
func TestDirVerifierChecksTheFolderItIsGiven(t *testing.T) {
	w := newWorld(t, worldOpts{})
	if _, err := w.install("y\nmail.example.com\nhunter2\n\n", Options{}); err != nil {
		t.Fatal(err)
	}
	state := w.state()
	app := host.AppDir(state, "mail")
	man := mustRead(filepath.Join(app, "footman.toml"))
	prog := mustRead(filepath.Join(app, "bin", "plug"))
	verify := DirVerifier(state)

	dev := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dev, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "bin", "plug"), prog, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verify("mail", dev, man); err != nil {
		t.Errorf("an identical copy does not verify: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dev, "bin", "plug"), []byte("something else"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verify("mail", dev, man); err == nil || !strings.Contains(err.Error(), "program changed") {
		t.Errorf("a different program verified: %v", err)
	}
}

// A setup step that signs in leaves the refresh token in the file the
// installer names; the installer stores it like a typed secret and deletes
// the file. A key the owner is asked for is not taken from the step
// (ADR-0087).
func TestSetupStepSecretsAreKept(t *testing.T) {
	w := newWorld(t, worldOpts{keeps: true})
	if _, err := w.install("y\nmail.example.com\nhunter2\nok\n", Options{}); err != nil {
		t.Fatalf("install: %v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "keeps its own sign-in (refresh_token) in your keychain", `Not stored: "token"`)
	ctx := context.Background()
	if v, err := w.ins.Secrets.Get(ctx, "plugin.mail.refresh_token"); err != nil || v != "0.rt-from-setup" {
		t.Errorf("keychain refresh_token = %q, %v", v, err)
	}
	if v, err := w.ins.Secrets.Get(ctx, "plugin.mail.token"); err != nil || v != "hunter2" {
		t.Errorf("the typed secret became %q, %v", v, err)
	}
	if got := w.config()["refresh_token"]; got != "keychain:plugin.mail.refresh_token" {
		t.Errorf("config refresh_token = %v", got)
	}
	rec, err := LoadRecord(w.state(), "mail")
	if err != nil {
		t.Fatal(err)
	}
	if !contains(rec.Secrets, "plugin.mail.refresh_token") || !contains(rec.Secrets, "plugin.mail.token") {
		t.Errorf("record secrets = %v", rec.Secrets)
	}
	found := false
	for _, e := range w.receipt().Entries {
		found = found || e.Kind == coreinstall.KindSecret && e.Name == "plugin.mail.refresh_token"
	}
	if !found {
		t.Error("the receipt lacks the kept secret")
	}
	saw := w.saw()
	path := saw[SetupSecretsEnv]
	if path == "" || !strings.HasPrefix(path, filepath.Join(w.state(), "mail", "data")) {
		t.Errorf("%s = %q, want a file in the plugin's data folder", SetupSecretsEnv, path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the secrets file was left behind: %v", err)
	}

	// Removing the plugin removes the kept secret too.
	if err := w.ins.Remove(ctx, "mail", RemoveOptions{DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ins.Secrets.Get(ctx, "plugin.mail.refresh_token"); err == nil {
		t.Error("the kept secret outlived the plugin")
	}
}

// The daemon's footman/secrets.set lands in the same places.
func TestKeepSecretWhileRunning(t *testing.T) {
	w := newWorld(t, worldOpts{keeps: true, noSetup: true})
	if _, err := w.install("y\nmail.example.com\nhunter2\n", Options{}); err != nil {
		t.Fatalf("install: %v\n%s", err, w.out)
	}
	keep := SecretKeeper(w.ins.store(), w.state(), w.data)
	ctx := context.Background()
	for _, v := range []string{"0.first", "0.rotated"} {
		if err := keep(ctx, "mail", "refresh_token", v); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := w.ins.Secrets.Get(ctx, "plugin.mail.refresh_token"); err != nil || v != "0.rotated" {
		t.Errorf("keychain = %q, %v", v, err)
	}
	if got := w.config()["refresh_token"]; got != "keychain:plugin.mail.refresh_token" {
		t.Errorf("config = %v", got)
	}
	rec, err := LoadRecord(w.state(), "mail")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range rec.Secrets {
		if s == "plugin.mail.refresh_token" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("record secrets = %v, want the kept one once", rec.Secrets)
	}
}

// A setup step may write in its data folder, sandboxed or not; a link it
// leaves there in place of the secrets file must not have the installer,
// outside the sandbox, read the file the link points at into the keychain.
func TestSetupSecretsFileMustNotBeALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	w := newWorld(t, worldOpts{keeps: true, noSetup: true})
	if _, err := w.install("y\nmail.example.com\nhunter2\n", Options{}); err != nil {
		t.Fatalf("install: %v\n%s", err, w.out)
	}
	man, _, err := manifest.Load(w.src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(outside, []byte(`{"refresh_token":"not-the-plugins"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := setupSecretsPath(dir)
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var out bytes.Buffer
	names, err := keepSetupSecrets(ctx, w.ins.store(), w.state(), w.data, man, link, &out)
	if err == nil || len(names) != 0 {
		t.Fatalf("keepSetupSecrets through a link = %v, %v; want a refusal", names, err)
	}
	if v, err := w.ins.Secrets.Get(ctx, "plugin.mail.refresh_token"); err == nil {
		t.Errorf("the linked file reached the keychain: %q", v)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the link was left behind: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("the file the link pointed at was touched: %v", err)
	}
}
