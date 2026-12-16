package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Verdict says whether a key may be changed by voice.
type Verdict int

// Verdicts for VoicePolicy.
const (
	// VoiceUnknown: no such key (or a free-form plugin key).
	VoiceUnknown Verdict = iota
	// VoiceAllowed: the key may be changed by voice.
	VoiceAllowed
	// VoiceNeedsClick: the change may not be made by voice alone; the
	// user has to confirm it with a physical click (design §17, §29).
	VoiceNeedsClick
	// VoiceNever: the key is never set by voice, not even with a click
	// (secrets: speaking one aloud would already leak it).
	VoiceNever
)

// neverByVoice lists key prefixes that are never changed by voice even if
// the schema were to mark them voice-settable: permissions, plugin trust,
// remote access, secrets and what the AI may see.
var neverByVoice = []string{"permissions.", "plugins", "plugin_host.", "web.", "ai.providers.", "ai.budget.", "context.", "memory."}

// neverLoosenByVoice lists key prefixes that voice may never loosen, not even
// with a click: letting the AI run commands (ADR-0076). A played-back
// recording must not be able to start that conversation. Tightening them by
// voice ("turn off running commands") still works at once.
var neverLoosenByVoice = []string{"commands."}

// neverChangeByVoice lists keys that are never changed by voice in either
// direction, not even with a click: where "what's my public IP" sends its
// request (ADR-0076). No value of it is safer than another, so it is changed
// only in the settings page or with footman config set.
var neverChangeByVoice = []string{"net.public_ip_url"}

// VoicePolicy decides whether the key at path may be changed by voice,
// whatever the new value. Only keys the schema marks VoiceSettable, that are
// not security-sensitive, secrets or under a never-by-voice prefix, are
// allowed; secrets are VoiceNever. The returned reason explains a refusal in
// plain words. VoiceChange refines this for a particular change.
func VoicePolicy(path string) (k Key, v Verdict, reason string) {
	if id, level, ok := PluginPermissionKey(path); ok {
		// A plugin's own policy (ADR-0081): like permissions.*, loosening
		// it needs a click and tightening it works by voice.
		return pluginPermissionKey(path, id, level), VoiceNeedsClick, "it decides what the " + id + " plugin may do without asking you"
	}
	k, ok := Lookup(path)
	if !ok {
		return k, VoiceUnknown, ""
	}
	switch {
	case k.Type == Secret:
		return k, VoiceNever, "it holds a secret"
	case slices.Contains(neverChangeByVoice, k.Path):
		return k, VoiceNever, "it decides where Footman sends a request; change it in the settings page or with footman config set"
	case neverLoosen(k.Path):
		return k, VoiceNever, "it decides whether the AI may run commands on this computer; change it in the settings page (Permissions, Running commands) or with footman config set"
	case k.Sensitive:
		return k, VoiceNeedsClick, "it affects security or permissions"
	}
	for _, p := range neverByVoice {
		if k.Path == strings.TrimSuffix(p, ".") || strings.HasPrefix(k.Path, p) {
			return k, VoiceNeedsClick, "it affects security, permissions or access"
		}
	}
	if !k.VoiceSettable {
		return k, VoiceNeedsClick, "it can't be changed by voice"
	}
	return k, VoiceAllowed, ""
}

// VoiceChange decides whether the key at path may be changed by voice from
// old to new (both as Config.Get returns them, or as ParseValue makes them).
// It is VoicePolicy made direction-aware (design §29, ADR-0039): a change
// that tightens security, or changes nothing, is allowed by voice at once,
// while one that loosens it still needs a click. Secrets stay VoiceNever.
func VoiceChange(path string, old, new any) (k Key, v Verdict, reason string) {
	k, v, reason = VoicePolicy(path)
	if v == VoiceNever && neverLoosen(k.Path) && (fmt.Sprint(old) == fmt.Sprint(new) || Tightens(path, old, new)) {
		return k, VoiceAllowed, ""
	}
	if v != VoiceNeedsClick {
		return k, v, reason
	}
	if fmt.Sprint(old) == fmt.Sprint(new) || Tightens(path, old, new) {
		return k, VoiceAllowed, ""
	}
	return k, v, reason
}

// Tightens reports whether changing path from old to new makes Footman
// stricter: a permission level towards deny, the action log on, memory off,
// fewer things the AI may see, or AI requests kept closer to the machine.
// Every Sensitive key that is VoiceSettable has a direction here (ADR-0015,
// #215). Keys with no such direction never tighten. Equal values do not
// tighten.
func Tightens(path string, old, new any) bool {
	if _, _, ok := PluginPermissionKey(path); ok {
		// A plugin's own policy (ADR-0081). old is the policy in force,
		// which is the global one when the plugin has none of its own.
		return rankUp(permLevels, old, new)
	}
	switch path {
	case "permissions.read", "permissions.act", "permissions.destructive", "permissions.outward":
		return rankUp(permLevels, old, new)
	case "ai.mode":
		return rankUp([]string{"cloud", "local-first", "offline"}, old, new)
	case "commands.shell":
		return rankUp([]string{"allowlist", "ask", "off"}, old, new)
	case "speaker.mode":
		// Who else may talk to Footman (ADR-0077): fewer voices is stricter.
		return rankUp([]string{"off", "limit", "owner-only"}, old, new)
	case "speaker.threshold":
		// A voice must sound more like the owner's.
		o, ok1 := old.(float64)
		n, ok2 := new.(float64)
		return ok1 && ok2 && n > o
	case "speaker.guest_minutes":
		// Guests are let in for less time.
		o, ok1 := old.(int64)
		n, ok2 := new.(int64)
		return ok1 && ok2 && n < o
	case "speaker.adapt":
		// The profile no longer drifts towards what it hears.
		return old != false && new == false
	case "commands.timeout":
		// A shorter time limit is stricter.
		o, ok1 := old.(string)
		n, ok2 := new.(string)
		if !ok1 || !ok2 {
			return false
		}
		od, err1 := time.ParseDuration(o)
		nd, err2 := time.ParseDuration(n)
		return err1 == nil && err2 == nil && nd > 0 && nd < od
	case "commands.allow", "files.extra_roots", "handsfree.clipboard_apps":
		// Fewer commands allowed, folders searched or apps given the
		// clipboard round trip, and none added, is stricter.
		return shrinks(old, new, false)
	case "keys.deny", "files.exclude":
		// More chords never pressed or folders never searched is stricter.
		return grows(old, new, false)
	case "handsfree.secret_words", "handsfree.deny_apps":
		// More words or apps treated as sensitive is stricter.
		return grows(old, new, true)
	case "handsfree.large_edit_chars", "reading.ai_max_chars":
		// A smaller edit asks for a click; less text goes to the AI.
		o, ok1 := old.(int64)
		n, ok2 := new.(int64)
		return ok1 && ok2 && n < o
	case "history.retention_days":
		// Transcripts are kept for fewer days (0 keeps none).
		o, ok1 := old.(int64)
		n, ok2 := new.(int64)
		return ok1 && ok2 && n >= 0 && n < o
	case "ai.web_search", "memory.enabled", "history.transcripts", "permissions.trusted_opens", "ui.web":
		// Off is stricter: no web search, no memory, no transcripts on
		// disk, no opening links from untrusted content without asking,
		// no settings page.
		return old != false && new == false
	case "permissions.action_log", "jobs.code_edits.new_branch", "jobs.code_edits.show_diff", "ui.tray":
		// On is stricter: actions are recorded, code edits stay off your
		// branch and are shown, the tray shows when the microphone is on.
		return old != true && new == true
	case "context.local", "context.cloud":
		o, ok1 := asList(old)
		n, ok2 := asList(new)
		if !ok1 || !ok2 {
			return false
		}
		return shrinks(expandContext(o), expandContext(n), false)
	}
	return false
}

// shrinks reports whether the list new drops entries from old and adds none.
// fold compares entries ignoring case and surrounding space.
func shrinks(old, new any, fold bool) bool {
	o, ok1 := asList(old)
	n, ok2 := asList(new)
	if !ok1 || !ok2 {
		return false
	}
	o, n = foldList(o, fold), foldList(n, fold)
	if len(n) >= len(o) {
		return false
	}
	for _, x := range n {
		if !slices.Contains(o, x) {
			return false
		}
	}
	return true
}

// grows reports whether the list new adds entries to old and drops none.
func grows(old, new any, fold bool) bool {
	return shrinks(new, old, fold)
}

func foldList(l []string, fold bool) []string {
	if !fold {
		return l
	}
	out := make([]string, len(l))
	for i, x := range l {
		out[i] = strings.ToLower(strings.TrimSpace(x))
	}
	return out
}

// rankUp reports whether new comes later than old in order (from loosest
// to strictest). Unknown values never tighten.
func rankUp(order []string, old, new any) bool {
	o, ok1 := old.(string)
	n, ok2 := new.(string)
	if !ok1 || !ok2 {
		return false
	}
	i, j := slices.Index(order, o), slices.Index(order, n)
	return i >= 0 && j > i
}

func asList(v any) ([]string, bool) {
	switch t := v.(type) {
	case nil:
		return nil, true
	case []string:
		return t, true
	}
	return nil, false
}

// expandContext replaces "all" with every context item, deduplicated.
func expandContext(items []string) []string {
	var out []string
	for _, x := range items {
		add := []string{x}
		if x == "all" {
			add = slices.DeleteFunc(slices.Clone(contextItems), func(s string) bool { return s == "all" })
		}
		for _, a := range add {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// ContextAllows reports whether a context.local or context.cloud list lets
// the AI see item ("system", "clipboard", ...), counting "all".
func ContextAllows(list []string, item string) bool {
	return slices.Contains(expandContext(list), item)
}

// ParseValue converts spoken text into a value of the key's type, validated
// against the schema. Errors are phrased to be read back to the user.
func ParseValue(path, text string) (any, error) {
	text = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), ".!?"))
	if id, level, ok := PluginPermissionKey(path); ok {
		k := pluginPermissionKey(path, id, level)
		text = strings.ToLower(text) // speech-to-text capitalizes ("Deny")
		if p, found := spokenPolicy[text]; found {
			text = p
		}
		return coerceMsg(k, text)
	}
	k, ok := Lookup(path)
	if !ok {
		return nil, fmt.Errorf("%s is not a setting", path)
	}
	switch k.Type {
	case Bool:
		switch strings.ToLower(text) {
		case "on", "true", "yes", "enable", "enabled":
			return true, nil
		case "off", "false", "no", "disable", "disabled":
			return false, nil
		}
		return nil, fmt.Errorf("%s needs on or off, not %q", path, text)
	case Int:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s needs a whole number, not %q", path, text)
		}
		return coerceMsg(k, n)
	case Float:
		x, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("%s needs a number, not %q", path, text)
		}
		return coerceMsg(k, x)
	case StringList:
		var list []string
		for _, s := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' }) {
			for _, part := range strings.Split(s, " and ") {
				if part = strings.TrimSpace(part); part != "" {
					list = append(list, matchEnum(k, part))
				}
			}
		}
		return coerceMsg(k, list)
	case String:
		return coerceMsg(k, matchEnum(k, text))
	}
	return nil, fmt.Errorf("%s can't be set by voice", path)
}

// spokenPolicy maps the plain words the settings page uses for a policy
// onto the policy, for a plugin's own policy said aloud ("set the email
// plugin's outward actions to never").
var spokenPolicy = map[string]string{
	"ask": "confirm", "ask first": "confirm", "ask me": "confirm", "ask me first": "confirm",
	"never": "deny", "block": "deny", "blocked": "deny", "denied": "deny",
	"just do it": "auto", "automatic": "auto", "automatically": "auto",
}

// matchEnum maps spoken text such as "when voice" or "window title" onto an
// enum value like "when-voice" or "window_title". Other text is returned
// unchanged.
func matchEnum(k Key, s string) string {
	words := strings.NewReplacer("-", " ", "_", " ")
	for _, e := range k.Enum {
		if strings.EqualFold(words.Replace(e), words.Replace(s)) {
			return e
		}
	}
	return s
}

func coerceMsg(k Key, v any) (any, error) {
	out, err := coerce(k, v)
	if err != nil {
		return nil, fmt.Errorf("%s %w", k.Path, err)
	}
	return out, nil
}

// neverLoosen reports whether path is under a never-loosen-by-voice prefix.
func neverLoosen(path string) bool {
	for _, p := range neverLoosenByVoice {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}
