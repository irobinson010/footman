package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The footman/* extension methods this core can offer (ADR-0058). A plugin
// sees in `initialize` only those the core has wired up and the plugin may
// use.
const (
	MethodConfirm = "footman/confirm"
	MethodNotify  = "footman/notify"
	MethodJob     = "footman/job"
	MethodEvents  = "footman/events.subscribe"
	// The three of ADR-0087, each offered only to a plugin whose manifest
	// asks for it.
	MethodNotifications = "footman/notifications.list"
	MethodOpenURL       = "footman/open_url"
	MethodSecretsSet    = "footman/secrets.set"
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
	// listPerMinute caps footman/notifications.list from one plugin.
	listPerMinute = 30
	// maxListed is the most notifications one list returns.
	maxListed = 50
	// opensPerMinute caps footman/open_url from one plugin.
	opensPerMinute = 2
	// secretsPerMinute caps footman/secrets.set from one plugin.
	secretsPerMinute = 6
	// maxSecretBytes is the longest value footman/secrets.set accepts (a
	// refresh token is a few kilobytes at most).
	maxSecretBytes = 16 << 10
	// maxURLBytes is the longest address footman/open_url accepts.
	maxURLBytes = 4096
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
	if cfg.Notifications != nil && len(p.man.Permissions.Notifications) > 0 {
		out = append(out, MethodNotifications)
	}
	if cfg.OpenURL != nil && len(p.man.Permissions.OpenURLs) > 0 {
		out = append(out, MethodOpenURL)
	}
	if cfg.SetSecret != nil && len(p.man.PluginKeptKeys()) > 0 {
		out = append(out, MethodSecretsSet)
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
	list    ratelimit
	open    ratelimit
	secret  ratelimit
	// asking is true while a confirmation of this plugin waits.
	asking   sync.Mutex
	isAsking bool
}

func newLimits() *limits {
	return &limits{
		notice:  ratelimit{n: noticePerMinute, window: time.Minute},
		speech:  ratelimit{n: 1, window: speechEvery},
		confirm: ratelimit{n: confirmPerMinute, window: time.Minute},
		list:    ratelimit{n: listPerMinute, window: time.Minute},
		open:    ratelimit{n: opensPerMinute, window: time.Minute},
		secret:  ratelimit{n: secretsPerMinute, window: time.Minute},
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

// NotificationQuery is a plugin's footman/notifications.list, after the host
// has checked it against the manifest (ADR-0087).
type NotificationQuery struct {
	// Plugin is the plugin's id.
	Plugin string
	// Sources are the inbox sources to list, each one the manifest's
	// [permissions].notifications names. Never empty.
	Sources []string
	// UnreadOnly keeps only messages not read yet.
	UnreadOnly bool
	// Limit is at most this many, newest first (1 to 50).
	Limit int
	// MarkRead marks the listed messages read, as when Footman reads them
	// aloud, so "what did I miss" does not offer them again.
	MarkRead bool
}

// InboxMessage is one notification handed to a plugin. Every text in it was
// written by someone else: it is untrusted (ADR-0015).
type InboxMessage struct {
	ID     uint64    `json:"id"`
	Source string    `json:"source"`
	App    string    `json:"app"`
	Sender string    `json:"sender"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	Read   bool      `json:"read"`
}

// handleNotifications answers footman/notifications.list: the inbox's
// messages from the sources the plugin's manifest names, and nothing else.
func (p *Plugin) handleNotifications(params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	allowed := p.man.Permissions.Notifications
	if cfg.Notifications == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodNotifications}
	}
	if len(allowed) == 0 {
		return nil, &rpcError{Code: codeForbidden, Message: `the plugin's footman.toml does not name any [permissions].notifications sources`}
	}
	var in struct {
		Source     string `json:"source"`
		UnreadOnly bool   `json:"unread_only"`
		Limit      int    `json:"limit"`
		MarkRead   bool   `json:"mark_read"`
	}
	if len(params) > 0 && string(params) != "null" && json.Unmarshal(params, &in) != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/notifications.list takes {"source", "unread_only", "limit", "mark_read"}`}
	}
	sources := allowed
	if src := strings.TrimSpace(in.Source); src != "" {
		i := slices.IndexFunc(allowed, func(a string) bool { return strings.EqualFold(a, src) })
		if i < 0 {
			return nil, &rpcError{Code: codeForbidden, Message: fmt.Sprintf("the plugin may read only these sources: %s", strings.Join(allowed, ", "))}
		}
		sources = []string{allowed[i]}
	}
	if !p.lim.list.allow(p.h.now()) {
		return nil, &rpcError{Code: codeForbidden, Message: "too many notification lists; try again in a minute"}
	}
	limit := in.Limit
	if limit <= 0 || limit > maxListed {
		limit = maxListed
	}
	msgs, on := cfg.Notifications(NotificationQuery{
		Plugin: p.ID(), Sources: slices.Clone(sources), UnreadOnly: in.UnreadOnly, Limit: limit, MarkRead: in.MarkRead,
	})
	if len(msgs) > limit {
		msgs = msgs[:limit]
	}
	if msgs == nil {
		msgs = []InboxMessage{}
	}
	// Counts only: the journal never gets what a message says (ADR-0054).
	p.logf("listed %d notification(s)", len(msgs))
	return map[string]any{"enabled": on, "messages": msgs}, nil
}

// actCall marks one of the plugin's own tool calls at Act or above as
// running; footman/open_url is answered only while one is (ADR-0087). The
// returned function ends it.
func (p *Plugin) actCall() func() {
	p.acting.Add(1)
	return func() { p.acting.Add(-1) }
}

// handleOpenURL answers footman/open_url: an https address on a host the
// manifest names, opened by the core in the owner's browser, only while one
// of the plugin's tools that passed the permission gate at Act or above is
// running. A plugin in the background cannot open pages on its own.
func (p *Plugin) handleOpenURL(ctx context.Context, params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	hosts := p.man.Permissions.OpenURLs
	if cfg.OpenURL == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodOpenURL}
	}
	if len(hosts) == 0 {
		return nil, &rpcError{Code: codeForbidden, Message: `the plugin's footman.toml does not name any [permissions].open_urls hosts`}
	}
	var in struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(params, &in) != nil || strings.TrimSpace(in.URL) == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/open_url needs {"url": "https://..."}`}
	}
	u, err := checkOpenURL(strings.TrimSpace(in.URL), hosts)
	if err != nil {
		return nil, &rpcError{Code: codeForbidden, Message: err.Error()}
	}
	if p.acting.Load() <= 0 {
		return nil, &rpcError{Code: codeForbidden, Message: "a page can be opened only during one of the plugin's own tool calls that changes things"}
	}
	if !p.lim.open.allow(p.h.now()) {
		return nil, &rpcError{Code: codeForbidden, Message: "too many pages opened; try again in a minute"}
	}
	if err := cfg.OpenURL(ctx, p.ID(), u.String()); err != nil {
		p.logf("could not open a page on %s: %v", u.Hostname(), err)
		return map[string]any{"opened": false}, nil
	}
	// The host only: an address can carry a meeting's id or a token.
	p.logf("opened a page on %s", u.Hostname())
	return map[string]any{"opened": true}, nil
}

// checkOpenURL accepts an https address with no user name or password, on
// one of hosts or a subdomain of one.
func checkOpenURL(raw string, hosts []string) (*url.URL, error) {
	if len(raw) > maxURLBytes || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return nil, errors.New("not an address the plugin may open")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" {
		return nil, errors.New("only an https address can be opened")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if u.Port() != "" && u.Port() != "443" {
		return nil, errors.New("only an https address on the usual port can be opened")
	}
	for _, h := range hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return u, nil
		}
	}
	return nil, fmt.Errorf("the plugin may open only pages on %s", strings.Join(hosts, ", "))
}

// handleSecretsSet answers footman/secrets.set: the plugin stores a new
// value for one of its own secrets that nobody is asked for (a sign-in's
// refresh token). The core writes it to the keychain under the plugin's own
// name; the plugin can never name another plugin's secret or Footman's.
func (p *Plugin) handleSecretsSet(ctx context.Context, params json.RawMessage) (any, error) {
	cfg := &p.h.cfg
	keys := p.man.PluginKeptKeys()
	if cfg.SetSecret == nil {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + MethodSecretsSet}
	}
	if len(keys) == 0 {
		return nil, &rpcError{Code: codeForbidden, Message: `the plugin's footman.toml has no secret of its own to keep (a type = "secret" key nobody is asked for)`}
	}
	var in struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if json.Unmarshal(params, &in) != nil || in.Key == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: `footman/secrets.set needs {"key": "...", "value": "..."}`}
	}
	if !slices.Contains(keys, in.Key) {
		return nil, &rpcError{Code: codeForbidden, Message: fmt.Sprintf("the plugin may set only its own secrets: %s", strings.Join(keys, ", "))}
	}
	if in.Value == "" || len(in.Value) > maxSecretBytes || !utf8.ValidString(in.Value) ||
		strings.ContainsFunc(in.Value, unicode.IsControl) {
		return nil, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("the value must be 1 to %d bytes of text with no control characters", maxSecretBytes)}
	}
	if !p.lim.secret.allow(p.h.now()) {
		return nil, &rpcError{Code: codeForbidden, Message: "too many secrets stored; try again in a minute"}
	}
	if err := cfg.SetSecret(ctx, p.ID(), in.Key, in.Value); err != nil {
		p.logf("could not store its %s: %v", in.Key, err)
		return nil, &rpcError{Code: codeForbidden, Message: "the keychain did not take it"}
	}
	// A restart of the process in this run gets the new value too.
	p.setEnv(manifest.EnvName(in.Key), in.Value)
	p.logf("stored its %s in the keychain", in.Key)
	return map[string]any{"stored": true}, nil
}
