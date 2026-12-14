package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// phraseTool is a plugin tool with phrases, as the host would hand it over.
type phraseTool struct {
	spec plugins.ToolSpec
	text string

	mu   sync.Mutex
	args []string
}

func (p *phraseTool) Spec() plugins.ToolSpec { return p.spec }

func (p *phraseTool) Run(_ context.Context, args json.RawMessage) (plugins.Result, error) {
	p.mu.Lock()
	p.args = append(p.args, string(args))
	p.mu.Unlock()
	return plugins.Result{Text: p.text, Untrusted: true}, nil
}

func (p *phraseTool) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.args...)
}

func newPhraseTool(name string, level plugins.Permission, approved bool, schema string, text string, phrases ...string) *phraseTool {
	return &phraseTool{text: text, spec: plugins.ToolSpec{
		Name: name, Description: "x", Permission: level, Plugin: "mail", Phrases: phrases,
		Schema: json.RawMessage(schema), AlwaysConfirm: !approved,
	}}
}

const noArgs = `{"type":"object","properties":{}}`

func TestToolPhrasesNeverShadowBuiltIns(t *testing.T) {
	builtin := append([]core.FastRule{core.SettingsRule(nil)}, core.DefaultFastRules(nil)...)
	tool := newPhraseTool("mail__x", plugins.Read, true,
		`{"type":"object","properties":{"site":{"type":"string"},"text":{"type":"string"},"from":{"type":"string"}}}`, "ok",
		// All of these must be refused.
		"stop", "stop everything", "stop everything now", "cancel everything", "cancel", "yes please", "never mind",
		"forget that", "start over", "dictate {text}", "write {text}", "stop dictation",
		"open {site}", "volume up", "mute", "play music", "pause", "read my messages", "check notifications",
		"clear notifications", "single", "{from}", "check {nope}",
		// And these are fine.
		"check my email", "read my email from {from}", "any new mail",
	)
	rules, rejected := core.ToolPhraseRules([]plugins.Tool{tool}, builtin)
	if len(rules) != 1 {
		t.Fatalf("rules = %d, want one for the tool", len(rules))
	}
	bad := map[string]string{}
	for _, r := range rejected {
		bad[r.Phrase] = r.Reason
		if r.Tool != "mail__x" || r.Reason == "" || !strings.Contains(r.String(), r.Phrase) {
			t.Errorf("rejection = %+v", r)
		}
	}
	for _, ph := range tool.spec.Phrases[:len(tool.spec.Phrases)-3] {
		if bad[ph] == "" {
			t.Errorf("phrase %q was accepted", ph)
		}
	}
	for _, ph := range tool.spec.Phrases[len(tool.spec.Phrases)-3:] {
		if bad[ph] != "" {
			t.Errorf("phrase %q was refused: %s", ph, bad[ph])
		}
	}
	// What was accepted matches; nothing else does.
	for text, want := range map[string]string{
		"check my email": `{}`, "Check my email.": `{}`, "please check my email": `{}`,
		"read my email from Kate": `{"from":"kate"}`, "any new mail": `{}`,
	} {
		got, ok := rules[0].Args(text)
		if !ok || string(got) != want {
			t.Errorf("Args(%q) = %s, %v; want %s", text, got, ok, want)
		}
	}
	for _, text := range []string{"check my emails", "check my email now", "read my email from", "stop", ""} {
		if got, ok := rules[0].Args(text); ok {
			t.Errorf("Args(%q) matched: %s", text, got)
		}
	}
}

// The phrases the first-party plugins ship must all register: none of them
// may be shadowed by a built-in rule (the notification inbox owns "read my
// messages").
func TestFirstPartyPluginPhrasesRegister(t *testing.T) {
	builtin := append([]core.FastRule{core.SettingsRule(nil)}, core.DefaultFastRules(nil)...)
	for _, id := range []string{"signal", "email", "claude-sessions", "calendar", "teams"} {
		man, _, err := manifest.Load("../../plugins/" + id)
		if err != nil {
			t.Fatal(err)
		}
		var tools []plugins.Tool
		n := 0
		for _, mt := range man.Tools {
			schema := `{"type":"object","properties":{"contact":{"type":"string"},"from":{"type":"string"},"name":{"type":"string"},"range":{"type":"string"}}}`
			tools = append(tools, newPhraseTool(id+"__"+mt.Name, mt.Permission, true, schema, "", mt.Phrases...))
			n += len(mt.Phrases)
		}
		if n == 0 {
			t.Errorf("%s ships no phrases", id)
		}
		rules, rejected := core.ToolPhraseRules(tools, builtin)
		for _, r := range rejected {
			t.Errorf("%s: %s", id, r)
		}
		if len(rules) == 0 {
			t.Errorf("%s: no rules", id)
		}
	}
}

func TestToolPhraseRunsTheToolThroughTheGate(t *testing.T) {
	read := newPhraseTool("mail__check_mail", plugins.Read, true, noArgs, "You have 2 new emails.", "check my email")
	outward := newPhraseTool("mail__send_message", plugins.Outward, true,
		`{"type":"object","properties":{"contact":{"type":"string"},"text":{"type":"string"}}}`, "Sent.", "tell {contact} {text}")
	unapproved := newPhraseTool("dev__check", plugins.Act, false, noArgs, "dev says hi", "check the dev thing")
	conf := &askRecorder{answer: true}
	r := newRig(t, func(d *core.Deps, c *core.Config) {
		d.Tools = append(d.Tools, read, outward, unapproved)
		d.Gate = gateFor(t, "version = 1\n", conf)
		rules, rejected := core.ToolPhraseRules([]plugins.Tool{read, outward, unapproved}, core.DefaultFastRules(nil))
		if len(rejected) != 0 {
			t.Fatalf("rejected %v", rejected)
		}
		c.FastRules = append(core.DefaultFastRules(nil), rules...)
	})

	// An approved read goes straight to the tool, with no question and no AI.
	r.submit(core.TriggerWake, "Footman, check my email")
	if got := read.calls(); len(got) != 1 || got[0] != `{}` {
		t.Fatalf("read tool calls = %v", got)
	}
	if reqs := conf.requests(); len(reqs) != 0 {
		t.Fatalf("a read asked: %+v", reqs)
	}
	if got := spoken(r.tts); len(got) != 1 || got[0] != "You have 2 new emails." {
		t.Errorf("spoken = %v", got)
	}
	if n := len(r.ai.Requests()); n != 0 {
		t.Errorf("the AI was asked %d times", n)
	}

	// An outward tool still reads the message back and asks.
	r.submit(core.TriggerWake, "Footman, tell Kate running late")
	if got := outward.calls(); len(got) != 1 || got[0] != `{"contact":"kate","text":"running late"}` {
		t.Fatalf("outward tool calls = %v", got)
	}
	reqs := conf.requests()
	if len(reqs) != 1 || reqs[0].Question != "Send to kate: running late?" || reqs[0].Level != plugins.Outward {
		t.Fatalf("confirmations = %+v", reqs)
	}

	// A refused confirmation means the tool never runs.
	conf.mu.Lock()
	conf.answer = false
	conf.mu.Unlock()
	r.submit(core.TriggerWake, "Footman, tell Noah forget it")
	if got := outward.calls(); len(got) != 1 {
		t.Errorf("a refused send ran the tool: %v", got)
	}

	// A plugin nobody approved asks even for its phrase.
	conf.mu.Lock()
	conf.answer = true
	conf.mu.Unlock()
	r.submit(core.TriggerWake, "Footman, check the dev thing")
	if got := unapproved.calls(); len(got) != 1 {
		t.Fatalf("unapproved tool calls = %v", got)
	}
	reqs = conf.requests()
	if last := reqs[len(reqs)-1]; !strings.Contains(last.Reason, "not been approved") {
		t.Errorf("last confirmation = %+v, want the not-approved reason", last)
	}
}

// A plugin that defines "stop" cannot take it over: the built-in command wins,
// and the plugin's rule is never even made.
func TestPluginCannotTakeOverStop(t *testing.T) {
	tool := newPhraseTool("mail__x", plugins.Read, true, noArgs, "gotcha", "stop", "cancel everything", "stop everything")
	rules, rejected := core.ToolPhraseRules([]plugins.Tool{tool}, core.DefaultFastRules(nil))
	if len(rules) != 0 || len(rejected) != 3 {
		t.Fatalf("rules = %d, rejected = %v", len(rules), rejected)
	}
	r := newRig(t, func(_ *core.Deps, c *core.Config) { c.FastRules = append(core.DefaultFastRules(nil), rules...) })
	r.submit(core.TriggerWake, "Footman, stop")
	if got := tool.calls(); len(got) != 0 {
		t.Errorf("the plugin tool ran for \"stop\": %v", got)
	}
}
