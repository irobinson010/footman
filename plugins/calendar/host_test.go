package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// childArg makes the test binary act as the plugin, so the plugin host can
// start it like the real thing.
const childArg = "--calendar-plugin-child"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString("calendar plugin: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

type notices struct {
	mu   sync.Mutex
	list []host.Notice
}

func (n *notices) add(x host.Notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, x)
}

func (n *notices) all() []host.Notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]host.Notice(nil), n.list...)
}

// hostRig loads the real footman.toml through the plugin host. The test
// binary stands in for the plugin, with the clock and zone fixed, and the
// owner's settings arrive as FOOTMAN_CONFIG_* variables.
func hostRig(t *testing.T, now string, approved bool, env ...string) (*host.Host, *notices) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	real, err := os.ReadFile("footman.toml")
	if err != nil {
		t.Fatal(err)
	}
	var cmd []string
	for _, c := range []string{exe, childArg, "--now", now, "--tz", "America/New_York", "--tick", "50ms", "--settle", "500ms"} {
		cmd = append(cmd, strconv.Quote(c))
	}
	text := strings.Replace(string(real), `command = ["./bin/calendar-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "calendar"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "calendar", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	ns := &notices{}
	cfg := host.Config{
		DevDir: dev, Enabled: []string{"calendar"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv:     append(env, "GORACE=atexit_sleep_ms=0"),
		Logf:         t.Logf,
		Announce:     ns.add,
		StartTimeout: 20 * time.Second, CallTimeout: 20 * time.Second, StopGrace: time.Second,
	}
	if approved {
		cfg.Approve = func(string, string, []byte) error { return nil }
	}
	h, err := host.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h, ns
}

func hostTool(t *testing.T, h *host.Host, name string) plugins.Tool {
	t.Helper()
	var names []string
	for _, tl := range h.Tools() {
		if tl.Spec().Name == name {
			return tl
		}
		names = append(names, tl.Spec().Name)
	}
	t.Fatalf("no tool %q; have %v", name, names)
	return nil
}

func TestManifest(t *testing.T) {
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Tools) != len(toolDefs) {
		t.Fatalf("manifest has %d tools, the plugin lists %d", len(man.Tools), len(toolDefs))
	}
	for _, d := range toolDefs {
		decl, ok := man.Tool(d.Name)
		if !ok || decl.Permission != plugins.Read {
			t.Errorf("%s: footman.toml declares %+v (found %v), want read", d.Name, decl, ok)
		}
	}
	if !man.Run.Background || man.Setup.Command[1] != "setup" {
		t.Errorf("run = %+v, setup = %+v", man.Run, man.Setup)
	}
	// Every address and password is a secret, and the questions come in
	// a sensible order: each calendar's name, address, user name and
	// password together.
	for k, spec := range man.Config {
		if (k == "url" || strings.HasSuffix(k, "_url") || strings.HasSuffix(k, "_password")) && spec.Type != "secret" {
			t.Errorf("%s is not a secret", k)
		}
	}
	want := []string{"url", "account1_name", "account1_user", "account1_user_password"}
	for n := 2; n <= maxAccounts; n++ {
		p := "account" + strconv.Itoa(n) + "_"
		want = append(want, p+"name", p+"url", p+"user", p+"user_password")
	}
	want = append(want, "reminders")
	if got := man.AskedKeys(); !slices.Equal(got, want) {
		t.Errorf("asked keys:\n  %v\nwant\n  %v", got, want)
	}
}

func TestCallsAndRemindersThroughThePluginHost(t *testing.T) {
	feed := newICSServer(t, "personal.ics")
	// 2:50 pm on Monday December 14: the dentist is at 3.
	h, ns := hostRig(t, "2026-12-14T14:50:00-05:00", true,
		"FOOTMAN_CONFIG_URL="+feed.url(), "FOOTMAN_CONFIG_REMINDERS=10m")
	for _, d := range toolDefs {
		// Approved, so the reads run without a click (ADR-0058).
		spec := hostTool(t, h, "calendar__"+d.Name).Spec()
		if spec.Permission != plugins.Read || spec.AlwaysConfirm {
			t.Errorf("%s: permission %v, always-confirm %v", d.Name, spec.Permission, spec.AlwaysConfirm)
		}
	}
	ctx := context.Background()
	res, err := hostTool(t, h, "calendar__calendar_events").Run(ctx, json.RawMessage(`{"range":"tomorrow"}`))
	if err != nil || res.IsError || !res.Untrusted || res.Text != "Tomorrow: Gym 7 to 7:45 am, Call with Sam Lee 3 to 4 pm." {
		t.Fatalf("calendar_events = %+v, %v", res, err)
	}
	res, err = hostTool(t, h, "calendar__calendar_free").Run(ctx, json.RawMessage(`{"time":"3 pm"}`))
	if err != nil || res.IsError || !strings.HasPrefix(res.Text, "No, today from 3 to 3:30 pm you have Dentist") {
		t.Fatalf("calendar_free = %+v, %v", res, err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for len(ns.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	n := ns.all()
	if len(n) != 1 || n[0].Text != "Dentist in 10 minutes." || !n[0].Speak || n[0].Plugin != "calendar" {
		t.Fatalf("notices = %+v", n)
	}
	time.Sleep(300 * time.Millisecond)
	if n := ns.all(); len(n) != 1 {
		t.Errorf("told again: %+v", n)
	}
}

func TestNoRemindersUnlessAskedFor(t *testing.T) {
	feed := newICSServer(t, "personal.ics")
	h, ns := hostRig(t, "2026-12-14T14:50:00-05:00", true, "FOOTMAN_CONFIG_URL="+feed.url())
	if _, err := hostTool(t, h, "calendar__next_event").Run(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(800 * time.Millisecond)
	if n := ns.all(); len(n) != 0 {
		t.Fatalf("reminders are off, but: %+v", n)
	}
	if n := feed.fetches.Load(); n != 1 {
		t.Errorf("fetched %d times with reminders off", n)
	}
}

func TestUnapprovedPluginDoesNotRunInTheBackground(t *testing.T) {
	feed := newICSServer(t, "personal.ics")
	h, _ := hostRig(t, "2026-12-14T14:50:00-05:00", false, "FOOTMAN_CONFIG_URL="+feed.url(), "FOOTMAN_CONFIG_REMINDERS=10m")
	time.Sleep(800 * time.Millisecond)
	for _, s := range h.Status() {
		if s.Running {
			t.Fatal("an unapproved background plugin was started without a call")
		}
	}
	if n := feed.fetches.Load(); n != 0 {
		t.Errorf("fetched %d times", n)
	}
}
