package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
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
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// hostRig loads the real footman.toml through the plugin host, with the test
// binary standing in for both the plugin and signal-cli.
func hostRig(t *testing.T, sc scenario) (*host.Host, string) {
	t.Helper()
	exe := mustExe(t)
	tmp := t.TempDir()
	sc.Log = filepath.Join(tmp, "log")
	spath := writeScenario(t, tmp, sc)

	real, err := os.ReadFile("footman.toml")
	if err != nil {
		t.Fatal(err)
	}
	var cmd []string
	for _, c := range []string{exe, childArg, "--signal-cli", exe, "--data-dir", filepath.Join(tmp, "data"), "--settle", "0s"} {
		cmd = append(cmd, strconv.Quote(c))
	}
	text := strings.Replace(string(real), `command = ["./bin/signal-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "signal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "signal", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	h, err := host.New(host.Config{
		DevDir: dev, Enabled: []string{"signal"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv:     []string{fakeEnv + "=" + spath, "GORACE=atexit_sleep_ms=0"},
		Logf:         t.Logf,
		StartTimeout: 20 * time.Second, CallTimeout: 20 * time.Second, StopGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h, sc.Log
}

func hostTool(t *testing.T, h *host.Host, name string) plugins.Tool {
	t.Helper()
	for _, tl := range h.Tools() {
		if tl.Spec().Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %q; have %v", name, func() (names []string) {
		for _, tl := range h.Tools() {
			names = append(names, tl.Spec().Name)
		}
		return
	}())
	return nil
}

func TestToolsLoadThroughThePluginHost(t *testing.T) {
	h, _ := hostRig(t, scenario{Contacts: []map[string]any{sam, kate}})
	// What the manifest declares, and what the host makes of it: until
	// install approval exists the host never goes below Act, so the reads
	// are Act here, and the sends keep Outward.
	want := map[string]struct{ declared, effective plugins.Permission }{
		"list_contacts": {plugins.Read, plugins.Act},
		"read_messages": {plugins.Read, plugins.Act},
		"send_message":  {plugins.Outward, plugins.Outward},
		"reply":         {plugins.Outward, plugins.Outward},
	}
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Tools) != len(want) || len(h.Tools()) != len(want) {
		t.Fatalf("manifest has %d tools, host loaded %d, want %d", len(man.Tools), len(h.Tools()), len(want))
	}
	for name, w := range want {
		decl, ok := man.Tool(name)
		if !ok || decl.Permission != w.declared {
			t.Errorf("%s: footman.toml declares %v (found %v), want %v", name, decl.Permission, ok, w.declared)
		}
		spec := hostTool(t, h, "signal__"+name).Spec()
		if spec.Permission != w.effective {
			t.Errorf("%s: permission %v, want %v", name, spec.Permission, w.effective)
		}
		if !spec.AlwaysConfirm {
			t.Errorf("%s: not always-confirm", name)
		}
		if err := spec.Validate(); err != nil || len(spec.Schema) == 0 || spec.Description == "" {
			t.Errorf("%s: spec = %+v, %v", name, spec, err)
		}
	}
	// Every tool the plugin lists has a [[tools]] entry (no drift).
	for _, d := range toolDefs {
		if _, ok := want[d.Name]; !ok {
			t.Errorf("plugin tool %s is not in the test's table", d.Name)
		}
	}
	if st := h.Status(); len(st) != 1 || st[0].Footman != 1 {
		t.Errorf("status = %+v, want one Footman plugin (extension version 1)", st)
	}
}

func TestCallsThroughThePluginHost(t *testing.T) {
	h, log := hostRig(t, scenario{Contacts: []map[string]any{sam, kate, ellW}})
	ctx := context.Background()

	res, err := hostTool(t, h, "signal__list_contacts").Run(ctx, json.RawMessage(`{}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "Sam Lee") || !res.Untrusted {
		t.Fatalf("list_contacts = %+v, %v", res, err)
	}

	// A name that fits two people comes back as an error the AI can ask about.
	res, err = hostTool(t, h, "signal__send_message").Run(ctx, json.RawMessage(`{"contact":"Kate","text":"hi"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "More than one person") || !res.Untrusted {
		t.Fatalf("ambiguous send = %+v, %v", res, err)
	}

	res, err = hostTool(t, h, "signal__send_message").Run(ctx, json.RawMessage(`{"contact":"Sam","text":"on my way"}`))
	if err != nil || res.IsError || res.Text != "Sent to Sam Lee." || !res.Untrusted {
		t.Fatalf("send = %+v, %v", res, err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), `"method":"send"`); n != 1 {
		t.Errorf("signal-cli got %d sends, want 1:\n%s", n, data)
	}
}

// A send goes through the real gate: it is an Outward action, the question
// read back names the contact and the text, and even a policy of "auto" asks.
func TestSendAsksThroughTheGate(t *testing.T) {
	h, log := hostRig(t, scenario{Contacts: []map[string]any{sam}})
	tl := hostTool(t, h, "signal__send_message")
	args := json.RawMessage(`{"contact":"Sam","text":"on my way"}`)

	cfg, err := config.Parse([]byte("version = 1\n[permissions]\noutward = \"auto\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	conf := &answerer{allow: true}
	g := &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: conf}
	if _, err := g.Decide(context.Background(), tl.Spec(), args, false); err != nil {
		t.Fatal(err)
	}
	if len(conf.reqs) != 1 {
		t.Fatalf("confirmations = %d, want 1 even with outward = auto", len(conf.reqs))
	}
	r := conf.reqs[0]
	if r.Level != plugins.Outward || r.ClickOnly || r.Question != "Send to Sam: on my way?" {
		t.Errorf("request = %+v", r)
	}

	// Refused: the gate says so and the caller never runs the tool.
	conf.allow = false
	if _, err := g.Decide(context.Background(), tl.Spec(), args, false); !errors.Is(err, permissions.ErrRefused) {
		t.Errorf("refused call: %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("signal-cli was started although nothing ran")
	}

	// The reply tool reads back the text too.
	conf.allow = true
	rt := hostTool(t, h, "signal__reply")
	if _, err := g.Decide(context.Background(), rt.Spec(), json.RawMessage(`{"text":"ok"}`), true); err != nil {
		t.Fatal(err)
	}
	if q := conf.reqs[len(conf.reqs)-1].Question; q != "Send this reply: ok?" {
		t.Errorf("reply question = %q", q)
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
	return permissions.Decision{Allowed: a.allow, How: permissions.HowVoice}, nil
}

// The MCP side on its own: handshake, listing, errors, cancel, and a clean
// stop when stdin closes.
func TestMCPProtocol(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam}})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	r.srv.out = outW
	r.srv.app = r.app
	done := make(chan error, 1)
	go func() { done <- r.srv.serve(context.Background(), inR) }()
	out := bufio.NewScanner(outR)
	out.Buffer(make([]byte, 1<<20), 1<<20)
	call := func(line string) map[string]any {
		t.Helper()
		if _, err := inW.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		if !out.Scan() {
			t.Fatal("no answer")
		}
		var m map[string]any
		if err := json.Unmarshal(out.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	init := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{"experimental":{"footman":{"version":1,"extensions":["notify"]}}}}}`)
	res := init["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" {
		t.Errorf("protocol = %v", res["protocolVersion"])
	}
	fm := res["capabilities"].(map[string]any)["experimental"].(map[string]any)["footman"].(map[string]any)
	if fm["version"] != float64(1) {
		t.Errorf("footman capability = %v", fm)
	}
	if !r.srv.hasNotify {
		t.Error("the notify extension was not noticed")
	}
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	list := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("tools = %d", len(tools))
	}
	for _, x := range tools {
		tl := x.(map[string]any)
		ann := tl["annotations"].(map[string]any)
		if (tl["name"] == "send_message" || tl["name"] == "reply") == (ann["readOnlyHint"] == true) {
			t.Errorf("%v: readOnlyHint = %v", tl["name"], ann["readOnlyHint"])
		}
	}

	if m := call(`{"jsonrpc":"2.0","id":3,"method":"ping"}`); m["error"] != nil {
		t.Errorf("ping: %v", m)
	}
	m := call(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	if m["error"].(map[string]any)["code"] != float64(-32602) {
		t.Errorf("unknown tool: %v", m)
	}
	m = call(`{"jsonrpc":"2.0","id":5,"method":"footman/whatever"}`)
	if m["error"].(map[string]any)["code"] != float64(-32601) {
		t.Errorf("unknown method: %v", m)
	}
	m = call(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"send_message","arguments":{"contact":"Sam","text":"hi"}}}`)
	result := m["result"].(map[string]any)
	if result["isError"] != false || !strings.Contains(result["content"].([]any)[0].(map[string]any)["text"].(string), "Sent to Sam Lee") {
		t.Errorf("send: %v", m)
	}

	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop when stdin closed")
	}
}

func TestRunStopsSignalCLIOnExit(t *testing.T) {
	// run() as the host starts it, but in-process: stdin closes, signal-cli
	// is stopped and run returns.
	tmp := t.TempDir()
	sc := scenario{Contacts: []map[string]any{sam}, Log: filepath.Join(tmp, "log")}
	t.Setenv(fakeEnv, writeScenario(t, tmp, sc))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	pr, pw := io.Pipe()
	var out syncBuf
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), []string{"--signal-cli", mustExe(t), "--data-dir", tmp, "--settle", "0s"}, pr, &out, &syncBuf{})
	}()
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_contacts","arguments":{}}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return strings.Contains(out.String(), "Sam Lee") })
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return")
	}
}

func TestRunRejectsBadFlags(t *testing.T) {
	if err := run(context.Background(), []string{"--nope"}, strings.NewReader(""), &syncBuf{}, &syncBuf{}); err == nil {
		t.Error("an unknown flag was accepted")
	}
}
