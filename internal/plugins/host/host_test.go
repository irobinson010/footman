package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

func TestMain(m *testing.M) {
	testplugin.RunIfChild()
	os.Exit(m.Run())
}

// rig is a development folder with plugins in it, a state folder and the
// journal and notifications the host wrote.
type rig struct {
	t     *testing.T
	dev   string
	state string

	mu    sync.Mutex
	logs  []string
	notes []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return &rig{t: t, dev: t.TempDir(), state: t.TempDir()}
}

func (r *rig) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *rig) journal() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.logs, "\n")
}

func (r *rig) notified() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.notes...)
}

// plugin writes dev/<id>/footman.toml for the fixture started with flags;
// extra is appended to the manifest.
func (r *rig) plugin(id string, flags []string, extra string) string {
	r.t.Helper()
	dir := filepath.Join(r.dev, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	var cmd []string
	for _, c := range testplugin.Command(flags...) {
		cmd = append(cmd, strconv.Quote(c))
	}
	toml := fmt.Sprintf("[plugin]\nid = %q\nname = \"Fixture\"\nversion = \"1.0.0\"\n[run]\ncommand = [%s]\n%s\n", id, strings.Join(cmd, ", "), extra)
	if err := os.WriteFile(filepath.Join(dir, "footman.toml"), []byte(toml), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// host builds a Host over the rig with fast timings; edit may change them.
func (r *rig) host(enabled []string, edit func(*host.Config)) *host.Host {
	r.t.Helper()
	cfg := host.Config{
		DevDir: r.dev, Enabled: enabled, StateDir: r.state, CoreVersion: "0.1.0",
		Logf: r.logf,
		Notify: func(s string) {
			r.mu.Lock()
			r.notes = append(r.notes, s)
			r.mu.Unlock()
		},
		StartTimeout: 5 * time.Second, CallTimeout: 5 * time.Second, StopGrace: 500 * time.Millisecond,
		BackoffBase: 50 * time.Millisecond, BackoffMax: 200 * time.Millisecond,
		// The race detector makes a child wait a second before it exits.
		ExtraEnv: []string{"GORACE=atexit_sleep_ms=0"},
	}
	if edit != nil {
		edit(&cfg)
	}
	h, err := host.New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = h.Close() })
	return h
}

func (r *rig) load(h *host.Host) {
	r.t.Helper()
	if err := h.Load(context.Background()); err != nil {
		r.t.Fatalf("Load: %v\njournal:\n%s", err, r.journal())
	}
}

func tool(t *testing.T, h *host.Host, name string) plugins.Tool {
	t.Helper()
	for _, tl := range h.Tools() {
		if tl.Spec().Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %q in %v", name, toolNames(h))
	return nil
}

func toolNames(h *host.Host) []string {
	var n []string
	for _, tl := range h.Tools() {
		n = append(n, tl.Spec().Name)
	}
	return n
}

func run(t *testing.T, h *host.Host, name, args string) (plugins.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return tool(t, h, name).Run(ctx, json.RawMessage(args))
}

// starts counts the "start" lines the fixture logged.
func starts(t *testing.T, log string) int {
	t.Helper()
	b, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "start ")
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func running(h *host.Host, id string) bool {
	for _, s := range h.Status() {
		if s.ID == id {
			return s.Running
		}
	}
	return false
}

func TestLoadListsToolsAndCachesThem(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "[[tools]]\nname = \"echo\"\npermission = \"read\"\nphrases = [\"say {text}\"]\n")

	h := r.host([]string{"fx"}, nil)
	r.load(h)
	if n := starts(t, log); n != 1 {
		t.Fatalf("plugin started %d times to list its tools, want 1", n)
	}
	if running(h, "fx") {
		t.Error("the plugin keeps running after listing its tools")
	}
	names := toolNames(h)
	if len(names) != len(testplugin.Tools) || names[0] != "fx__ask" {
		t.Errorf("tools = %v", names)
	}
	spec := tool(t, h, "fx__echo").Spec()
	// Declared "read", but plugin tools are never below Act, and always ask.
	if spec.Permission != plugins.Act || !spec.AlwaysConfirm {
		t.Errorf("echo: permission %v, AlwaysConfirm %v; want act, true", spec.Permission, spec.AlwaysConfirm)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if len(spec.Phrases) != 1 || spec.Phrases[0] != "say {text}" || !strings.Contains(string(spec.Schema), `"text"`) {
		t.Errorf("echo spec = %+v", spec)
	}
	if !strings.HasPrefix(spec.Description, "Echo the text back.") || !strings.Contains(spec.Description, "Fixture plugin") {
		t.Errorf("description = %q", spec.Description)
	}
	// No entry and no annotation: act. No entry and a destructiveHint: destructive.
	if tool(t, h, "fx__pid").Spec().Permission != plugins.Act {
		t.Error("an undeclared, unannotated tool is not act")
	}
	if tool(t, h, "fx__crash").Spec().Permission != plugins.Destructive {
		t.Error("destructiveHint did not make the tool destructive")
	}

	// A second host over the same state reads the cache: no process at all.
	h2 := r.host([]string{"fx"}, nil)
	r.load(h2)
	if n := starts(t, log); n != 1 {
		t.Errorf("a cached plugin was started again (%d starts)", n)
	}
	if len(h2.Tools()) != len(names) {
		t.Errorf("cached tools = %v", toolNames(h2))
	}
}

func TestToolListPagination(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", []string{"-paginate"}, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	if got := len(h.Tools()); got != len(testplugin.Tools) {
		t.Errorf("got %d tools over %d pages", got, len(testplugin.Tools))
	}
}

func TestCacheInvalidatedByManifestChange(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	dir := r.plugin("fx", []string{"-log", log}, "")
	r.load(r.host([]string{"fx"}, nil))
	r.plugin("fx", []string{"-log", log}, "") // the same text
	r.load(r.host([]string{"fx"}, nil))
	if n := starts(t, log); n != 1 {
		t.Fatalf("unchanged manifest: %d starts, want 1", n)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "footman.toml"))
	if err := os.WriteFile(filepath.Join(dir, "footman.toml"), []byte(strings.Replace(string(b), "1.0.0", "1.1.0", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	r.load(r.host([]string{"fx"}, nil))
	if n := starts(t, log); n != 2 {
		t.Errorf("a new version: %d starts, want 2", n)
	}
}

func TestCapabilityDetection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		want  int
	}{
		{"plain MCP server", nil, 0},
		{"footman plugin", []string{"-footman"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.plugin("fx", tc.flags, "")
			h := r.host([]string{"fx"}, nil)
			r.load(h)
			st := h.Status()
			if len(st) != 1 || st[0].Footman != tc.want || len(st[0].Tools) != len(testplugin.Tools) {
				t.Errorf("status = %+v, want footman %d", st, tc.want)
			}
			// It works the same either way.
			res, err := run(t, h, "fx__echo", `{"text":"hi"}`)
			if err != nil || res.Text != "echo: hi" {
				t.Errorf("echo = %+v, %v", res, err)
			}
		})
	}
}

func TestLazyStartAndResultMapping(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "")
	r.load(r.host([]string{"fx"}, nil)) // fills the cache

	h := r.host([]string{"fx"}, func(c *host.Config) { c.MaxResult = 100 })
	r.load(h)
	if n := starts(t, log); n != 1 || running(h, "fx") {
		t.Fatalf("loading from the cache started the plugin (%d starts)", n)
	}

	res, err := run(t, h, "fx__echo", `{"text":"hello"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "echo: hello" || !res.Untrusted || res.IsError {
		t.Errorf("echo = %+v, want untrusted text", res)
	}
	if n := starts(t, log); n != 2 || !running(h, "fx") {
		t.Errorf("first call: %d starts, running %v; want a lazy start", n, running(h, "fx"))
	}

	res, err = run(t, h, "fx__mixed", ``) // empty arguments become {}
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "line one\n[image omitted: image/png]\nline two" || string(res.Data) != `{"count":2}` || !res.Untrusted {
		t.Errorf("mixed = %+v", res)
	}

	res, err = run(t, h, "fx__fail", `{}`)
	if err != nil || !res.IsError || res.Text != "something went wrong" || !res.Untrusted {
		t.Errorf("fail = %+v, %v; want an error result the AI can see", res, err)
	}

	res, err = run(t, h, "fx__rpcerror", `{}`)
	if err == nil || !strings.Contains(err.Error(), "the tool blew up") || !res.Untrusted {
		t.Errorf("rpcerror = %+v, %v; want a Go error with the untrusted flag", res, err)
	}

	res, err = run(t, h, "fx__big", `{"n":5000}`)
	if err != nil || len(res.Text) > 200 || !strings.Contains(res.Text, "[output cut at 100 bytes]") {
		t.Errorf("big = %d bytes, %v", len(res.Text), err)
	}
}

func TestPluginEnvironmentAndFolders(t *testing.T) {
	t.Setenv("FOOTMAN_TEST_SECRET", "hunter2")
	t.Setenv("ANTHROPIC_API_KEY", "sk-test")
	r := newRig(t)
	dir := r.plugin("fx", nil, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)

	res, err := run(t, h, "fx__env", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Split(res.Text, ",")
	has := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	if has("FOOTMAN_TEST_SECRET") || has("ANTHROPIC_API_KEY") {
		t.Errorf("plugin inherited secrets: %v", names)
	}
	for _, want := range []string{"PATH", "HOME", "FOOTMAN_PLUGIN_ID", "FOOTMAN_PLUGIN_DIR", "FOOTMAN_PLUGIN_DATA"} {
		if !has(want) {
			t.Errorf("plugin environment lacks %s: %v", want, names)
		}
	}
	res, err = run(t, h, "fx__cwd", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	got, _ := filepath.EvalSymlinks(res.Text)
	if got != want {
		t.Errorf("working directory = %q, want the plugin folder %q", got, want)
	}
	if st, err := os.Stat(filepath.Join(r.state, "fx", "data")); err != nil || !st.IsDir() {
		t.Errorf("no data folder: %v", err)
	}
}

func TestStderrGoesToTheJournalWithAPrefix(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", []string{"-stderr-lines", "2"}, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	eventually(t, "stderr lines in the journal", func() bool {
		return strings.Contains(r.journal(), "plugin fx: fixture says line 1") && strings.Contains(r.journal(), "plugin fx: fixture says line 2")
	})
}

func TestIdleStopAndRestart(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "idle_timeout = \"150ms\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)

	res, err := run(t, h, "fx__pid", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	first := res.Text
	if !running(h, "fx") {
		t.Fatal("not running after a call")
	}
	eventually(t, "the idle stop", func() bool { return !running(h, "fx") })
	if !strings.Contains(r.journal(), "plugin fx: stopping after 150ms idle") {
		t.Errorf("journal lacks the idle stop:\n%s", r.journal())
	}

	res, err = run(t, h, "fx__pid", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text == first {
		t.Errorf("pid %s after the idle stop is the old process", first)
	}
	if n := starts(t, log); n != 3 { // listing, first call, restart
		t.Errorf("starts = %d, want 3", n)
	}
}

func TestIdleTimerWaitsForRunningCalls(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "idle_timeout = \"100ms\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	// A call that outlasts the idle timeout does not get the plugin stopped
	// under it.
	res, err := run(t, h, "fx__sleep", `{"ms":400}`)
	if err != nil || res.Text != "slept" {
		t.Fatalf("sleep = %+v, %v", res, err)
	}
	if !running(h, "fx") {
		t.Error("the plugin was stopped while a call was running")
	}
}

func TestCrashBackoffAndDisable(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)

	// Crash one: the call fails and the next one is told to wait.
	_, err := run(t, h, "fx__crash", `{}`)
	if err == nil || !strings.Contains(err.Error(), "stopped while running crash") {
		t.Fatalf("crash call error = %v", err)
	}
	_, err = run(t, h, "fx__echo", `{"text":"x"}`)
	if !errors.Is(err, host.ErrBackoff) {
		t.Fatalf("call right after a crash: %v, want ErrBackoff", err)
	}
	time.Sleep(80 * time.Millisecond)
	res, err := run(t, h, "fx__echo", `{"text":"back"}`)
	if err != nil || res.Text != "echo: back" {
		t.Fatalf("after the backoff: %+v, %v", res, err)
	}
	// A success resets the count, so these are crashes 1, 2 and 3 again.
	for i := range 3 {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}
		if _, err := run(t, h, "fx__crash", `{}`); err == nil {
			t.Fatalf("crash %d did not fail", i+1)
		}
	}
	time.Sleep(300 * time.Millisecond)
	_, err = run(t, h, "fx__echo", `{"text":"x"}`)
	if !errors.Is(err, host.ErrDisabled) {
		t.Fatalf("after three crashes: %v, want ErrDisabled", err)
	}
	if st := h.Status()[0]; !st.Disabled || st.Crashes != 3 {
		t.Errorf("status = %+v", st)
	}
	if n := r.notified(); len(n) != 1 || !strings.Contains(n[0], "Fixture") {
		t.Errorf("notifications = %q, want one about the plugin being switched off", n)
	}
	if !strings.Contains(r.journal(), "switching it off") {
		t.Errorf("journal lacks the disable line:\n%s", r.journal())
	}

	if err := h.Reenable("fx"); err != nil {
		t.Fatal(err)
	}
	if res, err := run(t, h, "fx__echo", `{"text":"again"}`); err != nil || res.Text != "echo: again" {
		t.Errorf("after Reenable: %+v, %v", res, err)
	}
	if err := h.Reenable("nope"); err == nil {
		t.Error("Reenable of an unknown plugin succeeded")
	}
}

func TestBackoffGrows(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "")
	h := r.host([]string{"fx"}, func(c *host.Config) {
		c.BackoffBase, c.BackoffMax, c.MaxCrashes = 100*time.Millisecond, time.Second, 5
	})
	r.load(h)
	run(t, h, "fx__crash", `{}`) //nolint:errcheck // the crash is the point
	time.Sleep(120 * time.Millisecond)
	run(t, h, "fx__crash", `{}`) //nolint:errcheck
	// The second crash waits twice as long: 100 ms is not enough.
	time.Sleep(120 * time.Millisecond)
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); !errors.Is(err, host.ErrBackoff) {
		t.Errorf("after 120 ms of a 200 ms backoff: %v, want ErrBackoff", err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); err != nil {
		t.Errorf("after the backoff: %v", err)
	}
}

func TestCallTimeoutCancelsAndKeepsThePlugin(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "")
	h := r.host([]string{"fx"}, func(c *host.Config) { c.CallTimeout = 200 * time.Millisecond })
	r.load(h)

	_, err := run(t, h, "fx__hang", `{}`)
	if !errors.Is(err, host.ErrTimeout) {
		t.Fatalf("hang: %v, want ErrTimeout", err)
	}
	// The plugin was told to cancel (MCP notifications/cancelled)...
	eventually(t, "the cancellation to reach the plugin", func() bool {
		b, _ := os.ReadFile(log)
		return strings.Contains(string(b), "cancelled hang")
	})
	// ...and is still usable; a timeout is not a crash.
	if res, err := run(t, h, "fx__echo", `{"text":"ok"}`); err != nil || res.Text != "echo: ok" {
		t.Errorf("after a timeout: %+v, %v", res, err)
	}
	if st := h.Status()[0]; st.Crashes != 0 {
		t.Errorf("crashes = %d after a timeout", st.Crashes)
	}
}

func TestCallerCancellation(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := tool(t, h, "fx__sleep").Run(ctx, json.RawMessage(`{"ms":30000}`))
		done <- err
	}()
	// Cancel only once the call has reached the plugin: on a slow runner
	// starting the plugin can take longer than any fixed wait.
	eventually(t, "the call to reach the plugin", func() bool {
		b, _ := os.ReadFile(log)
		return strings.Contains(string(b), "sleeping")
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return after cancel")
	}
	// Fail with the plugin's log, so a miss shows what the plugin saw.
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		if strings.Contains(string(b), "cancelled sleep") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the cancellation to reach the plugin; plugin log:\n%s", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHandshakeFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		want  string
		edit  func(*host.Config)
	}{
		{"exits before the handshake", []string{"-crash-on-start"}, "closed", nil},
		{"never answers initialize", []string{"-init-delay", "10s"}, "no handshake after", func(c *host.Config) {
			c.StartTimeout, c.StopGrace = 200*time.Millisecond, 100*time.Millisecond
		}},
		{"unsupported protocol", []string{"-protocol", "1999-01-01"}, "does not", nil},
		{"tools/list fails", []string{"-no-tools"}, "tools/list", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.plugin("bad", tc.flags, "")
			r.plugin("good", nil, "")
			h := r.host([]string{"bad", "good"}, tc.edit)
			err := h.Load(context.Background())
			if err == nil || !strings.Contains(err.Error(), `plugin "bad"`) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want one about plugin bad mentioning %q", err, tc.want)
			}
			// The other plugin still loads.
			names := toolNames(h)
			if len(names) != len(testplugin.Tools) || !strings.HasPrefix(names[0], "good__") {
				t.Errorf("tools = %v, want only good's", names)
			}
			if running(h, "bad") {
				t.Error("a failed plugin is left running")
			}
		})
	}
}

func TestDevDirGating(t *testing.T) {
	r := newRig(t)
	r.plugin("a", nil, "")
	r.plugin("b", nil, "")
	if err := os.MkdirAll(filepath.Join(r.dev, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dev, "broken", "footman.toml"), []byte("nonsense = 1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Only the enabled plugin loads; the broken one is never read.
	h := r.host([]string{"a"}, nil)
	r.load(h)
	for _, n := range toolNames(h) {
		if !strings.HasPrefix(n, "a__") {
			t.Errorf("tool %s from a plugin that is not enabled", n)
		}
	}
	// Nothing enabled, or no folder: nothing loads and nothing starts.
	for _, edit := range []func(*host.Config){
		func(c *host.Config) { c.Enabled = nil },
		func(c *host.Config) { c.DevDir = "" },
	} {
		h := r.host([]string{"a"}, edit)
		r.load(h)
		if len(h.Tools()) != 0 {
			t.Errorf("tools loaded without being enabled: %v", toolNames(h))
		}
	}
}

func TestLoadRejections(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "")
	r.plugin("onlylinux", nil, "platforms = [\"linux\"]\n")
	mismatch := r.plugin("mismatch", nil, "")
	if err := os.WriteFile(filepath.Join(mismatch, "footman.toml"),
		[]byte(strings.Replace(mustRead(t, filepath.Join(mismatch, "footman.toml")), `id = "mismatch"`, `id = "other"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	ver := r.plugin("ver", nil, "")
	if err := os.WriteFile(filepath.Join(ver, "footman.toml"),
		[]byte(strings.Replace(mustRead(t, filepath.Join(ver, "footman.toml")), `version = "1.0.0"`, "version = \"1.0.0\"\nfootman = \">=2.0\"", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id, want string
		edit     func(*host.Config)
	}{
		{"missing", "manifest", nil},
		{"../etc", "not a valid plugin id", nil},
		{"mismatch", "id = \"other\"", nil},
		{"onlylinux", "does not support windows", func(c *host.Config) { c.GOOS = "windows" }},
		{"ver", "needs Footman >=2.0, this is 0.1.0", nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			h := r.host([]string{tc.id}, tc.edit)
			err := h.Load(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load = %v, want %q", err, tc.want)
			}
			if len(h.Tools()) != 0 {
				t.Error("a rejected plugin has tools")
			}
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConcurrentCalls(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "idle_timeout = \"50ms\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			// Spread the calls so some meet a stopped plugin and some a
			// running one.
			time.Sleep(time.Duration(i%6) * 40 * time.Millisecond)
			res, err := run(t, h, "fx__echo", fmt.Sprintf(`{"text":"%d"}`, i))
			if err != nil || res.Text != fmt.Sprintf("echo: %d", i) {
				t.Errorf("call %d = %+v, %v", i, res, err)
			}
		})
	}
	wg.Wait()
}

func TestCloseStopsPlugins(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if running(h, "fx") {
		t.Error("running after Close")
	}
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); !errors.Is(err, host.ErrClosed) {
		t.Errorf("call after Close: %v, want ErrClosed", err)
	}
}

func TestProgressNotifications(t *testing.T) {
	// The fixture sends no progress; check the hook is at least wired and
	// quiet. (Progress is covered end to end once a plugin reports it, P-03.)
	r := newRig(t)
	r.plugin("fx", nil, "")
	var n int
	var mu sync.Mutex
	h := r.host([]string{"fx"}, func(c *host.Config) {
		c.Progress = func(host.Progress) { mu.Lock(); n++; mu.Unlock() }
	})
	r.load(h)
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 0 {
		t.Errorf("progress calls = %d", n)
	}
}

// The tools go through the real permission gate: a plugin that declares a
// tool "read" still asks, a refusal stops the call, and "deny" denies.
func TestThroughThePermissionGate(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "[[tools]]\nname = \"echo\"\npermission = \"read\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	tl := tool(t, h, "fx__echo")

	cfg, err := config.Parse([]byte("version = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	conf := &answerer{allow: true}
	g := &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: conf}
	args := json.RawMessage(`{"text":"hello"}`)

	// permissions.act is "auto" by default, and still it asks.
	how, err := g.Decide(context.Background(), tl.Spec(), args, false)
	if err != nil || how != permissions.HowClick {
		t.Fatalf("Decide = %q, %v", how, err)
	}
	if len(conf.reqs) != 1 || conf.reqs[0].Level != plugins.Act || !strings.Contains(conf.reqs[0].Reason, "not been approved") {
		t.Fatalf("confirmation requests = %+v", conf.reqs)
	}
	res, err := tl.Run(context.Background(), args)
	if err != nil || res.Text != "echo: hello" {
		t.Errorf("Run = %+v, %v", res, err)
	}

	conf.allow = false
	if _, err := g.Decide(context.Background(), tl.Spec(), args, false); !errors.Is(err, permissions.ErrRefused) {
		t.Errorf("refused call: %v, want ErrRefused", err)
	}

	denied, err := config.Parse([]byte("version = 1\n[permissions]\nact = \"deny\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	g.Config = func() *config.Config { return denied }
	if _, err := g.Decide(context.Background(), tl.Spec(), args, false); !errors.Is(err, permissions.ErrDenied) {
		t.Errorf("deny policy: %v, want ErrDenied", err)
	}
}

type answerer struct {
	mu    sync.Mutex
	allow bool
	reqs  []permissions.Request
}

func (a *answerer) Confirm(_ context.Context, r permissions.Request) (permissions.Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, r)
	return permissions.Decision{Allowed: a.allow, How: permissions.HowClick}, nil
}

func TestListedToolsOnly(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "[permissions]\nlisted_tools_only = true\n[[tools]]\nname = \"echo\"\npermission = \"act\"\n[[tools]]\nname = \"crash\"\npermission = \"destructive\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	if names := toolNames(h); strings.Join(names, ",") != "fx__crash,fx__echo" {
		t.Errorf("tools = %v, want only the listed ones", names)
	}
	if !strings.Contains(r.journal(), `leaving out tool "sleep"`) {
		t.Errorf("the journal does not say what was left out:\n%s", r.journal())
	}
	// What the plugin listed is still there, with its annotations, for the
	// install flow.
	listed, ok := h.Listed("fx")
	if !ok || len(listed) != len(testplugin.Tools) {
		t.Fatalf("Listed = %d tools, %v", len(listed), ok)
	}
	for _, l := range listed {
		hints := l.Hints()
		switch l.Name {
		case "echo":
			if !hints.ReadOnly || hints.Destructive {
				t.Errorf("echo hints = %+v", hints)
			}
		case "crash":
			if !hints.Destructive {
				t.Errorf("crash hints = %+v", hints)
			}
		case "sleep":
			if hints != (host.Hints{}) {
				t.Errorf("sleep hints = %+v", hints)
			}
		}
	}
	if _, ok := h.Listed("nope"); ok {
		t.Error("Listed found a plugin that is not loaded")
	}
}
