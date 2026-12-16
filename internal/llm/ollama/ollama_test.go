package ollama_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/llmnet"
	"github.com/irobinson010/footman/internal/llm/ollama"
)

// reply is one scripted answer of the fake Ollama.
type reply struct {
	status int
	body   string
	// hold, if set, is waited on after the body is sent.
	hold chan struct{}
}

// fakeOllama plays back replies in order and records the requests.
type fakeOllama struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	paths   []string
	script  []reply
	aborted chan struct{}
}

func newServer(t *testing.T, script ...reply) *fakeOllama {
	t.Helper()
	f := &fakeOllama{script: script, aborted: make(chan struct{})}
	var once sync.Once
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		f.mu.Lock()
		f.bodies = append(f.bodies, m)
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		i := len(f.bodies) - 1
		f.mu.Unlock()
		if i >= len(f.script) {
			http.Error(w, `{"error":"unexpected request"}`, http.StatusTeapot)
			return
		}
		rp := f.script[i]
		if rp.status != 0 && rp.status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rp.status)
			_, _ = io.WriteString(w, rp.body)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, rp.body)
		if rp.hold != nil {
			w.(http.Flusher).Flush()
			select {
			case <-rp.hold:
			case <-r.Context().Done():
				once.Do(func() { close(f.aborted) })
			}
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOllama) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func (f *fakeOllama) request(i int) (string, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[i], f.bodies[i]
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ask(text string) llm.Request {
	return llm.Request{System: "You are Footman.", Messages: []llm.Message{{Role: llm.User, Text: text}}}
}

func collect(t *testing.T, p llm.Provider, req llm.Request) llm.Reply {
	t.Helper()
	s, err := p.Chat(context.Background(), req)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	r, err := llm.Collect(s)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return r
}

func TestStreamsTextAndUsage(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "text.ndjson")})
	// A pasted /v1 address works too.
	p := ollama.New(ollama.Options{URL: f.URL + "/v1/"})
	s, err := p.Chat(context.Background(), ask("Hello"))
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	var done llm.Event
	for {
		e, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch e.Kind {
		case llm.TextDelta:
			deltas = append(deltas, e.Text)
		case llm.Done:
			done = e
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(deltas, "|"); got != "Very| good,| Noah." {
		t.Errorf("deltas = %q", got)
	}
	if done.Stop != llm.StopEnd || done.Usage != (llm.Usage{InputTokens: 1412, OutputTokens: 6}) {
		t.Errorf("done = %+v", done)
	}
	path, b := f.request(0)
	if path != "POST /api/chat" || b["model"] != ollama.DefaultModel || b["stream"] != true {
		t.Errorf("request %s %v", path, b)
	}
	opts, _ := b["options"].(map[string]any)
	if opts["num_ctx"] != float64(8192) || opts["num_predict"] != float64(1024) {
		t.Errorf("options = %v", opts)
	}
	msgs, _ := b["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" {
		t.Errorf("messages = %v", msgs)
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "tools.ndjson")}, reply{body: fixture(t, "text.ndjson")})
	p := ollama.New(ollama.Options{URL: f.URL, Model: "qwen3:8b"})
	req := ask("Set a tea timer and note milk")
	req.Tools = []llm.ToolDef{
		{Name: "timer_set", Description: "Start a timer.", Schema: json.RawMessage(`{"type":"object","properties":{"minutes":{"type":"number"}}}`)},
		{Name: "note_add", Description: "Add a note."},
	}
	r := collect(t, p, req)
	calls := r.Message.ToolCalls
	if r.Stop != llm.StopToolUse || len(calls) != 2 {
		t.Fatalf("reply = %+v", r)
	}
	// The thinking is not part of the reply.
	if r.Message.Text != "" {
		t.Errorf("text = %q", r.Message.Text)
	}
	if calls[0].ID != "call_0" || calls[0].Name != "timer_set" || string(calls[0].Args) != `{"minutes":5,"label":"tea"}` {
		t.Errorf("first call = %+v", calls[0])
	}
	// Arguments sent as a string holding an object are unwrapped.
	if calls[1].ID != "call_7" || string(calls[1].Args) != `{"text":"buy milk"}` {
		t.Errorf("second call = %+v", calls[1])
	}
	_, b := f.request(0)
	tools, _ := b["tools"].([]any)
	if len(tools) != 2 || tools[1].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["type"] != "object" {
		t.Errorf("tools = %v", b["tools"])
	}

	req.Messages = append(req.Messages, r.Message,
		llm.Message{Role: llm.ToolResult, ToolCallID: "call_0", Text: "timer started"},
		llm.Message{Role: llm.ToolResult, ToolCallID: "call_7", Text: "notes are full", IsError: true})
	collect(t, p, req)
	_, b = f.request(1)
	msgs, _ := b["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("messages = %v", msgs)
	}
	asst := msgs[2].(map[string]any)
	args := asst["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if a, ok := args.(map[string]any); !ok || a["label"] != "tea" {
		t.Errorf("arguments go back as %v, want an object", args)
	}
	res := msgs[4].(map[string]any)
	if res["role"] != "tool" || res["tool_name"] != "note_add" || res["content"] != "Error: notes are full" {
		t.Errorf("tool result = %v", res)
	}
}

func TestStopReasons(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "length.ndjson")})
	if r := collect(t, ollama.New(ollama.Options{URL: f.URL}), ask("Story")); r.Stop != llm.StopMaxTokens || r.Message.Text != "Once upon" {
		t.Errorf("reply = %+v", r)
	}
}

func TestStreamErrors(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"midstream_error.ndjson", "error was encountered while running the model"},
		{"truncated.ndjson", "unexpected EOF"},
	} {
		t.Run(c.file, func(t *testing.T) {
			f := newServer(t, reply{body: fixture(t, c.file)})
			s, err := ollama.New(ollama.Options{URL: f.URL}).Chat(context.Background(), ask("Hi"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := llm.Collect(s); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want %q", err, c.want)
			}
		})
	}
}

func TestModelWithoutToolsIsAskedWithout(t *testing.T) {
	var logged []string
	f := newServer(t,
		reply{status: http.StatusBadRequest, body: `{"error":"registry.ollama.ai/library/gemma2:latest does not support tools"}`},
		reply{body: fixture(t, "text.ndjson")})
	p := ollama.New(ollama.Options{URL: f.URL, Model: "gemma2", Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
	req := ask("Hi")
	req.Tools = []llm.ToolDef{{Name: "open_url"}}
	if r := collect(t, p, req); r.Message.Text != "Very good, Noah." {
		t.Errorf("reply = %+v", r)
	}
	if _, b := f.request(1); b["tools"] != nil {
		t.Error("tools sent again")
	}
	if p.Capabilities().Tools || len(logged) != 1 || !strings.Contains(logged[0], "gemma2 cannot use tools") {
		t.Errorf("caps tools = %v, log = %q", p.Capabilities().Tools, logged)
	}
}

func TestMissingModelIsExplained(t *testing.T) {
	f := newServer(t, reply{status: http.StatusNotFound, body: `{"error":"model \"llama3.2\" not found, try pulling it first"}`})
	_, err := ollama.New(ollama.Options{URL: f.URL}).Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), "run: ollama pull llama3.2") || f.requests() != 1 {
		t.Errorf("error = %v", err)
	}
}

func TestKeyIsSentAndNeverShown(t *testing.T) {
	const key = "olm-secret-9876543210"
	var auth []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, `{"error":"bad token `+key+`"}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	p := ollama.New(ollama.Options{URL: srv.URL, APIKey: func(context.Context) (string, error) { return key, nil }})
	_, err := p.Chat(context.Background(), ask("Hi"))
	if err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auth) != 1 || auth[0] != "Bearer "+key {
		t.Errorf("Authorization = %q", auth)
	}
}

func TestCancelStopsTheReply(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	f := newServer(t, reply{body: `{"message":{"role":"assistant","content":"Thinking"},"done":false}` + "\n", hold: hold})
	ctx, cancel := context.WithCancel(context.Background())
	s, err := ollama.New(ollama.Options{URL: f.URL}).Chat(ctx, ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	if e, err := s.Recv(); err != nil || e.Text != "Thinking" {
		t.Fatalf("first event = %+v, %v", e, err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := s.Recv()
		errc <- err
	}()
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Recv after cancel = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Recv did not return after cancel")
	}
	select {
	case <-f.aborted:
	case <-time.After(5 * time.Second):
		t.Error("the server still holds the request")
	}
}

func TestTimeout(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	f := newServer(t, reply{hold: hold})
	s, err := ollama.New(ollama.Options{URL: f.URL, Timeout: 100 * time.Millisecond}).Chat(context.Background(), ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := llm.Collect(s); err == nil || !strings.Contains(err.Error(), "no reply within 100ms") {
		t.Errorf("error = %v", err)
	}
}

func TestLocalOnlyModes(t *testing.T) {
	for _, mode := range []string{llmnet.ModeOffline, llmnet.ModeLocalFirst} {
		t.Run(mode, func(t *testing.T) {
			// An Ollama elsewhere on the internet is refused before
			// connecting (192.0.2.1 is a documentation address).
			p := ollama.New(ollama.Options{URL: "http://192.0.2.1:11434", Mode: func() string { return mode }})
			_, err := p.Chat(context.Background(), ask("Hi"))
			var nl *llmnet.NotLocalError
			if !errors.As(err, &nl) || nl.Mode != mode {
				t.Errorf("error = %v", err)
			}
			// One on this computer is fine.
			f := newServer(t, reply{body: fixture(t, "text.ndjson")})
			collect(t, ollama.New(ollama.Options{URL: f.URL, Mode: func() string { return mode }}), ask("Hi"))
		})
	}
}

func TestWarmLoadsTheModelOnce(t *testing.T) {
	f := newServer(t, reply{body: `{"model":"llama3.2","created_at":"2026-12-13T10:00:00Z","message":{"role":"assistant","content":""},"done_reason":"load","done":true}`})
	p := ollama.New(ollama.Options{URL: f.URL})
	p.Warm(context.Background())
	p.Warm(context.Background())
	if f.requests() != 1 {
		t.Fatalf("%d warm-ups", f.requests())
	}
	path, b := f.request(0)
	msgs, ok := b["messages"].([]any)
	if path != "POST /api/chat" || !ok || len(msgs) != 0 || b["stream"] != false || b["model"] != ollama.DefaultModel {
		t.Errorf("warm-up %s %v", path, b)
	}
	// The same context window as a chat, or Ollama loads the model again.
	if opts, _ := b["options"].(map[string]any); opts["num_ctx"] != float64(8192) {
		t.Errorf("warm-up options = %v", b["options"])
	}
}

// Reasoning written inline in <think> tags is never spoken.
func TestThinkingIsNotSpoken(t *testing.T) {
	f := newServer(t, reply{body: `{"message":{"role":"assistant","content":"<thi"}}
{"message":{"role":"assistant","content":"nk>The user greets"}}
{"message":{"role":"assistant","content":" me.</th"}}
{"message":{"role":"assistant","content":"ink>\n\nHello"}}
{"message":{"role":"assistant","content":"!"},"done":true,"done_reason":"stop"}
`})
	r := collect(t, ollama.New(ollama.Options{URL: f.URL}), ask("Hi"))
	if r.Message.Text != "Hello!" {
		t.Errorf("text = %q", r.Message.Text)
	}
}

// With reasoning = strip, a reply whose opening <think> came from the chat
// template is not spoken up to its </think>.
func TestTemplateOpenedThinkingIsNotSpoken(t *testing.T) {
	f := newServer(t, reply{body: `{"message":{"role":"assistant","content":"The user greets me.</th"}}
{"message":{"role":"assistant","content":"ink>\n\nHello!"},"done":true,"done_reason":"stop"}
`})
	r := collect(t, ollama.New(ollama.Options{URL: f.URL, Reasoning: llmnet.ReasoningStrip}), ask("Hi"))
	if r.Message.Text != "Hello!" {
		t.Errorf("text = %q", r.Message.Text)
	}
}

// A failed stream stays failed.
func TestStreamErrorIsSticky(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "midstream_error.ndjson")})
	s, err := ollama.New(ollama.Options{URL: f.URL}).Chat(context.Background(), ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var first error
	for range 10 {
		if _, err := s.Recv(); err != nil {
			first = err
			break
		}
	}
	if first == nil || errors.Is(first, io.EOF) {
		t.Fatalf("first error = %v", first)
	}
	if _, err := s.Recv(); err == nil || err.Error() != first.Error() {
		t.Errorf("after an error, Recv = %v", err)
	}
}

func TestCapabilities(t *testing.T) {
	c := ollama.New(ollama.Options{}).Capabilities()
	if !c.Tools || !c.Local || c.WebSearch || c.ContextTokens != 8192 {
		t.Errorf("caps = %+v", c)
	}
	if ollama.New(ollama.Options{URL: "http://gpu-box.example:11434"}).Capabilities().Local {
		t.Error("an Ollama found by name counts as local in cloud mode")
	}
}
