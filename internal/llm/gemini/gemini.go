// Package gemini implements llm.Provider for Google's Gemini API over plain
// REST (generateContent and streamGenerateContent with server-sent events),
// with net/http only: the official SDK would add a large dependency tree for
// two endpoints. It streams replies, supports function calling, and offers
// Google Search grounding as the provider's own web search (ADR-0083,
// following ADR-0044).
//
// The API key is never read from config: the caller passes a function that
// resolves it from the keychain reference (ai.providers.gemini.api_key). It is
// sent in the x-goog-api-key header, never in the URL, and it is never logged
// and never appears in errors.
package gemini

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/llm"
)

// Name is the name of the provider in config (`ai.provider = "gemini"`).
const Name = "gemini"

// DefaultModel is used when neither the request nor the options name a model:
// a fast model that can combine Google Search with function calling.
const DefaultModel = "gemini-3-flash-preview"

const (
	defaultBaseURL   = "https://generativelanguage.googleapis.com"
	defaultMaxTokens = 1024
	defaultRetries   = 2
	defaultBackoff   = 500 * time.Millisecond
	defaultTimeout   = 60 * time.Second

	// keyTTL is how long a resolved API key is kept in memory; see the
	// Claude provider for why.
	keyTTL = 5 * time.Minute

	// maxErrorBody is how much of an error response is read.
	maxErrorBody = 4096
	// maxLine is the longest SSE line accepted.
	maxLine = 4 << 20
	// maxSources caps how many pages Done.Sources returns.
	maxSources = 10
)

// Options configure a Provider.
type Options struct {
	// APIKey resolves the API key, normally from the keychain. It is called
	// for every request, so a key stored after startup is picked up.
	APIKey func(ctx context.Context) (string, error)
	// Model is the default model (config ai.providers.gemini.model).
	Model string
	// BaseURL overrides the API host (config ai.providers.gemini.url); tests
	// point it at an httptest server.
	BaseURL string
	// HTTPClient overrides the HTTP client.
	HTTPClient *http.Client
	// MaxRetries is how often a request is retried after a 429 or 5xx
	// before any reply has started (default 2, negative for none).
	MaxRetries int
	// Backoff is the wait before the first retry, doubling each time
	// (default 500ms).
	Backoff time.Duration
	// Timeout caps the wait for the reply to start (default 60s). A reply
	// already streaming is bounded by the context only.
	Timeout time.Duration
}

// Provider talks to the Gemini API.
type Provider struct {
	o Options

	mu    sync.Mutex
	key   string
	keyAt time.Time
}

// New builds a Provider.
func New(o Options) *Provider {
	if o.Model == "" {
		o.Model = DefaultModel
	}
	if o.BaseURL == "" {
		o.BaseURL = defaultBaseURL
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = defaultRetries
	}
	if o.Backoff <= 0 {
		o.Backoff = defaultBackoff
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.HTTPClient == nil {
		// A redirect would carry the key header (Go strips only
		// Authorization) to whatever host the redirect names, so none is
		// followed; the 3xx then surfaces as an error.
		o.HTTPClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Provider{o: o}
}

// Capabilities implements llm.Provider. Search grounding counts only when the
// configured model can use it together with function calling (see
// groundsWithTools), so the core keeps the search plugin's tool otherwise.
func (p *Provider) Capabilities() llm.Caps {
	return llm.Caps{Tools: true, Vision: true, WebSearch: groundsWithTools(p.o.Model), ContextTokens: 1000000}
}

// groundsWithTools reports whether model accepts the google_search tool in the
// same request as function declarations: the Gemini 3 family does, the 2.x
// models refuse the combination.
func groundsWithTools(model string) bool {
	m := strings.TrimPrefix(strings.ToLower(model), "models/")
	if !strings.HasPrefix(m, "gemini-") {
		return false
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(m, "gemini-"), ".")
	major, _, _ = strings.Cut(major, "-")
	n, err := strconv.Atoi(major)
	return err == nil && n >= 3
}

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request) (llm.Stream, error) {
	if p.o.APIKey == nil {
		return nil, errors.New("gemini: no API key configured (set ai.providers.gemini.api_key = \"keychain:gemini\")")
	}
	key, err := p.apiKey(ctx)
	if err != nil {
		return nil, err
	}
	model := req.Model
	if model == "" {
		model = p.o.Model
	}
	body, err := p.body(req, model)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	rc, err := p.send(ctx, model, key, body)
	if err != nil {
		cancel()
		return nil, err
	}
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	return &stream{body: rc, sc: sc, cancel: cancel, key: key}, nil
}

// apiKey returns the API key, from memory when it was resolved less than
// keyTTL ago. A failure is never kept, so a key stored later is found.
func (p *Provider) apiKey(ctx context.Context) (string, error) {
	p.mu.Lock()
	if p.key != "" && time.Since(p.keyAt) < keyTTL {
		k := p.key
		p.mu.Unlock()
		return k, nil
	}
	p.mu.Unlock()
	key, err := p.o.APIKey(ctx)
	if err != nil {
		return "", fmt.Errorf("gemini: API key: %w", err)
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("gemini: API key is empty")
	}
	p.mu.Lock()
	p.key, p.keyAt = key, time.Now()
	p.mu.Unlock()
	return key, nil
}

// dropKey forgets the kept key, after the API refused it.
func (p *Provider) dropKey() {
	p.mu.Lock()
	p.key, p.keyAt = "", time.Time{}
	p.mu.Unlock()
}

// send posts body and returns the response body once the API has accepted it
// (2xx). Rate limits and server errors are retried with a doubling wait.
// The caller closes the body.
func (p *Provider) send(ctx context.Context, model, key string, body []byte) (io.ReadCloser, error) {
	endpoint := strings.TrimRight(p.o.BaseURL, "/") + "/v1beta/models/" + url.PathEscape(strings.TrimPrefix(model, "models/")) + ":streamGenerateContent?alt=sse"
	wait := p.o.Backoff
	for attempt := 0; ; attempt++ {
		rc, err := p.once(ctx, endpoint, key, body)
		var he *httpError
		retry := errors.As(err, &he) && (he.status == http.StatusTooManyRequests || he.status >= 500)
		if err == nil {
			return rc, nil
		}
		if he != nil && (he.status == http.StatusUnauthorized || he.status == http.StatusForbidden || he.invalidKey) {
			p.dropKey()
		}
		if !retry || attempt >= max(p.o.MaxRetries, 0) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("gemini: %w", ctx.Err())
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// once makes one attempt. The request timeout covers the wait for the
// response headers only; the reply then streams under ctx.
func (p *Provider) once(ctx context.Context, endpoint, key string, body []byte) (io.ReadCloser, error) {
	rctx, cancel := context.WithCancel(ctx)
	hr, err := http.NewRequestWithContext(rctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("gemini: %w", redact(err, key))
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("x-goog-api-key", key)
	timer := time.AfterFunc(p.o.Timeout, cancel)
	resp, err := p.o.HTTPClient.Do(hr)
	inTime := timer.Stop()
	if err != nil {
		cancel()
		if !inTime && ctx.Err() == nil {
			return nil, errors.New("gemini: no reply within " + p.o.Timeout.String())
		}
		return nil, fmt.Errorf("gemini: %w", redact(err, key))
	}
	if resp.StatusCode/100 != 2 {
		defer cancel()
		defer func() { _ = resp.Body.Close() }()
		return nil, readError(resp, key)
	}
	return &cancelBody{ReadCloser: resp.Body, cancel: cancel}, nil
}

// cancelBody cancels its request context when closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// redact removes the key from an error, in case a transport echoed it.
func redact(err error, key string) error {
	if key != "" && strings.Contains(err.Error(), key) {
		return errors.New(strings.ReplaceAll(err.Error(), key, "[key]"))
	}
	return err
}

// scrub replaces the key in s, in case the API echoed it.
func scrub(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, "[key]")
	}
	return s
}

// httpError is an error response from the API.
type httpError struct {
	status     int
	msg        string
	invalidKey bool
}

func (e *httpError) Error() string {
	s := "gemini: " + strconv.Itoa(e.status) + " " + http.StatusText(e.status)
	if e.msg != "" {
		s += ": " + e.msg
	}
	return s
}

func readError(resp *http.Response, key string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var e struct {
		Error struct {
			Message string `json:"message"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	he := &httpError{status: resp.StatusCode}
	if json.Unmarshal(b, &e) == nil {
		he.msg = scrub(oneLine(e.Error.Message, 300), key)
		for _, d := range e.Error.Details {
			if d.Reason == "API_KEY_INVALID" {
				he.invalidKey = true
			}
		}
	}
	return he
}

// oneLine collapses s to one line of at most n bytes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

// --- request ---

type part struct {
	Text             string            `json:"text,omitempty"`
	FunctionCall     *functionCall     `json:"functionCall,omitempty"`
	FunctionResponse *functionResponse `json:"functionResponse,omitempty"`
	ThoughtSignature string            `json:"thoughtSignature,omitempty"`
	Thought          bool              `json:"thought,omitempty"`
}

type functionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type functionResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type functionDecl struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type tool struct {
	FunctionDeclarations []functionDecl `json:"functionDeclarations,omitempty"`
	GoogleSearch         *struct{}      `json:"googleSearch,omitempty"`
}

type request struct {
	SystemInstruction *content  `json:"systemInstruction,omitempty"`
	Contents          []content `json:"contents"`
	Tools             []tool    `json:"tools,omitempty"`
	GenerationConfig  struct {
		MaxOutputTokens int `json:"maxOutputTokens"`
	} `json:"generationConfig"`
}

// body builds the request JSON.
func (p *Provider) body(req llm.Request, model string) ([]byte, error) {
	var r request
	r.GenerationConfig.MaxOutputTokens = req.MaxTokens
	if r.GenerationConfig.MaxOutputTokens <= 0 {
		r.GenerationConfig.MaxOutputTokens = defaultMaxTokens
	}
	if req.System != "" {
		r.SystemInstruction = &content{Parts: []part{{Text: req.System}}}
	}
	if len(req.Tools) > 0 {
		var decls []functionDecl
		for _, t := range req.Tools {
			d := functionDecl{Name: t.Name, Description: t.Description}
			if len(t.Schema) > 0 {
				if !json.Valid(t.Schema) {
					return nil, fmt.Errorf("gemini: tool %s: bad schema", t.Name)
				}
				d.ParametersJSONSchema = t.Schema
			}
			decls = append(decls, d)
		}
		r.Tools = append(r.Tools, tool{FunctionDeclarations: decls})
	}
	// Older models refuse search grounding beside function declarations;
	// there, search is offered only to a request with no tools.
	if req.WebSearch && (len(req.Tools) == 0 || groundsWithTools(model)) {
		r.Tools = append(r.Tools, tool{GoogleSearch: &struct{}{}})
	}
	cs, err := contents(req.Messages)
	if err != nil {
		return nil, err
	}
	r.Contents = cs
	return json.Marshal(r)
}

// contents converts the conversation. Consecutive tool results are merged into
// one user turn, as the API requires for parallel calls.
func contents(in []llm.Message) ([]content, error) {
	var out []content
	names := map[string]string{} // tool call id -> tool name
	var results []part
	flush := func() {
		if len(results) > 0 {
			out = append(out, content{Role: "user", Parts: results})
			results = nil
		}
	}
	for _, m := range in {
		if m.Role != llm.ToolResult {
			flush()
		}
		switch m.Role {
		case llm.User:
			out = append(out, content{Role: "user", Parts: []part{{Text: m.Text}}})
		case llm.Assistant:
			var parts []part
			if len(m.Raw) > 0 {
				// The reply as the API sent it, with the thought
				// signatures that bind a function call to its reasoning.
				if err := json.Unmarshal(m.Raw, &parts); err != nil || !usable(parts) {
					// Not this provider's own form (history kept from
					// another provider): use the plain text and calls.
					parts = nil
				}
			}
			if len(parts) > 0 {
				for _, pt := range parts {
					if pt.FunctionCall != nil && pt.FunctionCall.ID != "" {
						names[pt.FunctionCall.ID] = pt.FunctionCall.Name
					}
				}
				for _, c := range m.ToolCalls {
					names[c.ID] = c.Name
				}
			} else {
				if m.Text != "" {
					parts = append(parts, part{Text: m.Text})
				}
				for _, c := range m.ToolCalls {
					args := c.Args
					if len(args) == 0 || string(bytes.TrimSpace(args)) == "null" {
						args = json.RawMessage("{}")
					} else if !json.Valid(args) {
						return nil, fmt.Errorf("gemini: tool call %s: bad args", c.Name)
					}
					names[c.ID] = c.Name
					parts = append(parts, part{FunctionCall: &functionCall{ID: c.ID, Name: c.Name, Args: args}})
				}
			}
			if len(parts) == 0 {
				continue
			}
			out = append(out, content{Role: "model", Parts: parts})
		case llm.ToolResult:
			name, ok := names[m.ToolCallID]
			if !ok {
				return nil, fmt.Errorf("gemini: tool result %q has no matching call", m.ToolCallID)
			}
			key := "output"
			if m.IsError {
				key = "error"
			}
			results = append(results, part{FunctionResponse: &functionResponse{
				ID: m.ToolCallID, Name: name, Response: map[string]any{key: m.Text},
			}})
		default:
			return nil, fmt.Errorf("gemini: unknown role %q", m.Role)
		}
	}
	flush()
	return out, nil
}

// usable reports whether parts look like this provider's own replay: some
// part carries text, a call or a signature.
func usable(parts []part) bool {
	for _, p := range parts {
		if p.Text != "" || p.FunctionCall != nil || p.ThoughtSignature != "" {
			return true
		}
	}
	return false
}

// --- response ---

type chunk struct {
	Candidates []struct {
		Content      content `json:"content"`
		FinishReason string  `json:"finishReason"`
		Grounding    *struct {
			Queries []string `json:"webSearchQueries"`
			Chunks  []struct {
				Web *struct {
					URI   string `json:"uri"`
					Title string `json:"title"`
				} `json:"web"`
			} `json:"groundingChunks"`
		} `json:"groundingMetadata"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Usage *struct {
		Prompt   int `json:"promptTokenCount"`
		Cached   int `json:"cachedContentTokenCount"`
		Output   int `json:"candidatesTokenCount"`
		Thoughts int `json:"thoughtsTokenCount"`
		ToolUse  int `json:"toolUsePromptTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// stream adapts the SSE response to llm.Stream.
type stream struct {
	body   io.ReadCloser
	sc     *bufio.Scanner
	cancel context.CancelFunc
	key    string // for redacting error text

	pending []llm.Event
	done    bool
	closed  bool
	err     error // a failure to report once pending events are read

	parts    []part // the reply's parts, for replay
	calls    int
	signed   bool // some part carries a thought signature
	finish   string
	usage    llm.Usage
	queries  map[string]bool
	sources  []llm.Source
	seenURL  map[string]bool
	grounded bool
}

func (s *stream) Recv() (llm.Event, error) {
	for {
		if len(s.pending) > 0 {
			e := s.pending[0]
			s.pending = s.pending[1:]
			return e, nil
		}
		if s.err != nil {
			return llm.Event{}, s.err
		}
		if s.done {
			return llm.Event{}, io.EOF
		}
		data, ok := s.next()
		if !ok {
			if err := s.sc.Err(); err != nil {
				return llm.Event{}, fmt.Errorf("gemini: %w", err)
			}
			if s.finish == "" {
				return llm.Event{}, io.ErrUnexpectedEOF
			}
			s.finishReply()
			continue
		}
		if err := s.handle(data); err != nil {
			s.err = err
			continue
		}
	}
}

// next returns the data of the next SSE event, or false at the end.
func (s *stream) next() ([]byte, bool) {
	var data []byte
	for s.sc.Scan() {
		line := s.sc.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				return data, true
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")...)
		}
	}
	if len(data) > 0 {
		return data, true
	}
	return nil, false
}

func (s *stream) handle(data []byte) error {
	if string(data) == "[DONE]" {
		return nil
	}
	var c chunk
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("gemini: bad stream data: %w", err)
	}
	if c.Error != nil {
		return fmt.Errorf("gemini: %s", scrub(oneLine(c.Error.Message, 300), s.key))
	}
	if c.PromptFeedback != nil && c.PromptFeedback.BlockReason != "" {
		return fmt.Errorf("gemini: the request was blocked (%s)", c.PromptFeedback.BlockReason)
	}
	if u := c.Usage; u != nil {
		// Counts are totals so far, so the last chunk's win.
		s.usage.InputTokens = max(u.Prompt-u.Cached, 0) + u.ToolUse
		s.usage.CacheReadTokens = u.Cached
		s.usage.OutputTokens = u.Output + u.Thoughts
	}
	if len(c.Candidates) == 0 {
		return nil
	}
	cand := c.Candidates[0]
	for _, pt := range cand.Content.Parts {
		switch {
		case pt.Thought:
			// A thought summary is not part of the answer.
		case pt.FunctionCall != nil:
			s.calls++
			fc := *pt.FunctionCall
			if fc.ID == "" {
				fc.ID = "call_" + strconv.Itoa(s.calls)
			}
			args := fc.Args
			if len(args) == 0 || string(bytes.TrimSpace(args)) == "null" {
				args = json.RawMessage("{}")
			}
			fc.Args = args
			pt.FunctionCall = &fc
			s.keep(pt)
			s.pending = append(s.pending, llm.Event{Kind: llm.ToolCallEvent, ToolCall: llm.ToolCall{ID: fc.ID, Name: fc.Name, Args: args}})
		case pt.Text != "":
			s.keep(pt)
			s.pending = append(s.pending, llm.Event{Kind: llm.TextDelta, Text: pt.Text})
		case pt.ThoughtSignature != "":
			s.keep(pt)
		}
	}
	if g := cand.Grounding; g != nil {
		s.grounded = true
		if s.queries == nil {
			s.queries, s.seenURL = map[string]bool{}, map[string]bool{}
		}
		for _, q := range g.Queries {
			s.queries[q] = true
		}
		for _, gc := range g.Chunks {
			if gc.Web == nil || s.seenURL[gc.Web.URI] || len(s.sources) >= maxSources ||
				(!strings.HasPrefix(gc.Web.URI, "https://") && !strings.HasPrefix(gc.Web.URI, "http://")) {
				continue
			}
			s.seenURL[gc.Web.URI] = true
			s.sources = append(s.sources, llm.Source{Title: strings.TrimSpace(gc.Web.Title), URL: gc.Web.URI})
		}
	}
	if cand.FinishReason != "" {
		s.finish = cand.FinishReason
	}
	return nil
}

// keep records a part for replay. Streamed text parts are joined so the
// replay holds one part per run of text.
func (s *stream) keep(pt part) {
	if pt.ThoughtSignature != "" {
		s.signed = true
	}
	if n := len(s.parts); n > 0 && pt.Text != "" && pt.ThoughtSignature == "" &&
		s.parts[n-1].Text != "" && s.parts[n-1].ThoughtSignature == "" {
		s.parts[n-1].Text += pt.Text
		return
	}
	s.parts = append(s.parts, pt)
}

// finishReply queues the Done event, or fails for a reply the model did not
// finish normally.
func (s *stream) finishReply() {
	s.done = true
	e := llm.Event{Kind: llm.Done, Usage: s.usage, Untrusted: s.grounded}
	switch s.finish {
	case "STOP", "FINISH_REASON_UNSPECIFIED", "":
		e.Stop = llm.StopEnd
	case "MAX_TOKENS":
		e.Stop = llm.StopMaxTokens
	default:
		// SAFETY, RECITATION, MALFORMED_FUNCTION_CALL and the like: there
		// is no complete reply to act on.
		// The tokens were still spent, so the usage goes with the error.
		s.err = &llm.UsageError{Err: fmt.Errorf("gemini: the reply stopped early (%s)", s.finish), Usage: s.usage}
		return
	}
	if s.calls > 0 && e.Stop == llm.StopEnd {
		e.Stop = llm.StopToolUse
	}
	if s.queries != nil {
		e.Usage.WebSearches = len(s.queries)
	}
	e.Sources = s.sources
	if s.signed {
		if raw, err := json.Marshal(s.parts); err == nil {
			e.Raw = raw
		}
	}
	s.pending = append(s.pending, e)
}

func (s *stream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	s.cancel()
	return s.body.Close()
}
