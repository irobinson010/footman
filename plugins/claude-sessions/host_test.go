package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
const childArg = "--claude-sessions-plugin-child"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString("claude-sessions plugin: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// liveFixture copies the fixture and points the live sessions at this test
// process, so the real liveness check passes for them and fails for 1002.
func liveFixture(t *testing.T) string {
	t.Helper()
	dir := copyFixture(t)
	for _, pid := range []int{1001, 1003, 1004, 1005} {
		editSession(t, dir, pid, func(m map[string]any) { m["pid"] = os.Getpid(); delete(m, "procStart") })
	}
	editSession(t, dir, 1002, func(m map[string]any) { m["pid"] = 1 << 30 })
	return dir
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

// hostRig loads the real footman.toml through the plugin host, approved as
// `footman plugin install` would leave it.
func hostRig(t *testing.T, claude string, approved bool) (*host.Host, *notices) {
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
	for _, c := range []string{exe, childArg, "--poll", "50ms", "--wait-settle", "100ms"} {
		cmd = append(cmd, strconv.Quote(c))
	}
	text := strings.Replace(string(real), `command = ["./bin/claude-sessions-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "claude-sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "claude-sessions", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	ns := &notices{}
	cfg := host.Config{
		DevDir: dev, Enabled: []string{"claude-sessions"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv:     []string{"FOOTMAN_CONFIG_CLAUDE_DIR=" + claude, "GORACE=atexit_sleep_ms=0"},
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

func TestToolsLoadThroughThePluginHost(t *testing.T) {
	h, _ := hostRig(t, liveFixture(t), true)
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Tools) != len(toolDefs) || len(h.Tools()) != len(toolDefs) {
		t.Fatalf("manifest has %d tools, host loaded %d, plugin lists %d", len(man.Tools), len(h.Tools()), len(toolDefs))
	}
	for _, d := range toolDefs {
		decl, ok := man.Tool(d.Name)
		if !ok || decl.Permission != plugins.Read || len(decl.Phrases) == 0 {
			t.Errorf("%s: footman.toml declares %+v (found %v), want read with phrases", d.Name, decl, ok)
		}
		// Approved, so the reads run without a click (ADR-0058).
		spec := hostTool(t, h, "claude-sessions__"+d.Name).Spec()
		if spec.Permission != plugins.Read || spec.AlwaysConfirm {
			t.Errorf("%s: permission %v, always-confirm %v", d.Name, spec.Permission, spec.AlwaysConfirm)
		}
	}
	if !man.Run.Background || len(man.Permissions.Network) != 0 {
		t.Errorf("run = %+v, network = %v", man.Run, man.Permissions.Network)
	}
}

func TestCallsAndAlertsThroughThePluginHost(t *testing.T) {
	dir := liveFixture(t)
	h, ns := hostRig(t, dir, true)
	ctx := context.Background()

	res, err := hostTool(t, h, "claude-sessions__list_sessions").Run(ctx, json.RawMessage(`{}`))
	if err != nil || res.IsError || !res.Untrusted || !strings.HasPrefix(res.Text, "You have 4 Claude sessions running. footman is working") {
		t.Fatalf("list = %+v, %v", res, err)
	}
	res, err = hostTool(t, h, "claude-sessions__session_status").Run(ctx, json.RawMessage(`{"name":"footman"}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "pull request 42") {
		t.Fatalf("status = %+v, %v", res, err)
	}

	// The plugin runs in the background and watches. Give it a look to
	// learn what is there, then make a session wait for the owner.
	time.Sleep(300 * time.Millisecond)
	if n := ns.all(); len(n) != 0 {
		t.Fatalf("announced what was already there: %+v", n)
	}
	editSession(t, dir, 1004, func(m map[string]any) { m["status"] = "waiting_for_permission" })
	deadline := time.Now().Add(10 * time.Second)
	for len(ns.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	n := ns.all()
	if len(n) != 1 || n[0].Text != "Claude session notes is waiting for you." || !n[0].Speak || n[0].Plugin != "claude-sessions" {
		t.Fatalf("notices = %+v", n)
	}
	time.Sleep(300 * time.Millisecond)
	if n := ns.all(); len(n) != 1 {
		t.Errorf("told again: %+v", n)
	}
}

func TestUnapprovedPluginDoesNotWatch(t *testing.T) {
	dir := liveFixture(t)
	h, _ := hostRig(t, dir, false)
	time.Sleep(300 * time.Millisecond)
	for _, s := range h.Status() {
		if s.Running {
			t.Fatal("an unapproved background plugin was started without a call")
		}
	}
}
