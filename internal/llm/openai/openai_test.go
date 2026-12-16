package openai_test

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/llmnet"
	"github.com/irobinson010/footman/internal/llm/openai"
)

// reply is one scripted answer of the fake server.
type reply struct {
	status int
	body   string
	// hold, if set, is waited on after the body is sent, before the reply
	// ends.
	hold chan struct{}
}

// fakeServer plays back replies in order and records the requests.
type fakeServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	auth    []string
	paths   []string
	script  []reply
	aborted chan struct{} // closed when a held request's client goes away
}

func newServer(t *testing.T, script ...reply) *fakeServer {
	t.Helper()
	f := &fakeServer{script: script, aborted: make(chan struct{})}
	var once sync.Once
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		f.mu.Lock()
		f.bodies = append(f.bodies, m)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		i := len(f.bodies) - 1
		f.mu.Unlock()
		if i >= len(f.script) {
			http.Error(w, `{"error":{"message":"unexpected request"}}`, http.StatusTeapot)
			return
		}
		rp := f.script[i]
		if rp.status != 0 && rp.status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rp.status)
			_, _ = io.WriteString(w, rp.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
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

func (f *fakeServer) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func (f *fakeServer) request(i int) (path, auth string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[i], f.auth[i]
}

func (f *fakeServer) body(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[i]
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func provider(f *fakeServer, o openai.Options) *openai.Provider {
	if o.Name == "" {
		o.Name = "lmstudio"
	}
	o.URL = f.URL + "/v1"
	if o.Model == "" {
		o.Model = "qwen3-8b"
	}
	return openai.New(o)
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

func ask(text string) llm.Request {
	return llm.Request{System: "You are Footman.", Messages: []llm.Message{{Role: llm.User, Text: text}}}
}

func TestStreamsTextAndUsage(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "text.sse")})
	p := provider(f, openai.Options{APIKey: func(context.Context) (string, error) { return "sk-test-123", nil }})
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
	if got := strings.Join(deltas, "|"); got != "Very| good,| Kate." {
		t.Errorf("deltas = %q", got)
	}
	want := llm.Usage{InputTokens: 240, CacheReadTokens: 1280, OutputTokens: 9}
	if done.Stop != llm.StopEnd || done.Usage != want {
		t.Errorf("done = %+v, want stop end and usage %+v", done, want)
	}
	b := f.body(0)
	if path, auth := f.request(0); path != "POST /v1/chat/completions" || auth != "Bearer sk-test-123" {
		t.Errorf("request %s with auth %q", path, auth)
	}
	if b["model"] != "qwen3-8b" || b["stream"] != true || b["max_tokens"] != float64(1024) {
		t.Errorf("body = %v", b)
	}
	if so, _ := b["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Errorf("stream_options = %v", b["stream_options"])
	}
	if _, ok := b["reasoning_effort"]; ok {
		t.Error("reasoning_effort sent to a server that did not ask for it")
	}
	msgs, _ := b["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["content"] != "Hello" {
		t.Errorf("messages = %v", msgs)
	}
}

func TestNoKeyNoAuthorization(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "text.sse")})
	collect(t, provider(f, openai.Options{}), ask("Hi"))
	if _, auth := f.request(0); auth != "" {
		t.Errorf("Authorization = %q without a key", auth)
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "tools.sse")}, reply{body: fixture(t, "text.sse")})
	p := provider(f, openai.Options{})
	req := ask("Open example.com and turn it down")
	req.Tools = []llm.ToolDef{
		{Name: "open_url", Description: "Open a page.", Schema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)},
		{Name: "set_volume", Description: "Set the volume."},
	}
	r := collect(t, p, req)
	if r.Stop != llm.StopToolUse || r.Message.Text != "One moment." {
		t.Fatalf("reply = %+v", r)
	}
	calls := r.Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_Ab12" || calls[0].Name != "open_url" || string(calls[0].Args) != `{"url": "https://example.com/"}` ||
		calls[1].Name != "set_volume" || string(calls[1].Args) != `{"level": 40}` {
		t.Fatalf("calls = %+v", calls)
	}
	if r.Usage.InputTokens != 2100 || r.Usage.OutputTokens != 41 {
		t.Errorf("usage = %+v", r.Usage)
	}
	tools, _ := f.body(0)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v", f.body(0)["tools"])
	}
	fn := tools[1].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "set_volume" || fn["parameters"].(map[string]any)["type"] != "object" {
		t.Errorf("tool without a schema sent as %v", fn)
	}

	req.Messages = append(req.Messages, r.Message,
		llm.Message{Role: llm.ToolResult, ToolCallID: "call_Ab12", Text: "opened"},
		llm.Message{Role: llm.ToolResult, ToolCallID: "call_Cd34", Text: "no audio device", IsError: true})
	collect(t, p, req)
	msgs, _ := f.body(1)["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("second request messages = %v", msgs)
	}
	asst := msgs[2].(map[string]any)
	tc := asst["tool_calls"].([]any)[0].(map[string]any)
	if asst["role"] != "assistant" || tc["id"] != "call_Ab12" || tc["type"] != "function" ||
		tc["function"].(map[string]any)["arguments"] != `{"url": "https://example.com/"}` {
		t.Errorf("assistant message = %v", asst)
	}
	res := msgs[4].(map[string]any)
	if res["role"] != "tool" || res["tool_call_id"] != "call_Cd34" || res["content"] != "Error: no audio device" {
		t.Errorf("tool result = %v", res)
	}
}

func TestToolCallsWithoutIndex(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "tools_noindex.sse")})
	r := collect(t, provider(f, openai.Options{}), ask("Set a timer"))
	calls := r.Message.ToolCalls
	if r.Stop != llm.StopToolUse || len(calls) != 2 {
		t.Fatalf("reply = %+v", r)
	}
	if calls[0].ID != "chatcmpl-tool-1" || string(calls[0].Args) != `{"minutes": 5}` {
		t.Errorf("first call = %+v", calls[0])
	}
	// Arguments that are not JSON become an empty object.
	if calls[1].Name != "note_add" || string(calls[1].Args) != "{}" {
		t.Errorf("second call = %+v", calls[1])
	}
}

func TestLlamaCppStream(t *testing.T) {
	f := newServer(t, reply{body: fixture(t, "llamacpp.sse")})
	r := collect(t, provider(f, openai.Options{Name: "llamacpp", Model: "default"}), ask("Time?"))
	if r.Message.Text != "It is ten past four." || r.Stop != llm.StopMaxTokens {
		t.Errorf("reply = %+v", r)
	}
	if r.Usage.InputTokens != 311 || r.Usage.OutputTokens != 7 {
		t.Errorf("usage = %+v", r.Usage)
	}
}

func TestStreamErrors(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"midstream_error.sse", "Provider returned error"},
		{"truncated.sse", "unexpected EOF"},
	} {
		t.Run(c.file, func(t *testing.T) {
			f := newServer(t, reply{body: fixture(t, c.file)})
			s, err := provider(f, openai.Options{}).Chat(context.Background(), ask("Hi"))
			if err != nil {
				t.Fatal(err)
			}
			r, err := llm.Collect(s)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want %q", err, c.want)
			}
			if !strings.HasPrefix(r.Message.Text, "Half a") && !strings.HasPrefix(r.Message.Text, "Let me") {
				t.Errorf("text before the error = %q", r.Message.Text)
			}
		})
	}
}

func TestModelWithoutToolsIsAskedWithout(t *testing.T) {
	var logged []string
	f := newServer(t,
		reply{status: http.StatusInternalServerError, body: `{"error":{"code":500,"message":"tools param requires --jinja flag","type":"server_error"}}`},
		reply{body: fixture(t, "text.sse")},
		reply{body: fixture(t, "text.sse")})
	p := provider(f, openai.Options{Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
	if !p.Capabilities().Tools {
		t.Fatal("tools off before any refusal")
	}
	req := ask("Hi")
	req.Tools = []llm.ToolDef{{Name: "open_url"}}
	req.Messages = append([]llm.Message{
		{Role: llm.User, Text: "earlier"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "open_url", Args: json.RawMessage(`{}`)}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Text: "ok"},
	}, req.Messages...)
	if r := collect(t, p, req); r.Message.Text != "Very good, Kate." {
		t.Errorf("reply = %+v", r)
	}
	if f.requests() != 2 {
		t.Fatalf("%d requests", f.requests())
	}
	b := f.body(1)
	if _, ok := b["tools"]; ok {
		t.Error("tools sent again")
	}
	if msgs := b["messages"].([]any); len(msgs) != 3 {
		t.Errorf("tool history not left out: %v", msgs)
	}
	if p.Capabilities().Tools || len(logged) != 1 || !strings.Contains(logged[0], "qwen3-8b cannot use tools") {
		t.Errorf("caps tools = %v, log = %q", p.Capabilities().Tools, logged)
	}
	// It is remembered: the next request goes without tools at once.
	collect(t, p, req)
	if f.requests() != 3 {
		t.Errorf("%d requests", f.requests())
	}
}

func TestOlderServerWithoutStreamOptions(t *testing.T) {
	f := newServer(t,
		reply{status: http.StatusBadRequest, body: `{"object":"error","message":"Unrecognized request argument supplied: stream_options"}`},
		reply{body: fixture(t, "text.sse")})
	collect(t, provider(f, openai.Options{}), ask("Hi"))
	if _, ok := f.body(1)["stream_options"]; ok || f.requests() != 2 {
		t.Errorf("stream_options sent again (%d requests)", f.requests())
	}
}

func TestErrorsNeverCarryTheKey(t *testing.T) {
	const key = "sk-secret-abcdef123456"
	f := newServer(t,
		reply{status: http.StatusUnauthorized, body: `{"error":{"message":"Incorrect API key provided: ` + key + `"}}`},
		reply{status: http.StatusBadRequest, body: `{"error":{"message":"bad request for ` + key + `"}}`})
	resolved := 0
	p := provider(f, openai.Options{Name: "openrouter", APIKey: func(context.Context) (string, error) { resolved++; return key, nil }})
	_, err := p.Chat(context.Background(), ask("Hi"))
	if err == nil || strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "refused the API key") {
		t.Errorf("401 error = %v", err)
	}
	_, err = p.Chat(context.Background(), ask("Hi"))
	if err == nil || strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "[key]") {
		t.Errorf("400 error = %v", err)
	}
	// A refused key is resolved again.
	if resolved != 2 {
		t.Errorf("key resolved %d times", resolved)
	}
}

func TestMissingKeyIsExplained(t *testing.T) {
	f := newServer(t, reply{status: http.StatusUnauthorized, body: `{"error":{"message":"You didn't provide an API key."}}`})
	_, err := provider(f, openai.Options{Name: "openrouter"}).Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), `ai.providers.openrouter.api_key = "keychain:openrouter"`) {
		t.Errorf("error = %v", err)
	}
}

func TestKeyErrorStopsTheRequest(t *testing.T) {
	f := newServer(t)
	_, err := provider(f, openai.Options{APIKey: func(context.Context) (string, error) { return "", errors.New("no such secret") }}).Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), "API key: no such secret") || f.requests() != 0 {
		t.Errorf("error = %v after %d requests", err, f.requests())
	}
}

func TestRetriesOnlyWhatTheServerDidNotTake(t *testing.T) {
	f := newServer(t,
		reply{status: http.StatusServiceUnavailable, body: `{"error":{"message":"loading model"}}`},
		reply{body: fixture(t, "text.sse")})
	collect(t, provider(f, openai.Options{}), ask("Hi"))
	if f.requests() != 2 {
		t.Errorf("%d requests after a 503", f.requests())
	}

	g := newServer(t, reply{status: http.StatusInternalServerError, body: `{"error":{"message":"out of memory"}}`})
	_, err := provider(g, openai.Options{}).Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), "HTTP 500: out of memory") || g.requests() != 1 {
		t.Errorf("error = %v after %d requests", err, g.requests())
	}
}

func TestCancelStopsTheReply(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	f := newServer(t, reply{body: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Thinking\"}}]}\n\n", hold: hold})
	ctx, cancel := context.WithCancel(context.Background())
	s, err := provider(f, openai.Options{}).Chat(ctx, ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	e, err := s.Recv()
	if err != nil || e.Text != "Thinking" {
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
	f := newServer(t, reply{body: ": waiting\n\n", hold: hold})
	s, err := provider(f, openai.Options{Timeout: 100 * time.Millisecond}).Chat(context.Background(), ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = llm.Collect(s)
	if err == nil || !strings.Contains(err.Error(), "no reply within 100ms") {
		t.Errorf("error = %v", err)
	}
}

func TestOfflineModeKeepsRequestsLocal(t *testing.T) {
	mode := llmnet.ModeOffline
	// 192.0.2.1 is a documentation address: the guard refuses it before
	// connecting, so nothing leaves this machine.
	p := openai.New(openai.Options{Name: "openai", URL: "http://192.0.2.1/v1", Model: "gpt-5-mini", Mode: func() string { return mode }})
	_, err := p.Chat(context.Background(), ask("Hi"))
	var nl *llmnet.NotLocalError
	if !errors.As(err, &nl) || !strings.Contains(err.Error(), "ai.mode is offline") {
		t.Fatalf("error = %v", err)
	}
	if !p.Capabilities().Local {
		t.Error("not local in offline mode")
	}
	// A server on this computer is fine in every mode.
	f := newServer(t, reply{body: fixture(t, "text.sse")}, reply{body: fixture(t, "text.sse")})
	local := provider(f, openai.Options{Mode: func() string { return mode }})
	collect(t, local, ask("Hi"))
	mode = llmnet.ModeLocalFirst
	collect(t, local, ask("Hi"))
	if !local.Capabilities().Local {
		t.Error("a loopback server is not local")
	}
}

func TestPresets(t *testing.T) {
	p := openai.New(openai.Options{Name: "lmstudio"})
	if !p.Capabilities().Local {
		t.Error("LM Studio's default address is not local")
	}
	if openai.New(openai.Options{}).Capabilities().Local {
		t.Error("OpenAI is local")
	}
	_, err := openai.New(openai.Options{Name: "vllm"}).Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), "set ai.providers.vllm.model") {
		t.Errorf("no model: %v", err)
	}
}

// Reasoning written inline in <think> tags is never spoken.
func TestThinkingIsNotSpoken(t *testing.T) {
	f := newServer(t, reply{body: "data: {\"choices\":[{\"delta\":{\"content\":\"<think>\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"Plan the answer.</think>\\n\\nIt is \"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"noon.\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"})
	r := collect(t, provider(f, openai.Options{}), ask("Time?"))
	if r.Message.Text != "It is noon." {
		t.Errorf("text = %q", r.Message.Text)
	}
}

// With reasoning = strip, a reply whose opening <think> came from the chat
// template is not spoken up to its </think>.
func TestTemplateOpenedThinkingIsNotSpoken(t *testing.T) {
	f := newServer(t, reply{body: "data: {\"choices\":[{\"delta\":{\"content\":\"Plan the answer.</think>\\n\\nIt is \"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"noon.\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"})
	r := collect(t, provider(f, openai.Options{Reasoning: llmnet.ReasoningStrip}), ask("Time?"))
	if r.Message.Text != "It is noon." {
		t.Errorf("text = %q", r.Message.Text)
	}
}

// A failed stream stays failed, and a server's error text never carries the
// key.
func TestStreamErrorIsStickyAndKeyless(t *testing.T) {
	const key = "sk-secret-123"
	f := newServer(t, reply{body: "data: {\"error\":{\"message\":\"bad key sk-secret-123\"}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"more\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"})
	p := provider(f, openai.Options{APIKey: func(context.Context) (string, error) { return key, nil }})
	s, err := p.Chat(context.Background(), ask("Hi"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_, first := s.Recv()
	if first == nil || strings.Contains(first.Error(), key) {
		t.Fatalf("first error = %v", first)
	}
	if _, err := s.Recv(); err == nil || err.Error() != first.Error() {
		t.Errorf("after an error, Recv = %v", err)
	}
}

// A redirect is not followed: the body and key stay with the configured
// server.
func TestRedirectIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer f.Close()
	p := openai.New(openai.Options{Name: "lmstudio", URL: f.URL + "/v1", Model: "m",
		APIKey: func(context.Context) (string, error) { return "sk-x", nil }})
	_, err := p.Chat(context.Background(), ask("Hi"))
	if err == nil || !strings.Contains(err.Error(), "redirect") || hits.Load() != 0 {
		t.Errorf("err = %v, hits = %d", err, hits.Load())
	}
}
