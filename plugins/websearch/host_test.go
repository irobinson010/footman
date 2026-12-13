package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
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
const childArg = "--websearch-plugin-child"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString("websearch plugin: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// hostRig loads the real footman.toml through the plugin host. The test
// binary stands in for the plugin, and the owner's settings arrive the way
// the install flow passes them: as FOOTMAN_CONFIG_* variables.
func hostRig(t *testing.T, env ...string) *host.Host {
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
	text := strings.Replace(string(real), `command = ["./bin/websearch-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "websearch"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "websearch", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(host.Config{
		DevDir: dev, Enabled: []string{"websearch"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv:     append(env, "GORACE=atexit_sleep_ms=0"),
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
	f := newFakeSearch(t)
	h := hostRig(t, "FOOTMAN_CONFIG_BACKEND=searxng", "FOOTMAN_CONFIG_SEARXNG_URL="+f.searxURL())
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Tools) != 2 || len(h.Tools()) != 2 {
		t.Fatalf("manifest has %d tools, host loaded %d, want 2", len(man.Tools), len(h.Tools()))
	}
	for _, d := range []toolDef{searchTool, fetchTool} {
		decl, ok := man.Tool(d.Name)
		if !ok || decl.Permission != plugins.Read || !decl.WebSearch {
			t.Errorf("%s: footman.toml declares %+v (found %v), want read and web_search", d.Name, decl, ok)
		}
		spec := hostTool(t, h, "websearch__"+d.Name).Spec()
		// A development plugin is never below Act and always asks; once
		// installed it runs at Read (ADR-0058).
		if spec.Permission != plugins.Act || !spec.AlwaysConfirm || !spec.WebSearch {
			t.Errorf("%s: spec = %+v", d.Name, spec)
		}
		if err := spec.Validate(); err != nil || len(spec.Schema) == 0 || spec.Description == "" {
			t.Errorf("%s: spec = %+v, %v", d.Name, spec, err)
		}
	}
	// The manifest's config keys are the ones the plugin reads.
	for _, k := range []string{"backend", "searxng_url", "brave_api_key", "safe_search", "fetch_pages"} {
		if _, ok := man.Config[k]; !ok {
			t.Errorf("footman.toml has no [config.%s]", k)
		}
	}
	if k := man.Config["brave_api_key"]; k.Type != "secret" {
		t.Errorf("brave_api_key = %+v, want a secret", k)
	}
	if !strings.Contains(strings.Join(man.Permissions.Network, ","), "any") {
		t.Errorf("network = %v", man.Permissions.Network)
	}
}

func TestSearchThroughThePluginHost(t *testing.T) {
	f := newFakeSearch(t)
	h := hostRig(t, "FOOTMAN_CONFIG_BACKEND=brave", "FOOTMAN_CONFIG_BRAVE_API_KEY="+testKey, "FOOTMAN_WEBSEARCH_BRAVE_ENDPOINT="+f.braveURL())
	ctx := context.Background()
	res, err := hostTool(t, h, "websearch__web_search").Run(ctx, json.RawMessage(`{"query":"apple share price"}`))
	if err != nil || res.IsError || !res.Untrusted {
		t.Fatalf("%+v, %v", res, err)
	}
	if !strings.Contains(res.Text, "site: markets.example.com") || !strings.Contains(res.Text, "up 2%") {
		t.Errorf("text:\n%s", res.Text)
	}
	if !strings.Contains(string(res.Data), `"domain":"markets.example.com"`) {
		t.Errorf("data = %s", res.Data)
	}
	// fetch_page through the host keeps the guard: this computer is never read.
	res, err = hostTool(t, h, "websearch__fetch_page").Run(ctx, json.RawMessage(`{"url":"`+f.srv.URL+`"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "private network") || !res.Untrusted {
		t.Errorf("%+v, %v", res, err)
	}
}

func TestUnconfiguredPluginStartsAndExplains(t *testing.T) {
	h := hostRig(t)
	res, err := hostTool(t, h, "websearch__web_search").Run(context.Background(), json.RawMessage(`{"query":"q"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "not set up") {
		t.Errorf("%+v, %v", res, err)
	}
}

// The MCP side on its own: handshake, listing, errors, and a clean stop when
// stdin closes.
func TestMCPProtocol(t *testing.T) {
	f := newFakeSearch(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv := &server{out: outW, app: testApp(t, searxCfg(f))}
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
	if res["protocolVersion"] != "2025-03-26" || res["serverInfo"].(map[string]any)["name"] != "websearch" {
		t.Errorf("initialize = %v", res)
	}
	list := call(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %d", len(tools))
	}
	for _, x := range tools {
		tl := x.(map[string]any)
		if ann := tl["annotations"].(map[string]any); ann["readOnlyHint"] != true {
			t.Errorf("%v: annotations %v", tl["name"], ann)
		}
	}
	m := call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	if m["error"].(map[string]any)["code"] != float64(-32602) {
		t.Errorf("unknown tool: %v", m)
	}
	m = call(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"web_search","arguments":{"query":"weather"}}}`)
	result := m["result"].(map[string]any)
	if result["isError"] != false || result["structuredContent"] == nil || !strings.Contains(result["content"].([]any)[0].(map[string]any)["text"].(string), "weather.example") {
		t.Errorf("web_search: %v", m)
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

// syncBuf is a bytes buffer safe to write from two goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRunFlags(t *testing.T) {
	if err := run(context.Background(), []string{"--nope"}, strings.NewReader(""), &syncBuf{}, &syncBuf{}); err == nil {
		t.Error("an unknown flag was accepted")
	}
	if err := run(context.Background(), []string{"--fetch-pages", "maybe"}, strings.NewReader(""), &syncBuf{}, &syncBuf{}); err == nil || !strings.Contains(err.Error(), "fetch_pages") {
		t.Errorf("a bad fetch_pages gave %v", err)
	}
	f := newFakeSearch(t)
	var out syncBuf
	err := run(context.Background(), []string{"setup", "--backend", "searxng", "--searxng-url", f.searxURL()}, strings.NewReader(""), &out, &syncBuf{})
	if err != nil || !strings.Contains(out.String(), "All set") {
		t.Errorf("%v\n%s", err, out.String())
	}
}
