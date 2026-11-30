package core_test

import (
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/core"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

// fallbackRig is a pipeline whose accessibility sees nothing (no focused
// element), so every text command reaches the fallbacks (ADR-0069).
func fallbackRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, nil)
	r.windows().Set([]platform.Window{{ID: "w1", App: "someapp", Title: "notes"}}, "w1")
	return r
}

func (r *rig) sayTo(s string) string {
	r.t.Helper()
	n := len(spoken(r.tts))
	r.submit(core.TriggerWake, "Footman, "+s)
	return strings.Join(spoken(r.tts)[n:], " ")
}

func TestFallbackReplaceInTypedText(t *testing.T) {
	r := fallbackRig(t)
	r.submit(core.TriggerDictate, "hello brown fox")
	got := r.sayTo("replace brown with red")
	if !strings.Contains(got, "what I just typed") {
		t.Errorf("said %q", got)
	}
	equal(t, "typed", r.input().Typed(), []string{"hello brown fox", "red"})
	equal(t, "keys", r.input().Keys(), []string{"Left", "Left", "Left", "Left", "Backspace", "Backspace", "Backspace", "Backspace", "Backspace", "Right", "Right", "Right", "Right"})

	// "Put it back" brings the old word back, without the accessibility layer.
	got = r.sayTo("put it back")
	if !strings.Contains(got, "Put it back") {
		t.Errorf("said %q", got)
	}
	if typed := r.input().Typed(); typed[len(typed)-1] != "brown" {
		t.Errorf("typed = %v", typed)
	}
}

func TestFallbackNothingTyped(t *testing.T) {
	r := fallbackRig(t)
	got := r.sayTo("replace brown with red")
	if !strings.Contains(got, "can't see the text") {
		t.Errorf("said %q", got)
	}
	if len(r.input().Keys()) != 0 {
		t.Errorf("keys = %v", r.input().Keys())
	}
}

func TestFallbackTypedRecordLeavesOtherPhrasesAlone(t *testing.T) {
	r := fallbackRig(t)
	r.submit(core.TriggerDictate, "hello brown fox")
	// A loose phrase that is not one of the typed-record phrases is not
	// taken: "find ..." is still the AI's.
	r.ai.Queue(lfake.Reply{Text: "Many."})
	r.sayTo("find a good pizza place")
	if len(r.ai.Requests()) != 1 {
		t.Error("find was taken while a typed record was open")
	}
}

func TestFallbackNeverInTerminal(t *testing.T) {
	r := fallbackRig(t)
	r.submit(core.TriggerDictate, "hello brown fox")
	r.input().Terminal = true
	got := r.sayTo("replace brown with red")
	if !strings.Contains(got, "terminal") {
		t.Errorf("said %q", got)
	}
	if len(r.input().Keys()) != 0 || len(r.input().Typed()) != 1 {
		t.Errorf("keys %v typed %v", r.input().Keys(), r.input().Typed())
	}
}

func TestFallbackNotTypedTerminalText(t *testing.T) {
	r := fallbackRig(t)
	r.input().Terminal = true
	r.submit(core.TriggerDictate, "ls dash l")
	r.input().Terminal = false
	got := r.sayTo("replace ls with cd")
	if !strings.Contains(got, "can't see the text") || len(r.input().Keys()) != 0 {
		t.Errorf("said %q keys %v", got, r.input().Keys())
	}
}

func TestFallbackWindowChangeForgets(t *testing.T) {
	r := fallbackRig(t)
	r.submit(core.TriggerDictate, "hello brown fox")
	r.windows().Set([]platform.Window{{ID: "w2", App: "other", Title: "other"}}, "w2")
	got := r.sayTo("replace brown with red")
	if !strings.Contains(got, "can't see the text") || len(r.input().Keys()) != 0 {
		t.Errorf("said %q keys %v", got, r.input().Keys())
	}
}

func TestFallbackScratchThatShrinksRecord(t *testing.T) {
	r := fallbackRig(t)
	r.submit(core.TriggerDictate, "keep this")
	r.submit(core.TriggerDictate, "drop this")
	r.submit(core.TriggerDictate, "scratch that")
	got := r.sayTo("replace drop with x")
	if !strings.Contains(got, "can't see the text") {
		t.Errorf("said %q", got)
	}
}

func TestFallbackRecipeForKate(t *testing.T) {
	r := newRig(t, nil)
	r.windows().Set([]platform.Window{{ID: "w1", App: "org.kde.kate", Title: "notes - Kate"}}, "w1")
	got := r.sayTo("replace brown with red")
	if !strings.Contains(got, "Kate's replace") {
		t.Errorf("said %q", got)
	}
	equal(t, "keys", r.input().Keys(), []string{"Ctrl+R", "Tab", "Enter", "Escape"})
	equal(t, "typed", r.input().Typed(), []string{"brown", "red"})
}

func TestFallbackAfterScreenControlText(t *testing.T) {
	// With a text field in view the engine does the work and the fallbacks
	// stay out of it (the typed record is dropped by the engine's edit).
	r := newEditRig(t, "The brown fox.", nil)
	r.plat.Windows().(*pfake.Windows).Set([]platform.Window{{ID: "w1", App: "kate", Title: "notes"}}, "w1")
	r.submit(core.TriggerDictate, "hello")
	r.sayTo("replace brown with red")
	if got := r.text(); !strings.Contains(got, "red") {
		t.Errorf("text = %q", got)
	}
}
