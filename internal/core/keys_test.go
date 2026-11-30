package core_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
)

func keysRig(t *testing.T, edit func(*core.Deps, *core.Config)) *rig {
	t.Helper()
	handsfree.StepGap = 0
	t.Cleanup(func() { handsfree.StepGap = 25 * time.Millisecond })
	return newRig(t, edit)
}

func TestPressFastPath(t *testing.T) {
	for _, c := range []struct {
		say  string
		want []string
	}{
		{"Footman, press control T.", []string{"Ctrl+T"}},
		{"Footman, press control shift T then escape", []string{"Ctrl+Shift+T", "Escape"}},
		{"Footman, press alt tab", []string{"Alt+Tab"}},
		{"Footman, press down five times", []string{"Down", "Down", "Down", "Down", "Down"}},
		{"Footman, hit f five", []string{"F5"}},
		{"Footman, press page down", []string{"PageDown"}},
	} {
		r := keysRig(t, nil)
		r.submit(core.TriggerWake, c.say)
		equal(t, c.say, r.input().Keys(), c.want)
		if len(r.ai.Requests()) != 0 {
			t.Errorf("%q went to the AI", c.say)
		}
		if s := spoken(r.tts); len(s) != 1 || !strings.HasPrefix(s[0], "Pressed ") {
			t.Errorf("%q: spoke %v", c.say, s)
		}
	}
}

// Ordinary talk that merely contains the word is not swallowed.
func TestPressFastPathLeavesQuestionsAlone(t *testing.T) {
	for _, say := range []string{
		"Footman, how do I press control T in Brave",
		"Footman, press the save button",
		"Footman, what is the press saying about the weather",
		"Footman, press coverage of the election",
	} {
		r := keysRig(t, nil)
		r.ai.Queue(lfake.Reply{Text: "Okay."})
		r.submit(core.TriggerWake, say)
		if got := r.input().Keys(); len(got) != 0 {
			t.Errorf("%q pressed %v", say, got)
		}
		if len(r.ai.Requests()) != 1 {
			t.Errorf("%q: the AI was not asked", say)
		}
	}
}

func TestPressDeniedChordIsNeverSent(t *testing.T) {
	for _, say := range []string{
		"Footman, press control alt delete",
		"Footman, press control alt f two",
		"Footman, press control t then control alt f3",
		"Footman, press super space",
		"Footman, press f eight", // Footman's own dictation hotkey
		"Footman, press control f eight",
	} {
		r := keysRig(t, nil)
		r.submit(core.TriggerWake, say)
		if got := r.input().Keys(); len(got) != 0 {
			t.Errorf("%q pressed %v", say, got)
		}
		if s := spoken(r.tts); len(s) != 1 || !strings.HasPrefix(s[0], "I never press") {
			t.Errorf("%q: spoke %v", say, s)
		}
	}
}

func TestPressDenyListIsConfigurable(t *testing.T) {
	r := keysRig(t, nil)
	r.p.SetKeys(core.KeysConfig{Deny: []string{"Ctrl+W"}})
	r.submit(core.TriggerWake, "Footman, press control w")
	r.submit(core.TriggerWake, "Footman, press control alt delete")
	equal(t, "keys", r.input().Keys(), []string{"Ctrl+Alt+Delete"})
}

// Enter in a terminal asks first (ADR-0032); a "no" sends nothing, a "yes"
// sends it, and the rest of a sequence is not sent after a refusal.
func TestPressEnterInTerminalAsks(t *testing.T) {
	for _, answer := range []bool{false, true} {
		conf := &askRecorder{answer: answer}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "[permissions]\noutward = \"auto\"\n", conf) })
		r.input().Terminal = true
		r.submit(core.TriggerWake, "Footman, press enter")
		reqs := conf.requests()
		if len(reqs) != 1 || reqs[0].Question != "Shall I press enter in the terminal?" || reqs[0].ClickOnly {
			t.Fatalf("answer %v: requests = %+v", answer, reqs)
		}
		if answer {
			equal(t, "keys", r.input().Keys(), []string{"Enter"})
		} else if got := r.input().Keys(); len(got) != 0 {
			t.Errorf("refused, but pressed %v", got)
		}
	}
	conf := &askRecorder{}
	r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	r.input().Terminal = true
	r.submit(core.TriggerWake, "Footman, press control c then enter")
	if got := r.input().Keys(); len(got) != 0 {
		t.Errorf("a refused sequence pressed %v", got)
	}
}

// With no one to ask (the default gate), Enter in a terminal is refused.
func TestPressEnterInTerminalRefusedWithoutAsking(t *testing.T) {
	r := keysRig(t, nil)
	r.input().Terminal = true
	r.submit(core.TriggerWake, "Footman, press enter")
	if got := r.input().Keys(); len(got) != 0 {
		t.Errorf("pressed %v", got)
	}
	if s := spoken(r.tts); len(s) != 1 || !strings.HasPrefix(s[0], "Not sent") {
		t.Errorf("spoke %v", s)
	}
}

// Elsewhere Enter needs no question, and other keys in a terminal do not.
func TestPressEnterOutsideTerminalAndOtherKeysInTerminal(t *testing.T) {
	conf := &askRecorder{}
	r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	r.submit(core.TriggerWake, "Footman, press enter")
	r.input().Terminal = true
	r.submit(core.TriggerWake, "Footman, press control c")
	equal(t, "keys", r.input().Keys(), []string{"Enter", "Ctrl+C"})
	if n := len(conf.requests()); n != 0 {
		t.Errorf("asked %d times", n)
	}
}

func TestUIPressTool(t *testing.T) {
	r := keysRig(t, nil)
	call := func(args string) lfake.Reply {
		return lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "k1", Name: core.UIPressTool, Args: json.RawMessage(args)}}}
	}
	r.ai.Queue(call(`{"keys":"control shift T then escape"}`), lfake.Reply{Text: "Done."})
	r.submit(core.TriggerWake, "Footman, bring back my last closed tab and dismiss whatever pops up")
	equal(t, "keys", r.input().Keys(), []string{"Ctrl+Shift+T", "Escape"})
	if !offeredTool(r, core.UIPressTool) {
		t.Error("ui_press was not offered")
	}

	// A denied chord and a bad request come back to the AI as errors.
	for _, args := range []string{`{"keys":"control alt delete"}`, `{"keys":"press the save button"}`, `{}`} {
		r := keysRig(t, nil)
		r.ai.Queue(call(args), lfake.Reply{Text: "Sorry."})
		r.submit(core.TriggerWake, "Footman, do something with keys")
		if got := r.input().Keys(); len(got) != 0 {
			t.Errorf("%s pressed %v", args, got)
		}
		msgs := r.ai.Requests()[1].Messages
		if res := msgs[len(msgs)-1]; !res.IsError {
			t.Errorf("%s: tool result = %+v, want an error", args, res)
		}
	}
}
