package host

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The footman/* extension methods this core can offer (ADR-0058). A plugin
// sees in `initialize` only those the core has wired up and the plugin may
// use.
const (
	MethodConfirm = "footman/confirm"
	MethodNotify  = "footman/notify"
	MethodJob     = "footman/job"
	MethodEvents  = "footman/events.subscribe"
	// EventMethod is the notification the core sends a subscribed plugin.
	EventMethod = "footman/event"
)

// codeForbidden is the JSON-RPC error for an extension the plugin may not use
// or has used too often.
const codeForbidden = -32001

// codeInvalidParams is the JSON-RPC error for bad parameters.
const codeInvalidParams = -32602

// Limits on what a plugin may put in front of the user.
const (
	maxNoticeRunes   = 240
	maxQuestionRunes = 300
	maxDetailRunes   = 2000
	// noticePerMinute caps notifications from one plugin.
	noticePerMinute = 6
	// speechEvery is the least time between spoken lines from one plugin.
	speechEvery = 30 * time.Second
	// confirmPerMinute caps confirmation requests from one plugin.
	confirmPerMinute = 4
)

// ConfirmRequest is a plugin's question to the user, asked mid-task.
type ConfirmRequest struct {
	// Plugin is the plugin's id and Name its display name.
	Plugin, Name string
	// Question is the short yes/no question, as the plugin worded it.
	Question string
	// Detail is the full text the click prompt shows, if any.
	Detail string
	// ClickOnly: only a click answers it, never a spoken yes.
	ClickOnly bool
}

// Notice is a plugin's `footman/notify`.
type Notice struct {
	Plugin, Name string
	// Title is the plugin's own title, if it gave one.
	Title string
	Text  string
	// Speak asks for a spoken line. The core speaks it only when nothing else
	// is going on and the user wants announcements; otherwise the notice is
	// shown.
	Speak bool
}

// EventSource is what `footman/events.subscribe` reads from. The daemon wires
// it to the event bus; it offers only the few events in Names, none of which
// carry what the user said or what a message says.
type EventSource interface {
	// Names lists the event names a plugin may subscribe to.
	Names() []string
	// Subscribe calls send for each event named name, until the returned
	// function is called. send must not block for long.
	Subscribe(name string, send func(data json.RawMessage)) (cancel func())
}

// extensions lists the methods announced to this plugin in initialize.
func (p *Plugin) extensions() []string {
	cfg := &p.h.cfg
	var out []string
	if cfg.Confirm != nil {
		out = append(out, MethodConfirm)
	}
	if cfg.Announce != nil {
		out = append(out, MethodNotify)
	}
	if cfg.Events != nil && p.man.Permissions.Events {
		out = append(out, MethodEvents)
	}
	// footman/job is not offered: the job manager runs AI worker tasks, not
	// plugin tool calls (ADR-0058).
	return out
}

// ratelimit allows n events per window.
type ratelimit struct {
	mu     sync.Mutex
	n      int
	window time.Duration
	times  []time.Time
}

func (r *ratelimit) allow(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := r.times[:0]
	for _, t := range r.times {
		if now.Sub(t) < r.window {
			keep = append(keep, t)
		}
	}
	r.times = keep
	if len(r.times) >= r.n {
		return false
	}
	r.times = append(r.times, now)
	return true
}

// limits are one plugin's extension budgets.
type limits struct {
	notice  ratelimit
	speech  ratelimit
	confirm ratelimit
	// asking is true while a confirmation of this plugin waits.
	asking   sync.Mutex
	isAsking bool
}

func newLimits() *limits {
	return &limits{
		notice:  ratelimit{n: noticePerMinute, window: time.Minute},
		speech:  ratelimit{n: 1, window: speechEvery},
		confirm: ratelimit{n: confirmPerMinute, window: time.Minute},
	}
}

// tidy makes plugin text safe to show or speak: one line, no control
// characters, cut to max runes.
func tidy(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsControl(r), r == utf8.RuneError:
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if r := []rune(out); len(r) > max {
		out = string(r[:max]) + "..."
	}
	return out
}

// tidyBlock is tidy for text that may have several lines (a confirmation's
// detail).
func tidyBlock(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) && r != utf8.RuneError {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if r := []rune(out); len(r) > max {
		out = string(r[:max]) + "..."
	}
	return out
}

// handleConfirm answers footman/confirm: the question goes to the user
// through the core's confirmation broker (a click, or a spoken yes unless
// destructive), and the plugin gets the answer.
func (p *Plugin) handleConfirm(params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	if cfg.Confirm == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodConfirm}
	}
	var in struct {
		Question    string `json:"question"`
		Detail      string `json:"detail"`
		Destructive bool   `json:"destructive"`
	}
	if json.Unmarshal(params, &in) != nil || strings.TrimSpace(in.Question) == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/confirm needs {"question": "..."}`}
	}
	if !p.lim.confirm.allow(p.h.now()) {
		return nil, &rpcError{Code: codeForbidden, Message: "too many confirmations; try again in a minute"}
	}
	p.lim.asking.Lock()
	if p.lim.isAsking {
		p.lim.asking.Unlock()
		return nil, &rpcError{Code: codeForbidden, Message: "a confirmation from this plugin is already waiting"}
	}
	p.lim.isAsking = true
	p.lim.asking.Unlock()
	defer func() {
		p.lim.asking.Lock()
		p.lim.isAsking = false
		p.lim.asking.Unlock()
	}()
	allowed, err := cfg.Confirm(p.ctx, ConfirmRequest{
		Plugin: p.ID(), Name: p.man.Plugin.Name,
		Question:  tidy(in.Question, maxQuestionRunes),
		Detail:    tidyBlock(in.Detail, maxDetailRunes),
		ClickOnly: in.Destructive,
	})
	if err != nil {
		p.logf("confirmation not answered: %v", err)
		// Not asked, or not answered: the plugin must treat it as a no.
		return map[string]any{"allowed": false}, nil
	}
	return map[string]any{"allowed": allowed}, nil
}

// handleNotify answers footman/notify (a notification when the plugin sent
// no id, a request otherwise). A spoken line is rate-limited so a plugin
// cannot fill the room with speech: past the limit the notice is shown
// instead, and past the notification limit it is dropped.
func (p *Plugin) handleNotify(params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	if cfg.Announce == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodNotify}
	}
	var in struct {
		Text  string `json:"text"`
		Title string `json:"title"`
		Speak bool   `json:"speak"`
	}
	if json.Unmarshal(params, &in) != nil || tidy(in.Text, maxNoticeRunes) == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/notify needs {"text": "..."}`}
	}
	now := p.h.now()
	if !p.lim.notice.allow(now) {
		p.logf("dropped a notice: more than %d a minute", noticePerMinute)
		return nil, &rpcError{Code: codeForbidden, Message: "too many notices; slow down"}
	}
	speak := in.Speak
	if speak && !p.lim.speech.allow(now) {
		speak = false
	}
	cfg.Announce(Notice{
		Plugin: p.ID(), Name: p.man.Plugin.Name,
		Title: tidy(in.Title, 60), Text: tidy(in.Text, maxNoticeRunes), Speak: speak,
	})
	return map[string]any{"shown": true, "spoken": speak}, nil
}

// handleEvents answers footman/events.subscribe. It needs the `events`
// permission in the manifest, which the user approved at install.
func (p *Plugin) handleEvents(pr *proc, params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	if cfg.Events == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodEvents}
	}
	if !p.man.Permissions.Events {
		return nil, &rpcError{Code: codeForbidden, Message: `the plugin's footman.toml does not ask for the "events" permission`}
	}
	var in struct {
		Events []string `json:"events"`
	}
	if json.Unmarshal(params, &in) != nil || len(in.Events) == 0 {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/events.subscribe needs {"events": ["name", ...]}`}
	}
	known := map[string]bool{}
	for _, n := range cfg.Events.Names() {
		known[n] = true
	}
	for _, n := range in.Events {
		if !known[n] {
			return nil, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("unknown event %q (known: %s)", n, strings.Join(sortedNames(known), ", "))}
		}
	}
	for _, name := range in.Events {
		pr.subscribe(name, cfg.Events.Subscribe(name, func(data json.RawMessage) {
			_ = pr.c.notifyPlugin(EventMethod, map[string]any{"event": name, "data": data})
		}))
	}
	return map[string]any{"subscribed": in.Events}, nil
}

func sortedNames(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// subscribe records an event subscription of this process; stopSubs ends
// them all when the process ends.
func (pr *proc) subscribe(name string, cancel func()) {
	pr.subMu.Lock()
	defer pr.subMu.Unlock()
	if old := pr.subs[name]; old != nil {
		old()
	}
	if pr.subs == nil {
		pr.subs = map[string]func(){}
	}
	pr.subs[name] = cancel
}

func (pr *proc) stopSubs() {
	pr.subMu.Lock()
	subs := pr.subs
	pr.subs = nil
	pr.subMu.Unlock()
	for _, c := range subs {
		c()
	}
}

// now is Config.Now or the clock.
func (h *Host) now() time.Time {
	if h.cfg.Now != nil {
		return h.cfg.Now()
	}
	return time.Now()
}
