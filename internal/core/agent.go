package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// ErrNeedsConfirmation is returned by DefaultGate for tools that need the
// user's confirmation, which it cannot ask for.
var ErrNeedsConfirmation = errors.New("needs confirmation, which is not available")

// Gate is the permission gate (design §29). Check returns nil to let a tool
// call run, or an error the AI is told about. untrusted is true once
// untrusted content has entered the current task's context.
type Gate interface {
	Check(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) error
}

// Decider is a Gate that also says how it decided, for the action log:
// "auto", "click", "voice", "policy" or "timeout" (permissions.Decision.How).
// permissions.Gate implements it. For a Gate that does not, an allowed call
// is recorded as "auto" and a refused one as "policy".
type Decider interface {
	Gate
	Decide(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) (how string, err error)
}

// How a gate decided, for gates that are not Deciders.
const (
	howAuto   = "auto"
	howPolicy = "policy"
)

// DefaultGate is the gate the pipeline uses when Deps.Gate is nil: the
// default policy (design §29) with nobody to ask. It runs Read and Act tools
// and refuses Destructive and Outward ones, which need confirmation; once
// untrusted content is in the task it refuses Act ones too (ADR-0047). The
// daemon uses permissions.Gate instead, which reads the policy from config
// and asks a Confirmer (ADR-0038).
type DefaultGate struct{}

// Check implements Gate.
func (g DefaultGate) Check(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) error {
	_, err := g.Decide(ctx, spec, args, untrusted)
	return err
}

// Decide implements Decider.
func (DefaultGate) Decide(_ context.Context, spec plugins.ToolSpec, _ json.RawMessage, untrusted bool) (string, error) {
	switch spec.Permission {
	case plugins.Read:
		if spec.AlwaysConfirm {
			return howPolicy, fmt.Errorf("%s must be confirmed: %w", spec.Name, ErrNeedsConfirmation)
		}
		if spec.Drives && untrusted {
			return howPolicy, fmt.Errorf("%s drives the screen and untrusted content is in this task: %w", spec.Name, ErrNeedsConfirmation)
		}
		return howAuto, nil
	case plugins.Act:
		if spec.AlwaysConfirm {
			return howPolicy, fmt.Errorf("%s must be confirmed: %w", spec.Name, ErrNeedsConfirmation)
		}
		if untrusted {
			return howPolicy, fmt.Errorf("%s is an act action and untrusted content is in this task: %w", spec.Name, ErrNeedsConfirmation)
		}
		return howAuto, nil
	case plugins.Destructive, plugins.Outward:
		return howPolicy, fmt.Errorf("%s is a %s action: %w", spec.Name, spec.Permission, ErrNeedsConfirmation)
	}
	return howPolicy, fmt.Errorf("%s has invalid permission %v", spec.Name, spec.Permission)
}

// CallSpecer is a built-in tool whose permission depends on the call: the
// gate is given CallSpec's spec instead of Spec's (run_command, ADR-0076).
// untrusted is whether untrusted content is in the task.
type CallSpecer interface {
	CallSpec(args json.RawMessage, untrusted bool) plugins.ToolSpec
}

// decide runs the gate and says how it decided.
func (p *Pipeline) decide(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) (string, error) {
	// Who is speaking comes first: a voice that may not ask for this is
	// refused before anyone is asked to confirm it (ADR-0077).
	if err := p.voiceAllows(ctx, voiceLevel(spec, untrusted), voiceSensitive(spec)); err != nil {
		return howPolicy, err
	}
	if d, ok := p.d.Gate.(Decider); ok {
		return d.Decide(ctx, spec, args, untrusted)
	}
	if err := p.d.Gate.Check(ctx, spec, args, untrusted); err != nil {
		return howPolicy, err
	}
	return howAuto, nil
}

// StartTaskTool is the name of the built-in tool the AI calls to hand a long
// task to the background worker.
const StartTaskTool = "start_task"

var startTaskDef = llm.ToolDef{
	Name: StartTaskTool,
	Description: "Hand a long task (coding, research, anything that takes more than a few seconds) " +
		"to a background worker. Footman replies at once and reports back when it finishes.",
	Schema: json.RawMessage(`{"type":"object","properties":{` +
		`"prompt":{"type":"string","description":"What to do, in full."},` +
		`"dir":{"type":"string","description":"Project directory to work in, if any."}},` +
		`"required":["prompt"]}`),
}

// converse runs the AI with tools until it replies, hands off a long task, or
// runs out of rounds.
func (p *Pipeline) converse(ctx context.Context, id uint64, text string) (string, error) {
	web, webHow := p.webSearching(ctx)
	toolWeb := false // a plugin's web search tool is offered (ADR-0078)
	if !web {
		for _, t := range p.allTools() {
			if t.Spec().WebSearch {
				toolWeb = true
				break
			}
		}
	}
	system, withSystem := p.systemPrompt(web, toolWeb)
	// The recent exchanges come first (ADR-0052), then this request. Their
	// untrusted content taints this one: open_url on a page from an earlier
	// search needs a confirmation (ADR-0047).
	msgs, untrusted, memGen, remembering := p.recall()
	if stranger(ctx) {
		// A voice that is not the owner's gets a conversation of its own:
		// the owner's recent requests are neither shown to it nor added to
		// (ADR-0077).
		msgs, untrusted, remembering = nil, false, false
	}
	histLen := len(msgs)
	if followUp, _ := ctx.Value(followUpKey{}).(bool); followUp && !remembering && !stranger(ctx) {
		// The answer to a question the AI just asked: the same
		// conversation, and the same untrusted content, if any (ADR-0047).
		if c := p.takeConvo(); c != nil {
			msgs, untrusted = c.msgs, c.untrusted
			histLen = len(msgs)
			withSystem = false
		}
	}
	// The screen-reading tools go only with requests that look like screen
	// work (design §5, ADR-0046 section 9).
	screen := wantsScreenTools(text, msgs)
	tools := map[string]plugins.Tool{}
	var defs []llm.ToolDef
	for _, t := range p.allTools() {
		s := t.Spec()
		if !screen && isScreenTool(s.Name) {
			continue
		}
		if s.WebSearch && web {
			continue // the provider searches itself: one way to search, not two
		}
		tools[s.Name] = t
		defs = append(defs, llm.ToolDef{Name: s.Name, Description: s.Description, Schema: s.Schema})
	}
	if p.d.Worker != nil {
		defs = append(defs, startTaskDef)
	}
	msgs = append(msgs, llm.Message{Role: llm.User, Text: p.userTurn(text, withSystem)})
	ownUntrusted := false // this request brought in untrusted content itself
	for range p.cfg.MaxToolRounds {
		p.setState(id, Thinking)
		s, err := p.d.LLM.Chat(ctx, llm.Request{Model: p.cfg.Model, System: system, Messages: msgs, Tools: defs, WebSearch: web})
		if err != nil {
			return "", fmt.Errorf("ai: %w", err)
		}
		sp := speakerFrom(ctx)
		r, err := collectStreaming(s, sp, func() { markToken(ctx) })
		if err != nil {
			return "", fmt.Errorf("ai: %w", err)
		}
		msgs = append(msgs, r.Message)
		if r.Untrusted {
			// Search results are web content (ADR-0015, ADR-0044): from
			// here on, outward and destructive actions need confirmation,
			// whatever the config says.
			untrusted, ownUntrusted = true, true
		}
		if r.Usage.WebSearches > 0 {
			bus.Publish(p.d.Bus, ToolCalled, ToolRan{Turn: id, Name: WebSearchTool, Result: fmt.Sprintf("%d web searches", r.Usage.WebSearches), Confirmation: webHow})
		}
		if len(r.Message.ToolCalls) == 0 {
			if r.Stop == llm.StopPause {
				continue // a long server-side search paused; send it back to go on
			}
			if sp != nil {
				sp.streamedFinal = true
			}
			if remembering {
				if strings.TrimSpace(r.Message.Text) != "" {
					p.remember(memGen, msgs[histLen:], ownUntrusted)
				}
			} else if endsWithQuestion(r.Message.Text) && !stranger(ctx) {
				p.stashConvo(msgs, untrusted) // the answer continues this conversation
			}
			return r.Message.Text, nil
		}
		if sp != nil {
			sp.Break() // what came before a tool call is its own sentence
		}
		for _, call := range r.Message.ToolCalls {
			if call.Name == StartTaskTool && p.d.Worker != nil {
				if err := p.voiceAllows(ctx, plugins.Act, true); err != nil {
					// Handing work to a worker is not for a voice that
					// is not the owner's (ADR-0077).
					bus.Publish(p.d.Bus, ToolCalled, ToolRan{Turn: id, Name: call.Name, Args: call.Args, Result: "refused: " + err.Error(), IsError: true, Confirmation: howPolicy})
					msgs = append(msgs, llm.Message{Role: llm.ToolResult, ToolCallID: call.ID, Text: "refused: " + err.Error(), IsError: true})
					continue
				}
				return p.startTask(id, call, untrusted)
			}
			p.setState(id, RunningTool)
			res, how := p.runTool(ctx, tools[call.Name], call, untrusted, text)
			untrusted, ownUntrusted = untrusted || res.Untrusted, ownUntrusted || res.Untrusted
			shown := res.Text
			if res.Logged != "" {
				shown = res.Logged // run_command's output never reaches the log (ADR-0076)
			}
			if res.Private {
				shown = privateNote // personal text goes to the AI, never to the log (ADR-0054)
			}
			drives := tools[call.Name] != nil && tools[call.Name].Spec().Drives
			bus.Publish(p.d.Bus, ToolCalled, ToolRan{Turn: id, Name: call.Name, Args: call.Args, Result: shown, IsError: res.IsError, Confirmation: how, Drives: drives})
			msgs = append(msgs, llm.Message{Role: llm.ToolResult, ToolCallID: call.ID, Text: res.Text, IsError: res.IsError})
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	return p.line(LineError, "Sorry, I couldn't finish that."), nil
}

// collectStreaming reads s to the end like llm.Collect, handing each text
// delta to sp (if any) as it arrives so speech starts before the reply ends.
// onFirst is called at the first text.
func collectStreaming(s llm.Stream, sp *speaker, onFirst func()) (llm.Reply, error) {
	defer func() { _ = s.Close() }()
	r := llm.Reply{Message: llm.Message{Role: llm.Assistant}}
	if sp != nil {
		sp.Streaming()
	}
	var text strings.Builder
	for {
		e, err := s.Recv()
		if errors.Is(err, io.EOF) {
			r.Message.Text = text.String()
			return r, nil
		}
		if err != nil {
			return r, err
		}
		switch e.Kind {
		case llm.TextDelta:
			if text.Len() == 0 && e.Text != "" {
				onFirst()
			}
			text.WriteString(e.Text)
			if sp != nil {
				sp.Feed(e.Text)
			}
		case llm.ToolCallEvent:
			r.Message.ToolCalls = append(r.Message.ToolCalls, e.ToolCall)
		case llm.Done:
			r.Stop, r.Usage, r.Untrusted = e.Stop, e.Usage, e.Untrusted
			r.Message.Raw, r.Message.Sources = e.Raw, e.Sources
		}
	}
}

// runTool runs one tool call through the gate and returns its result and how
// the gate decided ("" for an unknown tool). Failures become error results
// the AI can see and recover from. said is this turn's utterance: an open_url
// or open_app of something the owner named in it is not tainted by untrusted
// content elsewhere in the task (ADR-0073).
func (p *Pipeline) runTool(ctx context.Context, t plugins.Tool, call llm.ToolCall, untrusted bool, said string) (plugins.Result, string) {
	if t == nil {
		return plugins.Result{Text: fmt.Sprintf("unknown tool %q", call.Name), IsError: true}, ""
	}
	if untrusted && p.ownedOpen(t, call.Args, said) {
		untrusted = false
	}
	spec := t.Spec()
	if cs, ok := t.(CallSpecer); ok {
		spec = cs.CallSpec(call.Args, untrusted)
	}
	how, err := p.decide(ctx, spec, call.Args, untrusted)
	if err != nil {
		return plugins.Result{Text: "refused: " + err.Error(), IsError: true}, how
	}
	res, err := t.Run(ctx, call.Args)
	if err != nil {
		return plugins.Result{Text: err.Error(), IsError: true, Untrusted: res.Untrusted}, how
	}
	return res, how
}

// startTask hands the AI's start_task call to the worker and ends the turn at
// once; the job reports progress on JobUpdated.
func (p *Pipeline) startTask(turn uint64, call llm.ToolCall, untrusted bool) (string, error) {
	var args struct {
		Prompt string `json:"prompt"`
		Dir    string `json:"dir"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil || args.Prompt == "" {
		return "Sorry, I couldn't work out what that task was.", nil
	}
	id, err := p.StartJob(jobs.Task{Prompt: args.Prompt, Dir: args.Dir, Untrusted: untrusted})
	ev := ToolRan{Turn: turn, Name: call.Name, Args: call.Args, Result: id, Confirmation: howAuto}
	if err != nil {
		ev.Result, ev.IsError = err.Error(), true
	}
	bus.Publish(p.d.Bus, ToolCalled, ev)
	if ue := (*jobs.UnavailableError)(nil); errors.As(err, &ue) {
		// Say why in plain words rather than as a failure (#231).
		return "Sorry, background work isn't available because " + ue.Reason + ".", nil
	}
	if err != nil {
		return "", fmt.Errorf("start job: %w", err)
	}
	return "On it. I'll let you know when it's done.", nil
}

// allTools returns the configured tools plus the built-in fast-path actions
// (open_url, open_app, quick_action), start_dictation when the always-on
// microphone runs, ui_press when the desktop can press keys and, when the
// platform can, the read-only
// system_status, unless a configured tool already uses the name.
func (p *Pipeline) allTools() []plugins.Tool {
	all := append([]plugins.Tool(nil), p.d.Tools...)
	have := map[string]bool{}
	for _, t := range all {
		have[t.Spec().Name] = true
	}
	builtin := []plugins.Tool{openURLTool{p}, openAppTool{p}, quickActionTool{p}}
	if p.d.Platform.Clipboard() != nil {
		builtin = append(builtin, copyTool{p})
	}
	if p.commandsOn() {
		builtin = append(builtin, runCommandTool{p})
	}
	if p.d.Wake != nil {
		// A dictation session needs the always-on microphone (ADR-0045).
		builtin = append(builtin, startDictationTool{p})
	}
	if _, ok := p.d.Platform.Input().(platform.InputKeys); ok {
		builtin = append(builtin, uiPressTool{p})
	}
	if _, ok := p.d.Platform.(platform.Accessibility); ok {
		builtin = append(builtin, textEditTools(p)...)
		builtin = append(builtin, uiClickTool{p})
		builtin = append(builtin, screenTools(p)...)
	}
	builtin = append(builtin, windowTools(p)...)
	if _, ok := p.d.Platform.Input().(platform.InputKeys); ok {
		builtin = append(builtin, uiScrollTool{p})
	}
	builtin = append(builtin, filesTools(p)...)
	if _, ok := p.d.Platform.(platform.SystemInfo); ok {
		builtin = append(builtin, systemStatusTool{p})
	}
	if p.notificationsOn() {
		builtin = append(builtin, listNotificationsTool{p})
	}
	if p.readingAI() {
		builtin = append(builtin, readSelectionTool{p})
	}
	for _, t := range builtin {
		if !have[t.Spec().Name] {
			all = append(all, t)
		}
	}
	return all
}

// MaxOpenURLs is how many pages one open_url call may open.
const MaxOpenURLs = 5

// openURLTool and openAppTool expose the fast-path "open" action to the AI.
type openURLTool struct{ p *Pipeline }

func (openURLTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name: "open_url",
		Description: "Open a web page in the user's default browser, for example when they say \"open YouTube\". " +
			"To open several pages (such as the links from an earlier answer), pass urls with up to 5 addresses in one call, so the user confirms once.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"url":{"type":"string","description":"Full URL, such as https://www.youtube.com."},` +
			`"urls":{"type":"array","maxItems":5,"items":{"type":"string"},"description":"Several full URLs to open together, instead of url."}}}`),
		Permission: plugins.Act,
	}
}

func (t openURLTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		URL  string   `json:"url"`
		URLs []string `json:"urls"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return plugins.Result{Text: "url or urls is required", IsError: true}, nil
	}
	list := a.URLs
	if a.URL != "" {
		list = append([]string{a.URL}, list...)
	}
	if len(list) == 0 {
		return plugins.Result{Text: "url or urls is required", IsError: true}, nil
	}
	if len(list) > MaxOpenURLs {
		return plugins.Result{Text: fmt.Sprintf("at most %d pages at once", MaxOpenURLs), IsError: true}, nil
	}
	// Check them all before opening any, so a bad one opens nothing.
	urls := make([]string, 0, len(list))
	for _, raw := range list {
		u, ok := asURL(strings.TrimSpace(raw))
		if !ok {
			return plugins.Result{Text: "not a valid URL: " + raw, IsError: true}, nil
		}
		urls = append(urls, u)
	}
	for i, u := range urls {
		if err := t.p.d.Platform.Launcher().OpenURL(ctx, u); err != nil {
			return plugins.Result{}, fmt.Errorf("open %s (%d of %d opened): %w", u, i, len(urls), err)
		}
	}
	return plugins.Result{Text: "opened " + strings.Join(urls, ", ")}, nil
}

type openAppTool struct{ p *Pipeline }

func (openAppTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name:        "open_app",
		Description: "Start an application by name.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"app":{"type":"string","description":"Application name or desktop ID."}},"required":["app"]}`),
		Permission: plugins.Act,
	}
}

func (t openAppTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		App string `json:"app"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.App == "" {
		return plugins.Result{Text: "app is required", IsError: true}, nil
	}
	if err := t.p.d.Platform.Launcher().OpenApp(ctx, a.App); err != nil {
		return plugins.Result{}, err
	}
	return plugins.Result{Text: "started " + a.App}, nil
}

// quickActionTool exposes the volume and media fast-path rules to the AI, for
// commands the fast path didn't recognize as said ("turn it down a bit").
type quickActionTool struct{ p *Pipeline }

func (quickActionTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name: "quick_action",
		Description: "Change the volume or control music and video playback. Pass one of: " +
			"\"volume up\", \"volume down\", \"mute\", \"unmute\", \"set volume to N percent\", " +
			"\"play\", \"pause\", \"next\", \"previous\".",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"action":{"type":"string","description":"The action, such as \"volume down\" or \"pause\"."}},"required":["action"]}`),
		Permission: plugins.Act,
	}
}

func (t quickActionTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.Action == "" {
		return plugins.Result{Text: "action is required", IsError: true}, nil
	}
	for _, rule := range []FastRule{VolumeRule(), MediaRule()} {
		if run, ok := rule.Match(a.Action); ok {
			reply, err := run(ctx, t.p)
			if err != nil {
				return plugins.Result{}, err
			}
			return plugins.Result{Text: reply}, nil
		}
	}
	return plugins.Result{Text: "unknown action: " + a.Action, IsError: true}, nil
}
