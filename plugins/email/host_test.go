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

// childArg makes the test binary act as the plugin, so the plugin host can
// start it like the real thing.
const childArg = "--email-plugin-child"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString("email plugin: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// hostRig loads the real footman.toml through the plugin host. The test
// binary stands in for the plugin, and the owner's settings arrive the way
// the install flow passes them: as FOOTMAN_CONFIG_* variables. The mail
// servers are the in-process fakes.
func hostRig(t *testing.T, r *rig) *host.Host {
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
	for _, c := range []string{exe, childArg} {
		cmd = append(cmd, strconv.Quote(c))
	}
	text := strings.Replace(string(real), `command = ["./bin/email-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "email"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "email", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(host.Config{
		DevDir: dev, Enabled: []string{"email"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv: []string{
			"FOOTMAN_CONFIG_ADDRESS=" + testUser,
			"FOOTMAN_CONFIG_PASSWORD=" + testPass,
			"FOOTMAN_CONFIG_DISPLAY_NAME=Sam Lee",
			"FOOTMAN_CONFIG_IMAP_HOST=" + r.imap.Host,
			"FOOTMAN_CONFIG_IMAP_PORT=" + strconv.Itoa(r.imap.Port),
			"FOOTMAN_CONFIG_SMTP_HOST=" + r.smtp.Host,
			"FOOTMAN_CONFIG_SMTP_PORT=" + strconv.Itoa(r.smtp.Port),
			"FOOTMAN_EMAIL_INSECURE_LOOPBACK=1",
			"GORACE=atexit_sleep_ms=0",
		},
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
	return h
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
	r := newRig(t)
	h := hostRig(t, r)
	// What the manifest declares, and what the host makes of it: until
	// install approval exists the host never goes below Act, so the reads
	// are Act here, and the sends keep Outward.
	want := map[string]struct{ declared, effective plugins.Permission }{
		"check_mail":    {plugins.Read, plugins.Act},
		"list_messages": {plugins.Read, plugins.Act},
		"read_message":  {plugins.Read, plugins.Act},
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
		spec := hostTool(t, h, "email__"+name).Spec()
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
	// The manifest's config keys are the ones the plugin reads.
	for _, k := range []string{"address", "password", "display_name", "username", "imap_host", "imap_port", "smtp_host", "smtp_port"} {
		if _, ok := man.Config[k]; !ok {
			t.Errorf("footman.toml has no [config.%s]", k)
		}
	}
	if k := man.Config["password"]; k.Type != "secret" || !k.Required {
		t.Errorf("password = %+v", k)
	}
	if k := man.Config["address"]; !k.Required {
		t.Errorf("address = %+v", k)
	}
	if st := h.Status(); len(st) != 1 || st[0].Footman != 1 {
		t.Errorf("status = %+v, want one Footman plugin (extension version 1)", st)
	}
}

func TestCallsThroughThePluginHost(t *testing.T) {
	r := newRig(t)
	seed(t, r)
	h := hostRig(t, r)
	ctx := context.Background()

	res, err := hostTool(t, h, "email__check_mail").Run(ctx, json.RawMessage(`{}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "3 unread emails") || !res.Untrusted {
		t.Fatalf("check_mail = %+v, %v", res, err)
	}
	res, err = hostTool(t, h, "email__read_message").Run(ctx, json.RawMessage(`{"id":"latest from Kate Park"}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "Are we still on for Friday") || !res.Untrusted {
		t.Fatalf("read_message = %+v, %v", res, err)
	}
	res, err = hostTool(t, h, "email__reply").Run(ctx, json.RawMessage(`{"text":"I'll be there at 3.","contact":"Kate"}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "Replied to Kate Park") {
		t.Fatalf("reply = %+v, %v", res, err)
	}
	res, err = hostTool(t, h, "email__send_message").Run(ctx, json.RawMessage(`{"contact":"Noah","subject":"Report","text":"The report is done."}`))
	if err != nil || res.IsError || !strings.Contains(res.Text, "Sent to Noah Smith") {
		t.Fatalf("send_message = %+v, %v", res, err)
	}
	// A name that fits nobody comes back as an error the AI can ask about.
	res, err = hostTool(t, h, "email__send_message").Run(ctx, json.RawMessage(`{"contact":"Zed","text":"hi"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "Nothing was sent") {
		t.Fatalf("unknown name = %+v, %v", res, err)
	}
	if n := len(r.smtp.sent()); n != 2 {
		t.Errorf("the SMTP server got %d messages, want 2", n)
	}
}

// A plugin that has not been given its settings still starts and lists its
// tools (the host starts it once to learn them), and tells the AI what is
// wrong when asked to do something.
func TestUnconfiguredPluginStartsAndExplains(t *testing.T) {
	var out syncBuf
	pr, pw := io.Pipe()
	t.Setenv("FOOTMAN_CONFIG_ADDRESS", "")
	t.Setenv("FOOTMAN_CONFIG_PASSWORD", "")
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), nil, pr, &out, &syncBuf{}) }()
	_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"))
	_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"check_mail","arguments":{}}}` + "\n"))
	waitFor(t, func() bool { return strings.Contains(out.String(), "not set up") })
	if !strings.Contains(out.String(), `"check_mail"`) {
		t.Errorf("tools were not listed:\n%s", out.String())
	}
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Errorf("run = %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting")
}

// A send goes through the real gate: it is an Outward action, the question
// read back names the recipient and the text, and even a policy of "auto"
// asks.
func TestSendAsksThroughTheGate(t *testing.T) {
	r := newRig(t)
	seed(t, r)
	h := hostRig(t, r)
	tl := hostTool(t, h, "email__send_message")
	args := json.RawMessage(`{"contact":"Noah","subject":"Report","text":"The report is done."}`)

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
	q := conf.reqs[0]
	if q.Level != plugins.Outward || q.ClickOnly || q.Question != "Send to Noah: The report is done.?" {
		t.Errorf("request = %+v", q)
	}

	// Refused: the gate says so and the caller never runs the tool.
	conf.allow = false
	if _, err := g.Decide(context.Background(), tl.Spec(), args, false); !errors.Is(err, permissions.ErrRefused) {
		t.Errorf("refused call: %v", err)
	}
	if n := len(r.smtp.sent()); n != 0 {
		t.Errorf("%d messages sent although nothing ran", n)
	}

	// A reply reads back the sender's name when the AI passes it, and the
	// text alone when it does not.
	conf.allow = true
	rt := hostTool(t, h, "email__reply")
	if _, err := g.Decide(context.Background(), rt.Spec(), json.RawMessage(`{"text":"ok, 3pm","contact":"Kate"}`), true); err != nil {
		t.Fatal(err)
	}
	if q := conf.reqs[len(conf.reqs)-1].Question; q != "Send to Kate: ok, 3pm?" {
		t.Errorf("reply question = %q", q)
	}
	if _, err := g.Decide(context.Background(), rt.Spec(), json.RawMessage(`{"text":"ok, 3pm"}`), true); err != nil {
		t.Fatal(err)
	}
	if q := conf.reqs[len(conf.reqs)-1].Question; q != "Send this reply: ok, 3pm?" {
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

// The MCP side on its own: handshake, listing, errors, and a clean stop when
// stdin closes.
func TestMCPProtocol(t *testing.T) {
	r := newRig(t)
	seed(t, r)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := &server{out: outW, app: r.app}
	done := make(chan error, 1)
	go func() { done <- srv.serve(context.Background(), inR) }()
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

	init := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	res := init["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" || res["serverInfo"].(map[string]any)["name"] != "email" {
		t.Errorf("initialize = %v", res)
	}
	fm := res["capabilities"].(map[string]any)["experimental"].(map[string]any)["footman"].(map[string]any)
	if fm["version"] != float64(1) {
		t.Errorf("footman capability = %v", fm)
	}
	if _, err := inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	list := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("tools = %d", len(tools))
	}
	for _, x := range tools {
		tl := x.(map[string]any)
		ann := tl["annotations"].(map[string]any)
		sends := tl["name"] == "send_message" || tl["name"] == "reply"
		if sends == (ann["readOnlyHint"] == true) {
			t.Errorf("%v: readOnlyHint = %v", tl["name"], ann["readOnlyHint"])
		}
		if tl["description"] == "" {
			t.Errorf("%v has no description", tl["name"])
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
	m = call(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"check_mail","arguments":{}}}`)
	result := m["result"].(map[string]any)
	if result["isError"] != false || !strings.Contains(result["content"].([]any)[0].(map[string]any)["text"].(string), "unread") {
		t.Errorf("check_mail: %v", m)
	}
	m = call(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"send_message","arguments":{"contact":"Zed","text":"x"}}}`)
	if m["result"].(map[string]any)["isError"] != true {
		t.Errorf("a failed send is not marked as an error: %v", m)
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

func TestRunRejectsBadFlags(t *testing.T) {
	if err := run(context.Background(), []string{"--nope"}, strings.NewReader(""), &syncBuf{}, &syncBuf{}); err == nil {
		t.Error("an unknown flag was accepted")
	}
	if err := run(context.Background(), []string{"--imap-port", "99999"}, strings.NewReader(""), &syncBuf{}, &syncBuf{}); err == nil || !strings.Contains(err.Error(), "port") {
		t.Errorf("a bad port gave %v", err)
	}
}

func TestSetupSubcommandRuns(t *testing.T) {
	r := newRig(t)
	seed(t, r)
	var out syncBuf
	err := run(context.Background(), []string{
		"setup", "--address", testUser, "--password", testPass,
		"--imap-host", r.imap.Host, "--imap-port", strconv.Itoa(r.imap.Port),
		"--smtp-host", r.smtp.Host, "--smtp-port", strconv.Itoa(r.smtp.Port), "--insecure-loopback",
	}, strings.NewReader(""), &out, &syncBuf{})
	if err != nil || !strings.Contains(out.String(), "All set") {
		t.Errorf("%v\n%s", err, out.String())
	}
}
