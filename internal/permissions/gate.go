package permissions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins"
)

// Policies, the values of permissions.read|act|destructive|outward.
const (
	PolicyAuto    = "auto"
	PolicyConfirm = "confirm"
	PolicyDeny    = "deny"
)

// DefaultTimeout is how long the gate waits for an answer to a confirmation
// when Gate.Timeout is zero.
const DefaultTimeout = 2 * time.Minute

// Errors the gate refuses a call with. The AI is told the full message, so
// it can explain to the user why nothing happened.
var (
	// ErrDenied: the policy for the level is deny.
	ErrDenied = errors.New("not allowed by the permission settings")
	// ErrNoConfirmer: the call needs confirmation and there is no way to
	// ask for it.
	ErrNoConfirmer = errors.New("needs the user's confirmation, which can't be asked for right now")
	// ErrRefused: the user said no.
	ErrRefused = errors.New("the user refused it")
	// ErrTimeout: nobody answered the confirmation in time.
	ErrTimeout = errors.New("nobody confirmed it in time")
)

// Gate is the permission gate (design §14, §29, ADR-0038). It satisfies
// core.Gate and core.Decider. Set its fields before first use; a Gate is then
// safe for concurrent use.
type Gate struct {
	// Config returns the current config. The policy is read from it on
	// every call, so changes apply at once. Nil means the defaults.
	Config func() *config.Config
	// Confirmer asks the user. Nil means calls that need confirmation are
	// refused.
	Confirmer Confirmer
	// Timeout caps how long a confirmation may take (default
	// DefaultTimeout).
	Timeout time.Duration

	seq atomic.Uint64
}

// Check implements core.Gate.
func (g *Gate) Check(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) error {
	_, err := g.Decide(ctx, spec, args, untrusted)
	return err
}

// Decide decides whether a call may run and says how: HowAuto when the
// policy allows it, HowPolicy when the policy (or a missing confirmer)
// refuses it, HowTimeout when nobody answered, or the Confirmer's own How.
// A nil error means the call may run.
func (g *Gate) Decide(ctx context.Context, spec plugins.ToolSpec, args json.RawMessage, untrusted bool) (string, error) {
	if !spec.Permission.Valid() {
		return HowPolicy, fmt.Errorf("%s has invalid permission %v", spec.Name, spec.Permission)
	}
	cfg := g.config()
	if untrusted && trustedOpen(spec, cfg) {
		// permissions.trusted_opens (ADR-0073): the owner chose to let the
		// AI open links and apps on the act policy whatever is in the task.
		untrusted = false
	}
	if !untrusted && tightensSetting(spec, args, cfg) {
		// Tightening by voice is never stopped by the policy (#98). Not
		// once untrusted content is in the task: a web page must not be
		// able to make the AI silently lock the owner out (deny every
		// action, raise speaker.threshold, empty commands.allow).
		return HowAuto, nil
	}
	level := EffectiveLevel(spec, untrusted)
	key := "permissions." + level.String()
	policy := cfg.String(key)
	if p, ok := PluginPolicy(cfg, spec.Plugin, level); ok {
		// The user's per-plugin policy for this level (ADR-0058, ADR-0081).
		// It only replaces the global policy: the untrusted-content rule,
		// the not-approved rule and click-only Destructive below still
		// apply on top of it, and the speaker policy ran before the gate.
		policy, key = p, "plugins."+spec.Plugin+".permissions."+level.String()
	}
	reason := fmt.Sprintf("%s actions need confirmation (%s = %q)", level, key, policy)
	// Everything but Read: once untrusted content is in the task, Act
	// actions need confirmation too (ADR-0047, amending ADR-0015).
	risky := spec.Permission != plugins.Read || spec.Drives
	if risky && untrusted && policy != PolicyDeny {
		// The untrusted content rule (ADR-0015): whatever the config says.
		policy = PolicyConfirm
		reason = "untrusted content (a web page, message, file or plugin output) is in this task, and it may be trying to make me do this"
		if spec.Drives {
			reason = "untrusted content (a web page, message, file or plugin output) is in this task, and it may be trying to make me click, press or type something"
		}
	}
	ask := spec.Ask
	if ask == nil {
		ask = &plugins.AskText{}
	}
	if ask.Reason != "" && (!risky || !untrusted) {
		reason = ask.Reason // a built-in tool's own reason for this call
	}
	if spec.AlwaysConfirm && policy == PolicyAuto {
		// A tool nobody has approved yet (a plugin before install approval
		// exists, ADR-0053) asks every time, and so does a built-in call
		// that must be confirmed whatever the policy (run_command,
		// ADR-0076).
		policy = PolicyConfirm
		if ask.Reason == "" {
			reason = "this tool comes from a plugin that has not been approved yet"
		}
	}
	switch policy {
	case PolicyAuto:
		return HowAuto, nil
	case PolicyDeny:
		return HowPolicy, fmt.Errorf("%s is a %s action and %s is \"deny\": %w", spec.Name, level, key, ErrDenied)
	case PolicyConfirm:
	default:
		// An unknown value cannot get through config validation; treat
		// it as the safe choice.
		reason = fmt.Sprintf("%s has an unknown value %q", key, policy)
	}
	if g.Confirmer == nil {
		return HowPolicy, fmt.Errorf("%s is a %s action and %w (%s)", spec.Name, level, ErrNoConfirmer, reason)
	}
	detail := Detail(spec.Name, args)
	if spec.Drives {
		detail = DriveDetail(spec.Name, args)
	}
	title := fmt.Sprintf("Allow %s (%s)?", spec.Name, level)
	question := Question(spec.Name, args)
	if ask.Detail != "" {
		detail = ask.Detail
	}
	if ask.Title != "" {
		title = ask.Title
	}
	if ask.Question != "" {
		question = ask.Question
	}
	req := Request{
		ID:     fmt.Sprintf("perm-%d", g.seq.Add(1)),
		Kind:   KindTool,
		Level:  level,
		Title:  title,
		Detail: detail,
		Reason: reason,
		// Voice may approve Act and Outward actions, never a Destructive
		// one (ADR-0047).
		Question:  question,
		ClickLine: ask.ClickLine,
		ClickOnly: level == plugins.Destructive,
	}
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d, err := g.Confirmer.Confirm(cctx, req)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return HowPolicy, ctx.Err()
		case cctx.Err() != nil:
			return HowTimeout, fmt.Errorf("%s: %w", spec.Name, ErrTimeout)
		}
		return HowPolicy, fmt.Errorf("%s needs confirmation and asking failed (%w): %w", spec.Name, err, ErrNoConfirmer)
	}
	how := d.How
	if how == "" {
		how = "confirm"
	}
	if !d.Allowed {
		if how == HowTimeout {
			return how, fmt.Errorf("%s: %w", spec.Name, ErrTimeout)
		}
		return how, fmt.Errorf("%s: %w", spec.Name, ErrRefused)
	}
	return how, nil
}

// trustedOpen reports whether permissions.trusted_opens exempts the call from
// the untrusted-content rule: it is on and the tool is the built-in open_url
// or open_app (a plugin's tool of that name is not).
func trustedOpen(spec plugins.ToolSpec, cfg *config.Config) bool {
	if spec.Plugin != "" || (spec.Name != "open_url" && spec.Name != "open_app") {
		return false
	}
	return cfg.Bool("permissions.trusted_opens")
}

// Question is the short yes/no question spoken for a call: "Shall I open
// example.com?". It names the site, app or action when the arguments have
// one, and otherwise the tool.
func Question(name string, args json.RawMessage) string {
	var a map[string]any
	_ = json.Unmarshal(args, &a)
	str := func(k string) string {
		s, _ := a[k].(string)
		return strings.TrimSpace(s)
	}
	if list, _ := a["urls"].([]any); len(list) > 0 {
		// Several pages are one question, so one confirmation opens them all.
		var hosts []string
		if u := str("url"); u != "" {
			hosts = append(hosts, spokenHost(u))
		}
		for _, x := range list {
			if u, _ := x.(string); strings.TrimSpace(u) != "" {
				hosts = append(hosts, spokenHost(strings.TrimSpace(u)))
			}
		}
		switch len(hosts) {
		case 0:
		case 1:
			return "Shall I open " + hosts[0] + "?"
		default:
			return "Shall I open " + strings.Join(hosts[:len(hosts)-1], ", ") + " and " + hosts[len(hosts)-1] + "?"
		}
	}
	if name == "start_dictation" {
		return "Shall I start dictation?"
	}
	// A message to someone is read back whole, so the user hears exactly
	// what will go out and to whom (a messaging plugin's send tools).
	// With several accounts (the email plugin, ADR-0074) the call also
	// names the account it goes out from, and the question says so.
	from := ""
	if acct := str("account"); acct != "" {
		from = "from " + acct + " "
	}
	switch text := spokenText(str("text")); {
	case text != "" && str("contact") != "":
		return "Send " + from + "to " + str("contact") + ": " + text + "?"
	case text != "" && strings.HasSuffix(name, "reply"):
		if from != "" {
			return "Send this reply " + strings.TrimSpace(from) + ": " + text + "?"
		}
		return "Send this reply: " + text + "?"
	}
	if name == "ui_click" && str("name") != "" {
		q := "Click " + str("name")
		if app := str("app"); app != "" {
			q += " in " + app
		}
		return q + "?"
	}
	switch {
	case str("url") != "":
		return "Shall I open " + spokenHost(str("url")) + "?"
	case str("app") != "":
		return "Shall I open " + str("app") + "?"
	case str("command") != "": // a fast-path rule: the user's own words
		return "Shall I " + strings.TrimRight(str("command"), ".!? ") + "?"
	case str("action") != "":
		return "Shall I do this: " + strings.TrimRight(str("action"), ".!? ") + "?"
	}
	return "Shall I go ahead with " + strings.ReplaceAll(name, "_", " ") + "?"
}

// spokenText is message text made fit to read aloud: one line, at most 500
// characters (the full text is always in the click prompt's detail).
func spokenText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 500 {
		return string(r[:500]) + "..."
	}
	return s
}

// spokenHost is the host of a URL without "www.", or the text itself when it
// does not parse as one.
func spokenHost(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.TrimPrefix(u.Hostname(), "www.")
	}
	return strings.TrimPrefix(s, "www.")
}

func (g *Gate) config() *config.Config {
	if g.Config != nil {
		if c := g.Config(); c != nil {
			return c
		}
	}
	return defaults
}

var defaults = config.Defaults()

// Detail is what a confirmation shows for a call: the tool and exactly the
// arguments it will be given, indented. It is not redacted: the user must
// see exactly what would be sent or deleted.
func Detail(name string, args json.RawMessage) string {
	if len(bytes.TrimSpace(args)) == 0 {
		return name + " (no arguments)"
	}
	var b bytes.Buffer
	if err := json.Indent(&b, args, "", "  "); err != nil {
		return name + " " + string(args)
	}
	return name + " " + b.String()
}

// EffectiveLevel is the permission level the gate applies to a call. It is
// the tool's own level, except that a tool that drives the screen counts as
// Outward once untrusted content is in the task, since a click or a key press
// can send, submit or delete (ADR-0046 section 9, amending ADR-0015). A
// Destructive tool stays Destructive.
func EffectiveLevel(spec plugins.ToolSpec, untrusted bool) plugins.Permission {
	if spec.Drives && untrusted && spec.Permission != plugins.Destructive {
		return plugins.Outward
	}
	return spec.Permission
}

// driveFields are the argument names a screen-driving tool uses for what it
// presses, clicks or types, and where, in the order they are shown.
var driveFields = []string{"action", "op", "app", "window", "target", "name", "label", "number", "keys", "chord", "text"}

// DriveDetail is Detail for a tool that drives the screen: a plain summary of
// what will be clicked, pressed or typed, and where, then the exact
// arguments. Like Detail it is not redacted, because the user must see
// exactly what would be typed.
func DriveDetail(name string, args json.RawMessage) string {
	var a map[string]any
	_ = json.Unmarshal(args, &a)
	var b strings.Builder
	b.WriteString(name + " drives the screen")
	for _, k := range driveFields {
		v, ok := a[k]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "\n  %s: %v", k, v)
	}
	b.WriteString("\n")
	b.WriteString(Detail(name, args))
	return b.String()
}

// PluginPolicy is the user's own policy for one plugin's tools at a level:
// the value of plugins.<id>.permissions.<level> ("auto", "confirm" or
// "deny", ADR-0058, ADR-0081). The second result is false when there is
// none, or the plugin id is empty (a built-in tool), so the global
// permissions.<level> applies.
func PluginPolicy(cfg *config.Config, plugin string, level plugins.Permission) (string, bool) {
	if plugin == "" || cfg == nil {
		return "", false
	}
	p, own := cfg.PluginPolicy(plugin, level.String())
	if !own {
		return "", false
	}
	return p, true
}
