package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// decision is what the security audit of #215 decided for one schema key
// (ADR-0015, amendment for #215, has the reasons). A new schema key fails
// TestEverySettingHasADecision until it is added here.
type decision struct {
	// sensitive and voice are the schema's Sensitive and VoiceSettable.
	sensitive, voice bool
	// tightens: Tightens has a direction for the key, and change goes the
	// stricter way. Without it, change is any change of a sensitive key,
	// which then needs a click whichever way it goes.
	tightens bool
	change   [2]any
}

var (
	ordinary = decision{}
	byVoice  = decision{voice: true}
)

func tighten(voice bool, old, new any) decision {
	return decision{sensitive: true, voice: voice, tightens: true, change: [2]any{old, new}}
}

func clickOnly(old, new any) decision {
	return decision{sensitive: true, change: [2]any{old, new}}
}

var decisions = map[string]decision{
	"version": ordinary,

	"user.name":                  byVoice,
	"user.language":              byVoice,
	"user.location":              byVoice,
	"personas.default":           byVoice,
	"personas.listening":         byVoice,
	"personas.overrides.*.title": byVoice,
	"personas.overrides.*.quips": byVoice,

	"input.dictate.key":        ordinary,
	"input.dictate.mode":       ordinary,
	"input.command.key":        ordinary,
	"input.command.mode":       ordinary,
	"input.wake_word":          byVoice,
	"input.microphone":         ordinary,
	"audio.agc":                ordinary,
	"audio.agc_max_gain_db":    ordinary,
	"audio.prefer_echo_cancel": ordinary,

	"dictation.cleanup":       byVoice,
	"dictation.commands":      byVoice,
	"dictation.terminal_mode": byVoice,
	"dictation.stop_phrases":  byVoice,
	"dictation.idle_timeout":  ordinary,
	"dictation.notes_dir":     ordinary,
	"dictation.insert":        byVoice,

	"keys.deny": tighten(true, []string{"Ctrl+Alt+Delete"}, []string{"Ctrl+Alt+Delete", "Alt+F4"}),

	"replies.speak":       byVoice,
	"replies.notify":      byVoice,
	"replies.quiet":       byVoice,
	"replies.quiet_hours": byVoice,

	"notifications.enabled":     byVoice,
	"notifications.announce":    byVoice,
	"notifications.apps":        ordinary,
	"notifications.quiet_hours": byVoice,
	"notifications.keep":        ordinary,
	"notifications.keep_for":    ordinary,

	"speech.stt.engine":       ordinary,
	"speech.stt.model":        ordinary,
	"speech.stt.accelerator":  ordinary,
	"speech.vad.min_silence":  ordinary,
	"speech.wake.boost":       ordinary,
	"speech.wake.extra":       ordinary,
	"speech.wake.verify":      ordinary,
	"speech.wake.earcon":      byVoice,
	"speech.wake.debug":       clickOnly(false, true),
	"speech.followup.enabled": byVoice,
	"speech.followup.timeout": byVoice,
	"speech.wake.threshold":   ordinary,
	"speech.tts.engine":       ordinary,
	"speech.unload_after":     ordinary,

	"ai.mode":                  tighten(true, "cloud", "offline"),
	"ai.provider":              clickOnly("ollama", "openai"),
	"ai.web_search":            tighten(true, true, false),
	"ai.context.turns":         byVoice,
	"ai.context.ttl":           byVoice,
	"ai.providers.*.api_key":   clickOnly("keychain:a", "keychain:b"),
	"ai.providers.*.model":     clickOnly("a", "b"),
	"ai.providers.*.effort":    clickOnly("low", "max"),
	"ai.providers.*.reasoning": clickOnly("auto", "none"),
	"ai.providers.*.url":       clickOnly("http://127.0.0.1:11434", "https://example.com"),
	"ai.budget.*.monthly_usd":  clickOnly(10.0, 5.0),
	"ai.budget.*.warn_at":      clickOnly(0.8, 0.5),

	"context.local": tighten(true, []string{"system", "screen"}, []string{"system"}),
	"context.cloud": tighten(true, []string{"all"}, []string{"system"}),

	"handsfree.secret_words":        tighten(true, []string{"PIN"}, []string{"PIN", "IBAN"}),
	"handsfree.deny_apps":           tighten(true, []string{"KeePassXC"}, []string{"KeePassXC", "Bank"}),
	"handsfree.large_edit_chars":    tighten(true, int64(200), int64(50)),
	"handsfree.replace_all_confirm": byVoice,
	"handsfree.edit_mode":           ordinary,
	"handsfree.clipboard_apps":      tighten(true, []string{"org.kde.kate", "plain-text"}, []string{"org.kde.kate"}),
	"handsfree.recipes_file":        clickOnly("", "/home/me/recipes.json"),
	"handsfree.max_numbers":         ordinary,
	"handsfree.numbers_timeout":     ordinary,
	"handsfree.accessibility":       clickOnly("off", "auto"),

	"files.extra_roots":    tighten(true, []string{"~/work", "~/src"}, []string{"~/work"}),
	"files.exclude":        tighten(true, []string{"vendor"}, []string{"vendor", "secrets"}),
	"files.search_timeout": ordinary,
	"files.max_entries":    ordinary,

	"reading.max_chars":      ordinary,
	"reading.terminal_lines": ordinary,
	"reading.ai_max_chars":   tighten(true, int64(8000), int64(2000)),

	"memory.enabled": tighten(true, true, false),

	"history.transcripts":    tighten(true, true, false),
	"history.retention_days": tighten(true, int64(30), int64(0)),

	"permissions.read":                      tighten(true, "auto", "confirm"),
	"permissions.act":                       tighten(true, "auto", "deny"),
	"permissions.destructive":               tighten(true, "confirm", "deny"),
	"permissions.outward":                   tighten(true, "auto", "confirm"),
	"permissions.trusted_opens":             tighten(true, true, false),
	"permissions.action_log":                tighten(true, false, true),
	"permissions.action_log_retention_days": clickOnly(int64(90), int64(7)),

	"speaker.mode":          tighten(true, "limit", "owner-only"),
	"speaker.threshold":     tighten(true, 0.6, 0.7),
	"speaker.guest_minutes": tighten(true, int64(60), int64(15)),
	"speaker.adapt":         tighten(true, true, false),

	// commands.* tighten by voice but are never loosened by voice, not
	// even with a click (ADR-0076), so they are not voice-settable.
	"commands.shell":    tighten(false, "ask", "off"),
	"commands.allow":    tighten(false, []string{"uptime", "date"}, []string{"uptime"}),
	"commands.timeout":  tighten(false, "20s", "5s"),
	"net.public_ip_url": clickOnly("https://ifconfig.me/ip", "https://example.com/ip"),

	"jobs.max_concurrent":        byVoice,
	"jobs.worker":                clickOnly("builtin", "codex"),
	"jobs.code_edits.new_branch": tighten(true, false, true),
	"jobs.code_edits.show_diff":  tighten(true, false, true),

	"plugin_host.dev_dir":     clickOnly("", "/home/me/plugins"),
	"plugin_host.dev_enabled": clickOnly([]string{}, []string{"demo"}),
	"plugin_host.sandbox":     clickOnly("always", "never"),
	"plugin_host.unsandboxed": clickOnly([]string{}, []string{"demo"}),

	"coaching.enabled":        byVoice,
	"coaching.retention_days": byVoice,
	"coaching.fillers":        byVoice,

	"ui.web":      tighten(true, true, false),
	"ui.web_port": ordinary,
	"web.listen":  clickOnly("127.0.0.1:7878", "127.0.0.1:7879"),
	"ui.tray":     tighten(true, false, true),

	"profiles.active": ordinary,
}

// concrete fills a wildcard path's "*" segments with a name.
func concrete(path string) string {
	return strings.ReplaceAll(path, "*", "x")
}

// Every schema key has a decision, and the schema's flags are the decision.
func TestEverySettingHasADecision(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range Schema() {
		seen[k.Path] = true
		d, ok := decisions[k.Path]
		if !ok {
			t.Errorf("%s has no security decision: add it to decisions in sensitive_test.go and the table in ADR-0015 (#215)", k.Path)
			continue
		}
		if k.Sensitive != d.sensitive || k.VoiceSettable != d.voice {
			t.Errorf("%s: schema says sensitive %v, voice settable %v; the decision is %v, %v", k.Path, k.Sensitive, k.VoiceSettable, d.sensitive, d.voice)
		}
		if k.Type == Secret && !k.Sensitive {
			t.Errorf("%s holds a secret but is not sensitive", k.Path)
		}
	}
	for path := range decisions {
		if !seen[path] {
			t.Errorf("decision for %s, which is not in the schema", path)
		}
	}
}

// A sensitive key that voice may change is one voice may tighten at once:
// it has a direction, and voice-settable says so. commands.* are the
// exception, tightened by voice but never voice-settable (ADR-0076).
func TestSensitiveVoiceSettableHaveADirection(t *testing.T) {
	for path, d := range decisions {
		if !d.sensitive {
			if d.tightens || d.change[0] != nil || d.change[1] != nil {
				t.Errorf("%s: a direction or change for a key that is not sensitive", path)
			}
			continue
		}
		if d.change[0] == nil || d.change[1] == nil {
			t.Errorf("%s: sensitive without an example change", path)
		}
		switch {
		case neverLoosen(path):
			if d.voice || !d.tightens {
				t.Errorf("%s: never loosened by voice, so not voice-settable, but tightened by voice", path)
			}
		case d.voice != d.tightens:
			t.Errorf("%s: voice settable %v but direction %v", path, d.voice, d.tightens)
		}
	}
}

// Every sensitive key: tightening works by voice, the AI's set_setting and a
// profile switch at once; loosening, or any change of a key with no
// direction, needs a click for all three (or is never made by voice). The
// settings page asks for its confirm on every change of a sensitive key.
func TestLooseningSensitiveNeedsAClick(t *testing.T) {
	for path, d := range decisions {
		if !d.sensitive {
			continue
		}
		p := concrete(path)
		k, ok := Lookup(p)
		if !ok {
			t.Errorf("%s: not found", p)
			continue
		}
		if !guarded(k) {
			t.Errorf("%s: a profile switch would loosen it without a click", path)
		}
		old, new := d.change[0], d.change[1]
		if _, err := coerce(k, old); err != nil {
			t.Errorf("%s: example %v: %v", path, old, err)
		}
		if _, err := coerce(k, new); err != nil {
			t.Errorf("%s: example %v: %v", path, new, err)
		}
		if Tightens(p, new, old) {
			t.Errorf("%s: %v → %v and back both tighten", path, old, new)
		}
		loosen := [][2]any{{new, old}}
		if !d.tightens {
			loosen = append(loosen, [2]any{old, new})
		}
		for _, c := range loosen {
			if _, v, _ := VoiceChange(p, c[0], c[1]); v == VoiceAllowed {
				t.Errorf("%s: %v → %v allowed by voice without a click", path, c[0], c[1])
			}
			if v, _ := profileVerdict(p, c[0], c[1]); v == VoiceAllowed {
				t.Errorf("%s: %v → %v allowed by a profile switch without a click", path, c[0], c[1])
			}
		}
		if !d.tightens {
			if Tightens(p, old, new) {
				t.Errorf("%s: no direction decided, but %v → %v tightens", path, old, new)
			}
			continue
		}
		if !Tightens(p, old, new) {
			t.Errorf("%s: %v → %v does not tighten", path, old, new)
		}
		if _, v, why := VoiceChange(p, old, new); v != VoiceAllowed {
			t.Errorf("%s: tightening %v → %v by voice = %v (%s)", path, old, new, v, why)
		}
		if v, why := profileVerdict(p, old, new); v != VoiceAllowed {
			t.Errorf("%s: tightening %v → %v by a profile switch = %v (%s)", path, old, new, v, why)
		}
	}
}

// Tightens names a key only if the decision gives it a direction, and the
// other way round, so the switch and the table cannot drift apart.
func TestTightensCasesMatchDecisions(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "voice.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cased []string
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Tightens" {
			return true
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, e := range cc.List {
				if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					cased = append(cased, s)
				}
			}
			return true
		})
		return false
	})
	if len(cased) == 0 {
		t.Fatal("no cases found in Tightens")
	}
	for _, path := range cased {
		if d, ok := decisions[path]; !ok || !d.tightens {
			t.Errorf("Tightens has a direction for %s, which the decisions do not give one", path)
		}
	}
	for path, d := range decisions {
		if d.tightens && !slices.Contains(cased, path) {
			t.Errorf("%s: the decision gives a direction that Tightens does not have", path)
		}
	}
}

// The settings page asks for its confirm only on keys marked Sensitive, while
// voice and a profile switch also guard keys under a never-by-voice prefix:
// every guarded key must be marked, so the three agree.
func TestGuardedKeysAreSensitive(t *testing.T) {
	for _, k := range Schema() {
		if guarded(k) != k.Sensitive {
			t.Errorf("%s: guarded %v but sensitive %v", k.Path, guarded(k), k.Sensitive)
		}
	}
}
