package gemini_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/gemini"
)

const testKey = "AIza-test-secret-key"

// fakeAPI replays canned SSE bodies, one per request, and records what it
// was sent.
type fakeAPI struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	urls    []string
	script  []reply
}

type reply struct {
	status int
	body   string
}

func newFakeAPI(t *testing.T, script ...reply) *fakeAPI {
	t.Helper()
	f := &fakeAPI{script: script}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		f.mu.Lock()
		f.bodies = append(f.bodies, m)
		f.headers = append(f.headers, r.Header.Clone())
		f.urls = append(f.urls, r.URL.String())
		i := len(f.bodies) - 1
		f.mu.Unlock()
		if i >= len(f.script) {
			http.Error(w, `{"error":{"message":"unexpected request"}}`, http.StatusBadRequest)
			return
		}
		rep := f.script[i]
		if rep.status == 0 {
			rep.status = http.StatusOK
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}))
	t.Cleanup(f.Close)
	return f
}

func ok(events ...string) reply {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "data: %s\r\n\r\n", e)
	}
	return reply{body: b.String()}
}

func newProvider(f *fakeAPI, model string) *gemini.Provider {
	return gemini.New(gemini.Options{
		APIKey:  func(context.Context) (string, error) { return testKey, nil },
		Model:   model,
		BaseURL: f.URL,
		Backoff: time.Millisecond,
	})
}

func chat(t *testing.T, p llm.Provider, req llm.Request) (llm.Reply, error) {
	t.Helper()
	s, err := p.Chat(context.Background(), req)
	if err != nil {
		return llm.Reply{}, err
	}
	return llm.Collect(s)
}

func user(text string) llm.Message { return llm.Message{Role: llm.User, Text: text} }

func TestStreamsTextAndUsage(t *testing.T) {
	f := newFakeAPI(t, ok(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Very good, "}]}}],"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":5,"candidatesTokenCount":1}}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"sir."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":5,"candidatesTokenCount":4,"thoughtsTokenCount":3}}`,
	))
	p := newProvider(f, "gemini-3-flash-preview")
	s, err := p.Chat(context.Background(), llm.Request{System: "Be brief.", Messages: []llm.Message{user("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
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
	if strings.Join(deltas, "|") != "Very good, |sir." {
		t.Errorf("deltas = %q", deltas)
	}
	if done.Stop != llm.StopEnd || done.Untrusted || done.Raw != nil {
		t.Errorf("done = %+v", done)
	}
	if want := (llm.Usage{InputTokens: 15, CacheReadTokens: 5, OutputTokens: 7}); done.Usage != want {
		t.Errorf("usage = %+v, want %+v", done.Usage, want)
	}
	// Usage reaches the budget tracker through llm.Metered.
	tr := llm.NewTracker(nil)
	f2 := newFakeAPI(t, f.script...)
	m := llm.Metered(newProvider(f2, ""), tr, "m")
	if _, err := chat(t, m, llm.Request{Messages: []llm.Message{user("hi")}}); err != nil {
		t.Fatal(err)
	}
	if got := tr.Total("m"); got.InputTokens != 15 || got.OutputTokens != 7 {
		t.Errorf("tracked = %+v", got)
	}
}

func TestRequestShapeAndKeyHeader(t *testing.T) {
	f := newFakeAPI(t, ok(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))
	p := newProvider(f, "gemini-3-flash-preview")
	schema := json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)
	_, err := chat(t, p, llm.Request{
		Model:     "gemini-3-pro-preview",
		System:    "Be brief.",
		MaxTokens: 50,
		Messages:  []llm.Message{user("hi")},
		Tools:     []llm.ToolDef{{Name: "weather", Description: "Weather.", Schema: schema}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.headers[0].Get("x-goog-api-key"); got != testKey {
		t.Errorf("key header = %q", got)
	}
	if strings.Contains(f.urls[0], testKey) || strings.Contains(f.urls[0], "key=") {
		t.Errorf("the key is in the URL: %s", f.urls[0])
	}
	if f.urls[0] != "/v1beta/models/gemini-3-pro-preview:streamGenerateContent?alt=sse" {
		t.Errorf("url = %s", f.urls[0])
	}
	b, _ := json.Marshal(f.bodies[0])
	for _, want := range []string{
		`"systemInstruction":{"parts":[{"text":"Be brief."}]}`,
		`"maxOutputTokens":50`,
		`"functionDeclarations":[{"description":"Weather.","name":"weather","parametersJsonSchema":{"properties":{"city":{"type":"string"}},"required":["city"],"type":"object"}}]`,
		`"contents":[{"parts":[{"text":"hi"}],"role":"user"}]`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("request lacks %s:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "googleSearch") {
		t.Errorf("search offered without being asked:\n%s", b)
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	f := newFakeAPI(t,
		ok(
			`{"candidates":[{"content":{"parts":[{"text":"Checking. "}]}}]}`,
			`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"weather","args":{"city":"Lyon"}},"thoughtSignature":"SIG1"},{"functionCall":{"name":"time","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6}}`,
		),
		ok(`{"candidates":[{"content":{"parts":[{"text":"Twelve degrees."}]},"finishReason":"STOP"}]}`),
	)
	p := newProvider(f, "gemini-3-flash-preview")
	req := llm.Request{Messages: []llm.Message{user("weather in Lyon?")}, Tools: []llm.ToolDef{{Name: "weather"}, {Name: "time"}}}
	r, err := chat(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	if r.Stop != llm.StopToolUse || r.Message.Text != "Checking. " || len(r.Message.ToolCalls) != 2 {
		t.Fatalf("reply = %+v", r)
	}
	c0, c1 := r.Message.ToolCalls[0], r.Message.ToolCalls[1]
	if c0.Name != "weather" || string(c0.Args) != `{"city":"Lyon"}` || c1.Name != "time" || string(c1.Args) != `{}` || c0.ID == c1.ID || c0.ID == "" {
		t.Errorf("calls = %+v", r.Message.ToolCalls)
	}
	if len(r.Message.Raw) == 0 {
		t.Fatal("a reply with a thought signature must keep Raw for replay")
	}
	req.Messages = append(req.Messages, r.Message,
		llm.Message{Role: llm.ToolResult, ToolCallID: c0.ID, Text: "12 C"},
		llm.Message{Role: llm.ToolResult, ToolCallID: c1.ID, Text: "no clock", IsError: true},
	)
	r2, err := chat(t, p, req)
	if err != nil || r2.Message.Text != "Twelve degrees." || r2.Stop != llm.StopEnd {
		t.Fatalf("second reply = %+v, %v", r2, err)
	}
	b, _ := json.Marshal(f.bodies[1]["contents"])
	for _, want := range []string{
		`"thoughtSignature":"SIG1"`, // replayed unchanged
		`"role":"model"`,
		`"functionResponse":{"id":"` + c0.ID + `","name":"weather","response":{"output":"12 C"}}`,
		`"functionResponse":{"id":"` + c1.ID + `","name":"time","response":{"error":"no clock"}}`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("second request lacks %s:\n%s", want, b)
		}
	}
	// Both results go in one user turn.
	if n := strings.Count(string(b), `"role":"user"`); n != 2 {
		t.Errorf("want 2 user turns (question, results), got %d:\n%s", n, b)
	}
}

func TestToolCallsWithoutRaw(t *testing.T) {
	// A message rebuilt by the core (no Raw) is sent as text and calls.
	f := newFakeAPI(t, ok(`{"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}]}`))
	p := newProvider(f, "")
	_, err := chat(t, p, llm.Request{Messages: []llm.Message{
		user("open it"),
		{Role: llm.Assistant, Text: "On it.", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "open", Args: json.RawMessage(`{"a":1}`)}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Text: "opened"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(f.bodies[0]["contents"])
	for _, want := range []string{`{"text":"On it."}`, `"functionCall":{"args":{"a":1},"id":"c1","name":"open"}`, `"functionResponse":{"id":"c1","name":"open","response":{"output":"opened"}}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("request lacks %s:\n%s", want, b)
		}
	}
}

func TestToolResultWithoutCallIsAnError(t *testing.T) {
	f := newFakeAPI(t)
	p := newProvider(f, "")
	_, err := p.Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x"), {Role: llm.ToolResult, ToolCallID: "nope", Text: "r"}}})
	if err == nil || !strings.Contains(err.Error(), "no matching call") {
		t.Fatalf("err = %v", err)
	}
}

const groundedStream = `{"candidates":[{"content":{"parts":[{"text":"It is 12 degrees "}]},"groundingMetadata":{"webSearchQueries":["weather lyon"],"groundingChunks":[{"web":{"uri":"https://weather.example/lyon","title":"Lyon weather"}},{"web":{"uri":"javascript:alert(1)","title":"bad"}}]}}]}`

func TestGroundingIsWebSearch(t *testing.T) {
	f := newFakeAPI(t, ok(
		groundedStream,
		`{"candidates":[{"content":{"parts":[{"text":"and sunny."}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["weather lyon","lyon forecast"],"groundingChunks":[{"web":{"uri":"https://weather.example/lyon","title":"Lyon weather"}},{"web":{"uri":"https://news.example/a","title":" News "}}]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":5}}`,
	))
	p := newProvider(f, "gemini-3-flash-preview")
	if !p.Capabilities().WebSearch {
		t.Fatal("a Gemini 3 model should report web search")
	}
	r, err := chat(t, p, llm.Request{WebSearch: true, Messages: []llm.Message{user("weather?")}, Tools: []llm.ToolDef{{Name: "weather"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Message.Text != "It is 12 degrees and sunny." {
		t.Errorf("text = %q", r.Message.Text)
	}
	if !r.Untrusted {
		t.Error("a grounded reply must be marked untrusted")
	}
	if r.Usage.WebSearches != 2 {
		t.Errorf("web searches = %d, want 2", r.Usage.WebSearches)
	}
	want := []llm.Source{{Title: "Lyon weather", URL: "https://weather.example/lyon"}, {Title: "News", URL: "https://news.example/a"}}
	if len(r.Message.Sources) != 2 || r.Message.Sources[0] != want[0] || r.Message.Sources[1] != want[1] {
		t.Errorf("sources = %+v", r.Message.Sources)
	}
	b, _ := json.Marshal(f.bodies[0]["tools"])
	if !strings.Contains(string(b), `{"googleSearch":{}}`) || !strings.Contains(string(b), "functionDeclarations") {
		t.Errorf("tools = %s", b)
	}
}

func TestGroundingOnOlderModels(t *testing.T) {
	f := newFakeAPI(t,
		ok(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}]}`),
		ok(`{"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":"STOP"}]}`),
	)
	p := newProvider(f, "gemini-2.5-flash")
	if p.Capabilities().WebSearch {
		t.Error("a model that cannot mix search and functions must not report web search")
	}
	// With no tools, search is still offered.
	if _, err := chat(t, p, llm.Request{WebSearch: true, Messages: []llm.Message{user("x")}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(f.bodies[0]["tools"]); !strings.Contains(string(b), "googleSearch") {
		t.Errorf("tools = %s", b)
	}
	// With tools, the API would refuse the pair, so search is left out.
	if _, err := chat(t, p, llm.Request{WebSearch: true, Messages: []llm.Message{user("x")}, Tools: []llm.ToolDef{{Name: "t"}}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(f.bodies[1]["tools"]); strings.Contains(string(b), "googleSearch") {
		t.Errorf("tools = %s", b)
	}
}

func TestErrorsNeverHoldTheKey(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"bad key", 400, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","details":[{"reason":"API_KEY_INVALID"}]}}`, "API key not valid"},
		{"forbidden", 403, `{"error":{"message":"permission denied"}}`, "403 Forbidden: permission denied"},
		{"not json", 502, "<html>bad gateway</html>", "502 Bad Gateway"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var script []reply
			for range 3 {
				script = append(script, reply{status: c.status, body: c.body})
			}
			f := newFakeAPI(t, script...)
			p := newProvider(f, "")
			_, err := p.Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x")}})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("error holds the key: %v", err)
			}
		})
	}
}

func TestRetriesRateLimit(t *testing.T) {
	f := newFakeAPI(t,
		reply{status: 429, body: `{"error":{"message":"slow down"}}`},
		ok(`{"candidates":[{"content":{"parts":[{"text":"fine"}]},"finishReason":"STOP"}]}`),
	)
	r, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
	if err != nil || r.Message.Text != "fine" {
		t.Fatalf("reply = %+v, %v", r, err)
	}
	if len(f.bodies) != 2 {
		t.Errorf("requests = %d", len(f.bodies))
	}
}

func TestKeyIsRefetchedAfterRefusal(t *testing.T) {
	f := newFakeAPI(t,
		reply{status: 401, body: `{"error":{"message":"nope"}}`},
		ok(`{"candidates":[{"content":{"parts":[{"text":"fine"}]},"finishReason":"STOP"}]}`),
	)
	n := 0
	p := gemini.New(gemini.Options{
		APIKey:  func(context.Context) (string, error) { n++; return testKey, nil },
		BaseURL: f.URL,
	})
	req := llm.Request{Messages: []llm.Message{user("x")}}
	if _, err := chat(t, p, req); err == nil {
		t.Fatal("want the 401")
	}
	if _, err := chat(t, p, req); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("key resolved %d times, want 2 (the refused key is dropped)", n)
	}
}

func TestKeyProblems(t *testing.T) {
	p := gemini.New(gemini.Options{})
	if _, err := p.Chat(context.Background(), llm.Request{}); err == nil || !strings.Contains(err.Error(), "keychain:gemini") {
		t.Errorf("no resolver: %v", err)
	}
	p = gemini.New(gemini.Options{APIKey: func(context.Context) (string, error) { return "", errors.New("not stored") }})
	if _, err := p.Chat(context.Background(), llm.Request{}); err == nil || !strings.Contains(err.Error(), "not stored") {
		t.Errorf("failing resolver: %v", err)
	}
	p = gemini.New(gemini.Options{APIKey: func(context.Context) (string, error) { return " \n", nil }})
	if _, err := p.Chat(context.Background(), llm.Request{}); err == nil {
		t.Error("blank key accepted")
	}
}

func TestMidStreamProblems(t *testing.T) {
	t.Run("safety stop", func(t *testing.T) {
		f := newFakeAPI(t, ok(`{"candidates":[{"content":{"parts":[{"text":"I"}]},"finishReason":"SAFETY"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":1}}`))
		_, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
		if err == nil || !strings.Contains(err.Error(), "SAFETY") {
			t.Errorf("err = %v", err)
		}
		// The tokens were spent, so the error carries them for the cost caps.
		if u, ok := llm.ErrorUsage(err); !ok || u.InputTokens != 20 || u.OutputTokens != 1 {
			t.Errorf("usage = %+v, %v", u, ok)
		}
	})
	t.Run("blocked prompt", func(t *testing.T) {
		f := newFakeAPI(t, ok(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`))
		_, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
		if err == nil || !strings.Contains(err.Error(), "PROHIBITED_CONTENT") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("error event", func(t *testing.T) {
		f := newFakeAPI(t, ok(`{"error":{"message":"overloaded"}}`))
		_, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
		if err == nil || !strings.Contains(err.Error(), "overloaded") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("cut off", func(t *testing.T) {
		f := newFakeAPI(t, ok(`{"candidates":[{"content":{"parts":[{"text":"half"}]}}]}`))
		_, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("max tokens", func(t *testing.T) {
		f := newFakeAPI(t, ok(`{"candidates":[{"content":{"parts":[{"text":"long"}]},"finishReason":"MAX_TOKENS"}]}`))
		r, err := chat(t, newProvider(f, ""), llm.Request{Messages: []llm.Message{user("x")}})
		if err != nil || r.Stop != llm.StopMaxTokens {
			t.Errorf("reply = %+v, %v", r, err)
		}
	})
}

func TestCancellation(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Well\"}]}}]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	p := gemini.New(gemini.Options{APIKey: func(context.Context) (string, error) { return testKey, nil }, BaseURL: srv.URL})
	ctx, cancel := context.WithCancel(context.Background())
	s, err := p.Chat(ctx, llm.Request{Messages: []llm.Message{user("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if e, err := s.Recv(); err != nil || e.Text != "Well" {
		t.Fatalf("first event = %+v, %v", e, err)
	}
	<-started
	errc := make(chan error, 1)
	go func() { _, err := s.Recv(); errc <- err }()
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Recv did not return after cancel")
	}
	if err := s.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestCancelWhileWaitingForReply(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(block) })
	p := gemini.New(gemini.Options{APIKey: func(context.Context) (string, error) { return testKey, nil }, BaseURL: srv.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := p.Chat(ctx, llm.Request{Messages: []llm.Message{user("x")}})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("err = %v", err)
	}
}

func TestSlowStartTimesOut(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(block) })
	p := gemini.New(gemini.Options{APIKey: func(context.Context) (string, error) { return testKey, nil }, BaseURL: srv.URL, Timeout: 30 * time.Millisecond})
	_, err := p.Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x")}})
	if err == nil || !strings.Contains(err.Error(), "no reply within") {
		t.Errorf("err = %v", err)
	}
}

func TestCapabilities(t *testing.T) {
	for model, want := range map[string]bool{
		"gemini-3-flash-preview": true, "gemini-3.1-pro": true, "models/gemini-3-pro": true, "gemini-10-x": true,
		"gemini-2.5-flash": false, "gemini-2.0-flash": false, "gemma-3": false, "": true,
	} {
		p := gemini.New(gemini.Options{Model: model})
		caps := p.Capabilities()
		if caps.WebSearch != want || !caps.Tools || caps.Local {
			t.Errorf("model %q: caps = %+v", model, caps)
		}
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var hits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
	}))
	t.Cleanup(target.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	p := gemini.New(gemini.Options{
		APIKey:  func(context.Context) (string, error) { return testKey, nil },
		BaseURL: redir.URL,
	})
	_, err := p.Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x")}})
	if err == nil {
		t.Fatal("a redirect was accepted")
	}
	if hits != 0 {
		t.Errorf("the redirect target was contacted %d times, with the key header", hits)
	}
}

func TestEchoedKeyIsScrubbed(t *testing.T) {
	f := newFakeAPI(t, reply{status: 400, body: `{"error":{"message":"bad key ` + testKey + ` here"}}`})
	p := newProvider(f, "")
	_, err := p.Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x")}})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("err = %v", err)
	}
	f = newFakeAPI(t, ok(`{"error":{"message":"oops `+testKey+`"}}`))
	p = newProvider(f, "")
	_, err = chat(t, p, llm.Request{Messages: []llm.Message{user("x")}})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("stream err = %v", err)
	}
}

func TestStreamErrorIsSticky(t *testing.T) {
	f := newFakeAPI(t, ok(`{"error":{"message":"boom"}}`, `{"candidates":[{"content":{"parts":[{"text":"late"}]},"finishReason":"STOP"}]}`))
	s, err := newProvider(f, "").Chat(context.Background(), llm.Request{Messages: []llm.Message{user("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for range 3 {
		if _, err := s.Recv(); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("Recv err = %v, want boom every time", err)
		}
	}
}

func TestNullArgsAndForeignRaw(t *testing.T) {
	f := newFakeAPI(t,
		ok(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":null},"thoughtSignature":"sig"}]},"finishReason":"STOP"}]}`),
		ok(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`),
	)
	p := newProvider(f, "")
	r, err := chat(t, p, llm.Request{Messages: []llm.Message{user("x")}, Tools: []llm.ToolDef{{Name: "f"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Message.ToolCalls) != 1 || string(r.Message.ToolCalls[0].Args) != "{}" {
		t.Fatalf("calls = %+v", r.Message.ToolCalls)
	}
	if !strings.Contains(string(r.Message.Raw), `"args":{}`) {
		t.Errorf("raw replay keeps null args: %s", r.Message.Raw)
	}
	// History kept from another provider: its Raw is not Gemini parts.
	foreign := llm.Message{Role: llm.Assistant, Text: "hello", Raw: json.RawMessage(`[{"type":"text","text":"hello"}]`)}
	if _, err := chat(t, p, llm.Request{Messages: []llm.Message{user("x"), foreign, user("y")}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(f.bodies[1])
	if !strings.Contains(string(b), `"model"`) || strings.Contains(string(b), `"parts":[{}]`) {
		t.Errorf("foreign Raw sent as empty parts: %s", b)
	}
}
