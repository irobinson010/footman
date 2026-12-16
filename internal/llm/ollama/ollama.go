// Package ollama implements llm.Provider for Ollama through its native chat
// API, /api/chat (ADR-0082). It streams replies as newline-delimited JSON,
// passes tool calls, reports token counts, sets the context window (which
// Ollama's OpenAI-compatible endpoint cannot) and loads the model when the
// wake word is heard, so the first reply does not wait for the disk.
//
// Ollama normally runs on this computer and needs no key; an API key, for an
// Ollama behind a proxy that asks for one, is resolved from the keychain
// reference (ai.providers.ollama.api_key) and never logged. Requests go
// through llmnet, so in the offline and local-first modes (ai.mode) they
// reach only this computer and the local network.
package ollama

import (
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
	"github.com/irobinson010/footman/internal/llm/llmnet"
)

// Name is the name of the provider in config (`ai.provider = "ollama"`).
const Name = "ollama"

const (
	// DefaultURL is where Ollama listens unless told otherwise.
	DefaultURL = "http://localhost:11434"
	// DefaultModel is used when neither the request nor the options name a
	// model: small, quick, and able to call tools.
	DefaultModel = "llama3.2"

	defaultMaxTokens = 1024
	// contextTokens is the context window asked for. Ollama's own default
	// (as low as 2048 or 4096 tokens, depending on the version and memory)
	// can be smaller than the system prompt and the tool definitions, and
	// Ollama then silently drops the start of the prompt.
	contextTokens = 8192
	// defaultTimeout caps a whole request: loading a model from disk can
	// take a minute, and a model on the CPU writes slowly.
	defaultTimeout = 180 * time.Second
	// warmEvery is the least time between two model loads by Warm.
	warmEvery = 30 * time.Second
)

// Options configure a Provider.
type Options struct {
	// URL is Ollama's address (config ai.providers.ollama.url); empty means
	// DefaultURL. A trailing /api or /v1 is ignored.
	URL string
	// Model is the default model (config ai.providers.ollama.model).
	Model string
	// Reasoning says how reasoning written inline in the reply is found
	// (config ai.providers.ollama.reasoning): llmnet.ReasoningAuto (or
	// empty), ReasoningStrip or ReasoningNone.
	Reasoning string
	// APIKey resolves an API key, for an Ollama behind a proxy that asks
	// for one; nil sends none.
	APIKey func(ctx context.Context) (string, error)
	// Mode returns the current ai.mode; nil means cloud.
	Mode func() string
	// Timeout caps one whole request (default 180s).
	Timeout time.Duration
	// Logf, if set, receives notes worth a line in the daemon log, such as
	// a model that cannot use tools. Never content or keys.
	Logf func(format string, args ...any)
}

// Provider talks to Ollama.
type Provider struct {
	o      Options
	client *llmnet.Client
	key    llmnet.Key

	mu       sync.Mutex
	noTools  map[string]bool // models that refused tools
	warmedAt time.Time
}

// New builds a Provider.
func New(o Options) *Provider {
	if o.URL == "" {
		o.URL = DefaultURL
	}
	o.URL = strings.TrimRight(o.URL, "/")
	for _, suffix := range []string{"/api", "/v1"} {
		o.URL = strings.TrimSuffix(o.URL, suffix)
	}
	if o.Model == "" {
		o.Model = DefaultModel
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	p := &Provider{o: o, client: llmnet.NewClient(o.Mode), noTools: map[string]bool{}}
	p.key.Resolve = o.APIKey
	return p
}

// Capabilities implements llm.Provider. Tools is false once the default
// model has refused them. Local is true when Ollama is certainly on this
// computer or the local network, by its address or because ai.mode lets
// nothing else through. There is no server-side web search, so a web search
// plugin is offered instead (ADR-0078).
func (p *Provider) Capabilities() llm.Caps {
	p.mu.Lock()
	tools := !p.noTools[p.o.Model]
	p.mu.Unlock()
	return llm.Caps{
		Tools:         tools,
		Local:         llmnet.URLIsLocal(p.o.URL) || llmnet.LocalOnly(p.client.Mode()),
		ContextTokens: contextTokens,
	}
}

// Wire types of /api/chat.
type (
	chatRequest struct {
		Model    string         `json:"model"`
		Messages []chatMessage  `json:"messages"`
		Tools    []chatTool     `json:"tools,omitempty"`
		Stream   bool           `json:"stream"`
		Options  map[string]int `json:"options,omitempty"`
	}
	chatMessage struct {
		Role      string         `json:"role"`
		Content   string         `json:"content"`
		ToolCalls []chatToolCall `json:"tool_calls,omitempty"`
		ToolName  string         `json:"tool_name,omitempty"`
	}
	chatToolCall struct {
		ID       string       `json:"id,omitempty"`
		Function chatFunction `json:"function"`
	}
	chatFunction struct {
		Name string `json:"name"`
		// Arguments is a JSON object (not a string, as in OpenAI's API).
		Arguments json.RawMessage `json:"arguments"`
	}
	chatTool struct {
		Type     string      `json:"type"`
		Function chatToolDef `json:"function"`
	}
	chatToolDef struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	}
)

var emptyObject = json.RawMessage("{}")

// emptySchema is the parameters of a tool without a schema.
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request) (llm.Stream, error) {
	model := req.Model
	if model == "" {
		model = p.o.Model
	}
	if _, err := url.Parse(p.o.URL); err != nil {
		return nil, errors.New("ollama: ai.providers.ollama.url is not a valid address")
	}
	key, err := p.key.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("ollama: API key: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	for {
		p.mu.Lock()
		tools := len(req.Tools) > 0 && !p.noTools[model]
		p.mu.Unlock()
		body, err := p.body(req, model, tools)
		if err != nil {
			cancel()
			return nil, err
		}
		resp, err := p.post(ctx, "/api/chat", body, key) //nolint:bodyclose // the stream closes it
		if err == nil {
			return &stream{body: resp.Body, lines: llmnet.NewLines(resp.Body), cancel: cancel, ctx: ctx, key: key, timeout: p.o.Timeout, think: llmnet.NewThinkFilter(p.o.Reasoning)}, nil
		}
		var se *llmnet.StatusError
		if errors.As(err, &se) {
			switch {
			case tools && strings.Contains(strings.ToLower(se.Message), "does not support tools"):
				p.mu.Lock()
				p.noTools[model] = true
				p.mu.Unlock()
				p.logf("ollama: model %s cannot use tools; sending requests to it without tools (Footman cannot act for you with it; pick a model with tool support, such as %s)", model, DefaultModel)
				continue
			case se.Status == http.StatusNotFound && strings.Contains(se.Message, "not found"):
				cancel()
				return nil, fmt.Errorf("ollama: model %s is not installed (run: ollama pull %s): %w", model, model, err)
			case se.Auth():
				p.key.Drop()
				cancel()
				return nil, fmt.Errorf("ollama: the server refused the request (%w); if it needs an API key, set ai.providers.ollama.api_key = \"keychain:ollama\"", err)
			}
		}
		cancel()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("ollama: no reply within %s: %w", p.o.Timeout, err)
		}
		return nil, fmt.Errorf("ollama: %w", err)
	}
}

// post sends body to path with the safe retries of llmnet.
func (p *Provider) post(ctx context.Context, path string, body []byte, key string) (*http.Response, error) {
	return p.client.Send(ctx, func(ctx context.Context) (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.o.URL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		return r, nil
	}, key, errorMessage)
}

func (p *Provider) logf(format string, args ...any) {
	if p.o.Logf != nil {
		p.o.Logf(format, args...)
	}
}

// errorMessage takes the explanation out of an error body,
// {"error":"..."}.
func errorMessage(b []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	return e.Error
}

// body is the request body. Without tools, the conversation's tool calls and
// results are left out too.
func (p *Provider) body(req llm.Request, model string, tools bool) ([]byte, error) {
	max := req.MaxTokens
	if max <= 0 {
		max = defaultMaxTokens
	}
	cr := chatRequest{Model: model, Stream: true, Options: map[string]int{"num_predict": max, "num_ctx": contextTokens}}
	if req.System != "" {
		cr.Messages = append(cr.Messages, chatMessage{Role: "system", Content: req.System})
	}
	if tools {
		for _, t := range req.Tools {
			schema := t.Schema
			if len(schema) == 0 {
				schema = emptySchema
			} else if !json.Valid(schema) {
				return nil, fmt.Errorf("ollama: tool %s: bad schema", t.Name)
			}
			cr.Tools = append(cr.Tools, chatTool{Type: "function", Function: chatToolDef{Name: t.Name, Description: t.Description, Parameters: schema}})
		}
	}
	// Tool results name their tool: Ollama matches them by name.
	names := map[string]string{}
	for _, m := range req.Messages {
		switch m.Role {
		case llm.User:
			cr.Messages = append(cr.Messages, chatMessage{Role: "user", Content: m.Text})
		case llm.Assistant:
			cm := chatMessage{Role: "assistant", Content: m.Text}
			if tools {
				for _, c := range m.ToolCalls {
					names[c.ID] = c.Name
					args := c.Args
					if !isObject(args) {
						args = emptyObject
					}
					cm.ToolCalls = append(cm.ToolCalls, chatToolCall{ID: c.ID, Function: chatFunction{Name: c.Name, Arguments: args}})
				}
			}
			if cm.Content == "" && len(cm.ToolCalls) == 0 {
				continue
			}
			cr.Messages = append(cr.Messages, cm)
		case llm.ToolResult:
			if !tools {
				continue
			}
			text := m.Text
			if m.IsError {
				text = "Error: " + text
			}
			cr.Messages = append(cr.Messages, chatMessage{Role: "tool", Content: text, ToolName: names[m.ToolCallID]})
		default:
			return nil, fmt.Errorf("ollama: unknown role %q", m.Role)
		}
	}
	b, err := json.Marshal(cr)
	if err != nil {
		return nil, fmt.Errorf("ollama: request: %w", err)
	}
	return b, nil
}

// isObject says whether raw is a JSON object.
func isObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && json.Valid(raw)
}

// Warm loads the model into memory for a request that is about to come (the
// wake word was just heard): a chat request with no messages, which makes
// Ollama load the model and generate nothing. It sends no content, does
// nothing more than once in warmEvery, and never fails.
func (p *Provider) Warm(ctx context.Context) {
	key, err := p.key.Get(ctx)
	if err != nil {
		return
	}
	p.mu.Lock()
	if time.Since(p.warmedAt) < warmEvery {
		p.mu.Unlock()
		return
	}
	p.warmedAt = time.Now()
	p.mu.Unlock()
	// The same context window as a chat: with another, Ollama would load
	// the model again for the first request.
	body, err := json.Marshal(struct {
		Model    string         `json:"model"`
		Messages []chatMessage  `json:"messages"`
		Stream   bool           `json:"stream"`
		Options  map[string]int `json:"options"`
	}{p.o.Model, []chatMessage{}, false, map[string]int{"num_ctx": contextTokens}})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	defer cancel()
	if resp, err := p.post(ctx, "/api/chat", body, key); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
}

// chunk is one streamed line.
type chunk struct {
	Message struct {
		Content   string `json:"content"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Error           string `json:"error"`
}

// stream reads the NDJSON lines of one reply.
type stream struct {
	body    io.ReadCloser
	lines   *llmnet.Lines
	cancel  context.CancelFunc
	ctx     context.Context
	key     string // removed from a server's error text
	timeout time.Duration
	think   llmnet.ThinkFilter
	err     error // the first failure, returned from then on

	calls   int
	pending []llm.Event
	done    bool
	closed  sync.Once
}

// Recv implements llm.Stream. A failure is final: every later call returns
// it again.
func (s *stream) Recv() (llm.Event, error) {
	if s.err != nil {
		return llm.Event{}, s.err
	}
	e, err := s.recv()
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return e, err
}

func (s *stream) recv() (llm.Event, error) {
	for {
		if len(s.pending) > 0 {
			e := s.pending[0]
			s.pending = s.pending[1:]
			return e, nil
		}
		if s.done {
			return llm.Event{}, io.EOF
		}
		line, err := s.lines.Next()
		if errors.Is(err, io.EOF) {
			return llm.Event{}, fmt.Errorf("ollama: %w", io.ErrUnexpectedEOF)
		}
		if err != nil {
			return llm.Event{}, s.fail(err)
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if err := s.handle(line); err != nil {
			return llm.Event{}, err
		}
	}
}

// fail is the error for a failed read: the time ran out, the caller
// cancelled, or the connection broke.
func (s *stream) fail(err error) error {
	if errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("ollama: no reply within %s: %w", s.timeout, context.DeadlineExceeded)
	}
	if s.ctx.Err() != nil {
		return fmt.Errorf("ollama: %w", s.ctx.Err())
	}
	return fmt.Errorf("ollama: %w", err)
}

func (s *stream) handle(line []byte) error {
	var c chunk
	if err := json.Unmarshal(line, &c); err != nil {
		return fmt.Errorf("ollama: bad line: %w", err)
	}
	if c.Error != "" {
		return fmt.Errorf("ollama: %s", llmnet.Clean(c.Error, s.key))
	}
	// Reasoning comes in its own field (thinking), which is never spoken;
	// a model or an older Ollama may still write it inline in <think> tags.
	if t := s.think.Feed(c.Message.Content); t != "" {
		s.pending = append(s.pending, llm.Event{Kind: llm.TextDelta, Text: t})
	}
	for _, tc := range c.Message.ToolCalls {
		if tc.Function.Name == "" {
			continue
		}
		id := tc.ID
		if id == "" {
			id = "call_" + strconv.Itoa(s.calls)
		}
		s.calls++
		s.pending = append(s.pending, llm.Event{Kind: llm.ToolCallEvent, ToolCall: llm.ToolCall{ID: id, Name: tc.Function.Name, Args: args(tc.Function.Arguments)}})
	}
	if !c.Done {
		return nil
	}
	if t := s.think.Flush(); t != "" {
		s.pending = append(s.pending, llm.Event{Kind: llm.TextDelta, Text: t})
	}
	stop := llm.StopEnd
	switch {
	case s.calls > 0:
		stop = llm.StopToolUse
	case c.DoneReason == "length":
		stop = llm.StopMaxTokens
	}
	s.done = true
	s.pending = append(s.pending, llm.Event{Kind: llm.Done, Stop: stop, Usage: llm.Usage{InputTokens: c.PromptEvalCount, OutputTokens: c.EvalCount}})
	return nil
}

// args is a tool call's arguments as a JSON object. Ollama sends an object;
// a string holding one (as some proxies pass on) is unwrapped, and anything
// else becomes "{}", so the tool reports what is missing.
func args(raw json.RawMessage) json.RawMessage {
	if isObject(raw) {
		return raw
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && isObject(json.RawMessage(s)) {
		return json.RawMessage(s)
	}
	return emptyObject
}

func (s *stream) Close() error {
	var err error
	s.closed.Do(func() {
		s.cancel()
		err = s.body.Close()
	})
	return err
}
