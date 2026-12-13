package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

// TestMain lets the test binary stand in for a plugin's program: a plugin
// whose command is this binary and --testplugin speaks MCP.
func TestMain(m *testing.M) {
	testplugin.RunIfChild()
	// Tests never see or restart the owner's real service.
	serviceActive = func(context.Context) bool { return false }
	restartService = func(context.Context) error { return errors.New("tests do not restart services") }
	// Tests run plugins as they are, with or without bubblewrap here.
	pluginSandbox = func(*config.Config, string, string, string, func(string, ...any)) *sandbox.Policy { return nil }
	os.Exit(m.Run())
}

// pluginsFolder makes <dir>/mail with a prebuilt program (a copy of the
// test binary), as a first-party plugins folder would hold.
func pluginsFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "plugins")
	app := filepath.Join(dir, "mail")
	if err := os.MkdirAll(filepath.Join(app, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "bin", "plug"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	toml := `[plugin]
id = "mail"
name = "Mail"
version = "1.0.0"
description = "Read your mail by voice"
[run]
command = ["./bin/plug", "--testplugin"]
[permissions]
network = ["imap.example.com"]
[config]
host = { type = "string", required = true, prompt = "Your mail server" }
[[tools]]
name = "echo"
permission = "read"
`
	if err := os.WriteFile(filepath.Join(app, "footman.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPluginCommandEndToEnd(t *testing.T) {
	_, p := installEnv(t, "")
	plugins := pluginsFolder(t)
	t.Setenv("FOOTMAN_PLUGINS_DIR", plugins)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	// The checkout's own plugins folder is found from the working folder,
	// as it is for a developer running footman from the source tree.
	cfgPath := filepath.Join(p.Paths().Config(), "config.toml")

	code, out, errs := runCmd("plugin", "list")
	if code != 0 || !strings.Contains(out, "You can install:") || !strings.Contains(out, "Mail 1.0.0") || !strings.Contains(out, "Read your mail by voice") || strings.Contains(out, "Installed:") {
		t.Fatalf("list = %d\n%s%s", code, out, errs)
	}

	// Say no: nothing changes.
	stdin = strings.NewReader("n\n")
	code, out, _ = runCmd("plugin", "install", "mail")
	if code != 1 || !strings.Contains(out, "Do you want to install Mail? [y/N]") || !strings.Contains(out, "Nothing was installed.") {
		t.Fatalf("declined install = %d\n%s", code, out)
	}

	// Say yes.
	stdin = strings.NewReader("y\nmail.example.com\n")
	code, out, errs = runCmd("plugin", "install", "mail")
	if code != 0 {
		t.Fatalf("install = %d\n%s%s", code, out, errs)
	}
	for _, want := range []string{"imap.example.com", "Your mail server: ", "Mail is installed and switched on.", "systemctl --user restart footman"} {
		if !strings.Contains(out, want) {
			t.Errorf("install output lacks %q:\n%s", want, out)
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Plugin("mail")["host"] != "mail.example.com" || cfg.Plugin("mail")["enabled"] != true {
		t.Errorf("config = %v", cfg.Plugin("mail"))
	}
	if _, err := os.Stat(filepath.Join(p.Paths().Data(), "install-receipt.json")); err != nil {
		t.Errorf("no receipt: %v", err)
	}

	code, out, _ = runCmd("plugin", "list")
	if code != 0 || !strings.Contains(out, "Installed:") || !strings.Contains(out, "[on]") {
		t.Errorf("list after install:\n%s", out)
	}

	if code, out, errs = runCmd("plugin", "disable", "mail"); code != 0 || !strings.Contains(out, "switched off") {
		t.Errorf("disable = %d\n%s%s", code, out, errs)
	}
	if code, out, errs = runCmd("plugin", "enable", "mail"); code != 0 || !strings.Contains(out, "switched on") {
		t.Errorf("enable = %d\n%s%s", code, out, errs)
	}

	stdin = strings.NewReader("")
	if code, _, errs = runCmd("plugin", "remove", "mail"); code != 0 {
		// The data folder is empty, so there is nothing to ask.
		t.Errorf("remove = %d: %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(p.Paths().Data(), "plugins", "mail", "app")); err == nil {
		t.Error("the plugin is still installed")
	}
}

func TestPluginCommandUsage(t *testing.T) {
	installEnv(t, "")
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"plugin"}, 2, "Usage: footman plugin"},
		{[]string{"plugin", "help"}, 0, "install <name|path>"},
		{[]string{"plugin", "frobnicate"}, 2, `unknown command "frobnicate"`},
		{[]string{"plugin", "install"}, 2, "expected 1 argument"},
		{[]string{"plugin", "list", "extra"}, 2, "expected 0 argument"},
		{[]string{"plugin", "remove", "--keep-data", "--delete-data", "x"}, 2, "cannot be used together"},
		{[]string{"plugin", "install", "nope"}, 1, `there is no plugin called "nope"`},
		{[]string{"plugin", "enable", "nope"}, 1, "is not installed"},
		{[]string{"plugin", "help"}, 0, "mcp:npx:<package>"},
		// Flags after the address, and an address with no hash.
		{[]string{"plugin", "install", "https://example.com/p.tar.gz", "--yes"}, 1, "needs its SHA-256"},
		{[]string{"plugin", "install", "https://example.com/p.tar.gz", "--sha256", "abc"}, 1, "is not a SHA-256"},
		{[]string{"plugin", "install", "git+https://example.com/p.git@main"}, 1, "not a full commit id"},
		{[]string{"plugin", "install", "a", "b"}, 2, "expected 1 argument(s), got 2"},
		// What follows -- belongs to an MCP server, not to the command.
		{[]string{"plugin", "install", "nope", "--", "--yes"}, 1, "arguments after -- are for an MCP server"},
		{[]string{"plugin", "install", "mcp:docker:x", "--", "/srv"}, 1, "mcp:npx:<npm package>"},
	} {
		code, out, errs := runCmd(tc.args...)
		if code != tc.code || !strings.Contains(out+errs, tc.want) {
			t.Errorf("%v = %d\n%s%s\nwant %q", tc.args, code, out, errs, tc.want)
		}
	}
	if !strings.Contains(usage(), "plugin") {
		t.Error("the help does not list the plugin command")
	}
}

// A plugin change restarts the running service, so the change takes effect
// without the user doing it; list does not.
func TestPluginCommandRestartsTheService(t *testing.T) {
	installEnv(t, "")
	t.Setenv("FOOTMAN_PLUGINS_DIR", pluginsFolder(t))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	oldActive, oldRestart := serviceActive, restartService
	t.Cleanup(func() { serviceActive, restartService = oldActive, oldRestart })
	restarted := 0
	serviceActive = func(context.Context) bool { return true }
	restartService = func(context.Context) error { restarted++; return nil }

	if code, out, errs := runCmd("plugin", "list"); code != 0 || restarted != 0 {
		t.Fatalf("list = %d, restarted %d times\n%s%s", code, restarted, out, errs)
	}
	stdin = strings.NewReader("y\nmail.example.com\n")
	code, out, errs := runCmd("plugin", "install", "mail")
	if code != 0 || restarted != 1 {
		t.Fatalf("install = %d, restarted %d times\n%s%s", code, restarted, out, errs)
	}
	if !strings.Contains(out, "Footman restarts now") || strings.Contains(out, "systemctl --user restart") {
		t.Errorf("install output should say Footman restarts, not ask the user to:\n%s", out)
	}
	if code, _, errs = runCmd("plugin", "disable", "mail"); code != 0 || restarted != 2 {
		t.Errorf("disable = %d, restarted %d times: %s", code, restarted, errs)
	}
}

// `footman plugin list` ends with whether plugins run in the sandbox, and
// how to fix it when bubblewrap does not work (ADR-0080).
func TestPrintSandbox(t *testing.T) {
	found := func(string) (string, error) { return "/usr/bin/bwrap", nil }
	runOK := func(context.Context, []string) (string, error) { return "bubblewrap 0.9.0\n", nil }
	runFail := func(_ context.Context, argv []string) (string, error) {
		if argv[1] == "--version" {
			return "bubblewrap 0.9.0\n", nil
		}
		return "bwrap: setting up uid map: Permission denied\n", errors.New("exit status 1")
	}
	cases := []struct {
		name string
		p    *sandbox.Policy
		want []string
	}{
		{"works", &sandbox.Policy{Mode: sandbox.Auto, Prober: sandbox.Prober{GOOS: "linux", LookPath: found, Run: runOK}},
			[]string{"Sandbox: on (bubblewrap 0.9.0)"}},
		{"broken", &sandbox.Policy{Mode: sandbox.Auto, Prober: sandbox.Prober{GOOS: "linux", LookPath: found, Run: runFail, Root: t.TempDir()}},
			[]string{"Sandbox: off, so plugins run with your full rights", "setting up uid map"}},
		{"required", &sandbox.Policy{Mode: sandbox.Always, Prober: sandbox.Prober{GOOS: "linux", LookPath: func(string) (string, error) { return "", errors.New("no") }}},
			[]string{"no plugin starts", "sudo apt install bubblewrap"}},
		{"never", &sandbox.Policy{Mode: sandbox.Never}, []string{"plugin_host.sandbox is never"}},
	}
	for _, c := range cases {
		var b strings.Builder
		printSandbox(context.Background(), c.p, &b)
		for _, w := range c.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%s: %q lacks %q", c.name, b.String(), w)
			}
		}
	}
	var b strings.Builder
	printSandbox(context.Background(), nil, &b)
	if b.Len() != 0 {
		t.Errorf("no policy printed %q", b.String())
	}
}
