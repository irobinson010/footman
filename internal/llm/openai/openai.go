// Package openai implements llm.Provider for the OpenAI Chat Completions API
// and the servers that speak it: OpenAI itself, OpenRouter, LM Studio,
// llama.cpp's server and vLLM (ADR-0082). It streams replies over
// server-sent events, assembles tool calls whose arguments arrive in pieces,
// and reports token usage for the cost caps.
//
// It is plain net/http, not an SDK: the compatible servers differ from
// OpenAI in small ways (no stream_options, no tools without a flag, error
// bodies of their own) that the provider has to see to handle.
//
// The API key is never read from config: the caller passes a function that
// resolves it from the keychain reference (ai.providers.<name>.api_key).
// Servers on this computer usually need none. The key is never logged and
// never appears in errors. Requests go through llmnet, so in the offline and
// local-first modes (ai.mode) they reach only this computer and the local
// network.
package openai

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

// Name is the name of the provider in config (`ai.provider = "openai"`).
const Name = "openai"

// Preset is a known OpenAI-compatible service: the config name that selects
// it, and its defaults.
type Preset struct {
	// URL is the default base URL, up to and including /v1.
	URL string
	// Model is the default model, or "" when the owner must name one.
	Model string
}

// Presets are the services that can be named in ai.provider. Each has its
// own ai.providers.<name> section; url overrides the default address.
var Presets = map[string]Preset{
	// OpenAI's own API; the key is required.
	Name: {URL: "https://api.openai.com/v1", Model: "gpt-5-mini"},
	// OpenRouter routes to many models; the key is required.
	"openrouter": {URL: "https://openrouter.ai/api/v1"},
	// LM Studio's local server.
	"lmstudio": {URL: "http://localhost:1234/v1"},
	// llama.cpp's llama-server, which serves the one model it loaded and
	// ignores the model name.
	"llamacpp": {URL: "http://localhost:8080/v1", Model: "default"},
	// vLLM's OpenAI-compatible server.
	"vllm": {URL: "http://localhost:8000/v1"},
}

const (
	defaultMaxTokens = 1024
	// cloudTimeout caps a whole request to a server elsewhere.
	cloudTimeout = 60 * time.Second
	// localTimeout caps a whole request to a server on this computer or
	// the local network, which may first have to load the model from disk.
	localTimeout = 180 * time.Second
	// warmEvery is the least time between two connection warm-ups.
	warmEvery = 30 * time.Second
)

// Options configure a Provider.
type Options struct {
	// Name is the provider's config name ("openai", "lmstudio"...), used in
	// messages; empty means "openai".
	Name string
	// URL is the base URL, up to and including /v1 (config
	// ai.providers.<name>.url); empty means the preset's.
	URL string
	// Model is the default model (config ai.providers.<name>.model); empty
	// means the preset's.
	Model string
	// Effort is the reasoning effort for reasoning models (config
	// ai.providers.<name>.effort): low, medium or high (xhigh and max are
	// sent as high). "default" sends none, since models that do not reason
	// refuse the parameter; empty sends low to OpenAI's reasoning models
	// and none otherwise.
	Effort string
	// Reasoning says how inline reasoning is found (config
	// ai.providers.<name>.reasoning): llmnet.ReasoningAuto (or empty),
	// ReasoningStrip or ReasoningNone.
	Reasoning string
	// APIKey resolves the API key, normally from the keychain; nil sends
	// none (most local servers need none).
	APIKey func(ctx context.Context) (string, error)
	// Mode returns the current ai.mode; nil means cloud.
	Mode func() string
	// Timeout caps one whole request; 0 means 60s, or 180s for a server on
	// this computer or the local network.
	Timeout time.Duration
	// Logf, if set, receives notes worth a line in the daemon log, such as
	// a model that cannot use tools. Never content or keys.
	Logf func(format string, args ...any)
}

// Provider talks to an OpenAI-compatible Chat Completions API.
type Provider struct {
	o      Options
	client *llmnet.Client
	key    llmnet.Key
	// maxCompletion sends max_completion_tokens instead of max_tokens:
	// OpenAI wants it (reasoning models refuse max_tokens); the
	// compatible servers know only max_tokens.
	maxCompletion bool

	mu sync.Mutex
	// noTools are the models that refused a request with tools.
	noTools map[string]bool
	// noUsage is set when the server refused stream_options.
	noUsage  bool
	warmedAt time.Time
}

// New builds a Provider.
func New(o Options) *Provider {
	if o.Name == "" {
		o.Name = Name
	}
	pre := Presets[o.Name]
	if o.URL == "" {
		o.URL = pre.URL
		if o.URL == "" {
			o.URL = Presets[Name].URL
		}
	}
	o.URL = strings.TrimRight(o.URL, "/")
	if o.Model == "" {
		o.Model = pre.Model
	}
	if o.Timeout <= 0 {
		o.Timeout = cloudTimeout
		if llmnet.URLIsLocal(o.URL) {
			o.Timeout = localTimeout
		}
	}
	p := &Provider{o: o, client: llmnet.NewClient(o.Mode), noTools: map[string]bool{}}
	p.key.Resolve = o.APIKey
	if u, err := url.Parse(o.URL); err == nil && strings.EqualFold(u.Hostname(), "api.openai.com") {
		p.maxCompletion = true
	}
	return p
}

// Capabilities implements llm.Provider. Tools is false once the default
// model has refused them. Local is true when the server is certainly on this
// computer or the local network, by its address or because ai.mode lets
// nothing else through. There is no server-side web search, so a web search
// plugin is offered instead (ADR-0078).
func (p *Provider) Capabilities() llm.Caps {
	p.mu.Lock()
	tools := !p.noTools[p.o.Model]
	p.mu.Unlock()
	return llm.Caps{
		Tools:   tools,
		Caching: p.maxCompletion, // OpenAI caches long prompts on its own
		Local:   llmnet.URLIsLocal(p.o.URL) || llmnet.LocalOnly(p.client.Mode()),
	}
}

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request) (llm.Stream, error) {
	model := req.Model
	if model == "" {
		model = p.o.Model
	}
	if model == "" {
		return nil, fmt.Errorf("%s: no model configured (set ai.providers.%s.model)", p.o.Name, p.o.Name)
	}
	if _, err := url.Parse(p.o.URL); err != nil {
		return nil, fmt.Errorf("%s: ai.providers.%s.url is not a valid address", p.o.Name, p.o.Name)
	}
	key, err := p.key.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: API key: %w", p.o.Name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	for {
		p.mu.Lock()
		tools := len(req.Tools) > 0 && !p.noTools[model]
		usage := !p.noUsage
		p.mu.Unlock()
		body, err := p.body(req, model, tools, usage)
		if err != nil {
			cancel()
			return nil, err
		}
		resp, err := p.client.Send(ctx, func(ctx context.Context) (*http.Request, error) { //nolint:bodyclose // the stream closes it
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.o.URL+"/chat/completions", bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "text/event-stream")
			if key != "" {
				r.Header.Set("Authorization", "Bearer "+key)
			}
			return r, nil
		}, key, errorMessage)
		if err == nil {
			return &stream{body: resp.Body, lines: llmnet.NewLines(resp.Body), cancel: cancel, ctx: ctx, name: p.o.Name, think: llmnet.NewThinkFilter(p.o.Reasoning),
				key: key, timeout: p.o.Timeout, calls: map[int]*toolBlock{}}, nil
		}
		var se *llmnet.StatusError
		if errors.As(err, &se) {
			switch {
			case tools && refusesTools(se):
				p.mu.Lock()
				p.noTools[model] = true
				p.mu.Unlock()
				p.logf("%s: model %s cannot use tools here (%s); sending requests to it without tools", p.o.Name, model, se.Message)
				continue
			case usage && refusesStreamOptions(se):
				p.mu.Lock()
				p.noUsage = true
				p.mu.Unlock()
				continue
			case se.Auth():
				p.key.Drop()
				cancel()
				if key == "" {
					return nil, fmt.Errorf("%s: the server wants an API key (%w); set ai.providers.%s.api_key = \"keychain:%s\"", p.o.Name, err, p.o.Name, p.o.Name)
				}
				return nil, fmt.Errorf("%s: the server refused the API key (%w)", p.o.Name, err)
			}
		}
		cancel()
		return nil, p.wrap(ctx, err)
	}
}

// wrap names the provider in err and says plainly when the time ran out.
func (p *Provider) wrap(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: no reply within %s: %w", p.o.Name, p.o.Timeout, err)
	}
	return fmt.Errorf("%s: %w", p.o.Name, err)
}

func (p *Provider) logf(format string, args ...any) {
	if p.o.Logf != nil {
		p.o.Logf(format, args...)
	}
}

// refusesTools says whether an error reply is the server or model saying it
// cannot take tools: OpenRouter's "No endpoints found that support tool
// use", vLLM's "auto tool choice requires --enable-auto-tool-choice",
// llama.cpp's "tools param requires --jinja flag" and the like.
func refusesTools(se *llmnet.StatusError) bool {
	switch se.Status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusNotImplemented:
	default:
		return false
	}
	m := strings.ToLower(se.Message)
	return strings.Contains(m, "tool") || strings.Contains(m, "function call")
}

// refusesStreamOptions says whether an error reply is an older server
// refusing stream_options.
func refusesStreamOptions(se *llmnet.StatusError) bool {
	return se.Status >= 400 && se.Status < 500 && strings.Contains(strings.ToLower(se.Message), "stream_options")
}

// errorMessage takes the explanation out of an error body, in the shapes the
// compatible servers use: {"error":{"message":...}}, {"error":"..."} and
// {"message":"..."}.
func errorMessage(b []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	var inner struct {
		Message string `json:"message"`
	}
	var s string
	switch {
	case json.Unmarshal(e.Error, &inner) == nil && inner.Message != "":
		return inner.Message
	case json.Unmarshal(e.Error, &s) == nil && s != "":
		return s
	}
	return e.Message
}

// Warm gets the provider ready for a request that is about to come (the
// wake word was just heard): it resolves the API key and opens the
// connection to the server. It sends no credentials and no content, only a
// HEAD request to the base URL, at most once in warmEvery, and never fails.
func (p *Provider) Warm(ctx context.Context) {
	if _, err := p.key.Get(ctx); err != nil {
		return
	}
	p.mu.Lock()
	if time.Since(p.warmedAt) < warmEvery {
		p.mu.Unlock()
		return
	}
	p.warmedAt = time.Now()
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, p.o.URL, nil)
	if err != nil {
		return
	}
	if resp, err := p.client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
}

// Wire types of the Chat Completions API.
type (
	chatRequest struct {
		Model               string         `json:"model"`
		Messages            []chatMessage  `json:"messages"`
		Tools               []chatTool     `json:"tools,omitempty"`
		Stream              bool           `json:"stream"`
		StreamOptions       *streamOptions `json:"stream_options,omitempty"`
		MaxTokens           int            `json:"max_tokens,omitempty"`
		MaxCompletionTokens int            `json:"max_completion_tokens,omitempty"`
		ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
	}
	streamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	}
	chatMessage struct {
		Role       string         `json:"role"`
		Content    string         `json:"content"`
		ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
		ToolCallID string         `json:"tool_call_id,omitempty"`
	}
	chatToolCall struct {
		ID       string       `json:"id"`
		Type     string       `json:"type"`
		Function chatFunction `json:"function"`
	}
	chatFunction struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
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

// emptySchema is the parameters of a tool without a schema.
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// reasoningModels are OpenAI's model families that take reasoning_effort.
// With no effort configured they are sent low, as Claude is (ADR-0051): the
// default (medium) delays the first spoken word by seconds.
var reasoningModels = []string{"gpt-5", "o1", "o3", "o4"}

// effortFor is the reasoning_effort to send for model, or "".
func (p *Provider) effortFor(model string) string {
	switch e := strings.ToLower(strings.TrimSpace(p.o.Effort)); e {
	case "low", "medium", "high":
		return e
	case "xhigh", "max":
		return "high"
	case "":
		if !p.maxCompletion || strings.Contains(model, "-chat") {
			return ""
		}
		for _, f := range reasoningModels {
			if model == f || strings.HasPrefix(model, f+"-") {
				return "low"
			}
		}
	}
	return ""
}

// body is the request body. Without tools, the conversation's tool calls and
// results are left out too, since a server that cannot take tools refuses
// them as well.
func (p *Provider) body(req llm.Request, model string, tools, usage bool) ([]byte, error) {
	max := req.MaxTokens
	if max <= 0 {
		max = defaultMaxTokens
	}
	cr := chatRequest{Model: model, Stream: true, ReasoningEffort: p.effortFor(model)}
	if p.maxCompletion {
		cr.MaxCompletionTokens = max
	} else {
		cr.MaxTokens = max
	}
	if usage {
		cr.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	if req.System != "" {
		cr.Messages = append(cr.Messages, chatMessage{Role: "system", Content: req.System})
	}
	if tools {
		for _, t := range req.Tools {
			schema := t.Schema
			if len(schema) == 0 {
				schema = emptySchema
			} else if !json.Valid(schema) {
				return nil, fmt.Errorf("%s: tool %s: bad schema", p.o.Name, t.Name)
			}
			cr.Tools = append(cr.Tools, chatTool{Type: "function", Function: chatToolDef{Name: t.Name, Description: t.Description, Parameters: schema}})
		}
	}
	for _, m := range req.Messages {
		switch m.Role {
		case llm.User:
			cr.Messages = append(cr.Messages, chatMessage{Role: "user", Content: m.Text})
		case llm.Assistant:
			cm := chatMessage{Role: "assistant", Content: m.Text}
			if tools {
				for _, c := range m.ToolCalls {
					args := string(c.Args)
					if args == "" {
						args = "{}"
					}
					cm.ToolCalls = append(cm.ToolCalls, chatToolCall{ID: c.ID, Type: "function", Function: chatFunction{Name: c.Name, Arguments: args}})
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
			cr.Messages = append(cr.Messages, chatMessage{Role: "tool", Content: text, ToolCallID: m.ToolCallID})
		default:
			return nil, fmt.Errorf("%s: unknown role %q", p.o.Name, m.Role)
		}
	}
	b, err := json.Marshal(cr)
	if err != nil {
		return nil, fmt.Errorf("%s: request: %w", p.o.Name, err)
	}
	return b, nil
}

// chunk is one streamed event.
type chunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type toolBlock struct {
	id, name string
	args     strings.Builder
}

// stream reads the server-sent events of one reply.
type stream struct {
	body    io.ReadCloser
	lines   *llmnet.Lines
	cancel  context.CancelFunc
	ctx     context.Context
	name    string
	key     string // removed from a server's error text
	timeout time.Duration
	think   llmnet.ThinkFilter
	err     error // the first failure, returned from then on

	calls    map[int]*toolBlock // by the index the server gives
	order    []*toolBlock       // in the order they started
	pending  []llm.Event
	usage    llm.Usage
	stop     llm.StopReason
	finished bool // a finish_reason came
	done     bool
	closed   sync.Once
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
			if !s.finished {
				return llm.Event{}, fmt.Errorf("%s: %w", s.name, io.ErrUnexpectedEOF)
			}
			// Some servers end without [DONE].
			s.end()
			continue
		}
		if err != nil {
			return llm.Event{}, s.fail(err)
		}
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			// Blank lines end an event; ":" lines are comments (OpenRouter
			// sends them while it waits); event: and id: lines say nothing
			// this needs.
			continue
		}
		data = bytes.TrimSpace(data)
		if string(data) == "[DONE]" {
			if !s.finished && len(s.order) == 0 && s.stop == "" {
				s.stop = llm.StopEnd
			}
			s.end()
			continue
		}
		if err := s.handle(data); err != nil {
			return llm.Event{}, err
		}
	}
}

// fail is the error for a failed read: the time ran out, the caller
// cancelled, or the connection broke.
func (s *stream) fail(err error) error {
	if errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: no reply within %s: %w", s.name, s.timeout, context.DeadlineExceeded)
	}
	if s.ctx.Err() != nil {
		return fmt.Errorf("%s: %w", s.name, s.ctx.Err())
	}
	return fmt.Errorf("%s: %w", s.name, err)
}

func (s *stream) handle(data []byte) error {
	var c chunk
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("%s: bad event: %w", s.name, err)
	}
	if len(c.Error) > 0 && string(c.Error) != "null" {
		return fmt.Errorf("%s: %s", s.name, llmnet.Clean(errorMessage(append(append([]byte(`{"error":`), c.Error...), '}')), s.key))
	}
	if u := c.Usage; u != nil {
		cached := 0
		if u.PromptTokensDetails != nil {
			cached = u.PromptTokensDetails.CachedTokens
		}
		s.usage = llm.Usage{InputTokens: u.PromptTokens - cached, CacheReadTokens: cached, OutputTokens: u.CompletionTokens}
	}
	for _, ch := range c.Choices {
		if t := s.think.Feed(ch.Delta.Content); t != "" {
			s.pending = append(s.pending, llm.Event{Kind: llm.TextDelta, Text: t})
		}
		for _, tc := range ch.Delta.ToolCalls {
			s.toolDelta(tc.Index, tc.ID, tc.Function.Name, tc.Function.Arguments)
		}
		if fr := ch.FinishReason; fr != nil && *fr != "" {
			s.finish(*fr)
		}
	}
	return nil
}

// toolDelta adds one piece of a tool call. Calls are told apart by their
// index; a server that sends no index sends each call whole, with its id.
func (s *stream) toolDelta(index *int, id, name, args string) {
	i := len(s.order)
	if index != nil {
		i = *index
	} else if id == "" && len(s.order) > 0 {
		i = len(s.order) - 1 // a continuation without an index
	}
	b := s.calls[i]
	if b == nil || (id != "" && b.id != "" && id != b.id) {
		b = &toolBlock{id: id}
		s.calls[i] = b
		s.order = append(s.order, b)
	}
	if b.id == "" {
		b.id = id
	}
	if name != "" && b.name == "" {
		b.name = name
	}
	b.args.WriteString(args)
}

// finish records the finish reason and sends the assembled tool calls.
func (s *stream) finish(reason string) {
	if s.finished {
		return
	}
	s.finished = true
	switch reason {
	case "tool_calls", "function_call":
		s.stop = llm.StopToolUse
	case "length":
		s.stop = llm.StopMaxTokens
	default:
		s.stop = llm.StopEnd
	}
	s.flushCalls()
}

func (s *stream) flushCalls() {
	for n, b := range s.order {
		if b.name == "" {
			continue
		}
		id := b.id
		if id == "" {
			id = "call_" + strconv.Itoa(n)
		}
		s.pending = append(s.pending, llm.Event{Kind: llm.ToolCallEvent, ToolCall: llm.ToolCall{ID: id, Name: b.name, Args: args(b.args.String())}})
		// Some servers say "stop" after a tool call.
		if s.stop == llm.StopEnd {
			s.stop = llm.StopToolUse
		}
	}
	s.order, s.calls = nil, map[int]*toolBlock{}
}

// args is a tool call's arguments as a JSON object: "{}" when there are
// none, or when a small model wrote something that is not JSON, so the tool
// reports what is missing instead of the reply failing.
func args(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" || !json.Valid([]byte(s)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}

// end queues the Done event.
func (s *stream) end() {
	if t := s.think.Flush(); t != "" {
		s.pending = append(s.pending, llm.Event{Kind: llm.TextDelta, Text: t})
	}
	s.flushCalls()
	if s.stop == "" {
		s.stop = llm.StopEnd
	}
	s.done = true
	s.pending = append(s.pending, llm.Event{Kind: llm.Done, Stop: s.stop, Usage: s.usage})
}

func (s *stream) Close() error {
	var err error
	s.closed.Do(func() {
		s.cancel()
		err = s.body.Close()
	})
	return err
}
