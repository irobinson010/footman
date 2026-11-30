package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/handsfree"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

func scrollRig(t *testing.T) *rig {
	t.Helper()
	handsfree.StepGap = 0
	t.Cleanup(func() { handsfree.StepGap = 25 * time.Millisecond })
	return newRig(t, nil)
}

func rep(k string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = k
	}
	return out
}

func TestScrollPhrasesPressKeys(t *testing.T) {
	for _, c := range []struct {
		say  string
		want []string
	}{
		{"Footman, scroll down", rep("Down", 5)},
		{"Footman, scroll up", rep("Up", 5)},
		{"Footman, scroll down a bit", rep("Down", 2)},
		{"Footman, scroll up a lot", rep("Up", 15)},
		{"Footman, scroll the list down", rep("Down", 5)},
		{"Footman, scroll to the top", []string{"Ctrl+Home"}},
		{"Footman, scroll to the bottom", []string{"Ctrl+End"}},
		{"Footman, scroll all the way down", []string{"Ctrl+End"}},
		{"Footman, page down", []string{"PageDown"}},
		{"Footman, page up.", []string{"PageUp"}},
		{"Footman, scroll down a page", []string{"PageDown"}},
		{"Footman, next field", []string{"Tab"}},
		{"Footman, previous field", []string{"Shift+Tab"}},
		{"Footman, go to the next field", []string{"Tab"}},
	} {
		r := scrollRig(t)
		r.submit(core.TriggerWake, c.say)
		equal(t, c.say, r.input().Keys(), c.want)
		if len(r.ai.Requests()) != 0 {
			t.Errorf("%q went to the AI", c.say)
		}
		if s := spoken(r.tts); len(s) != 0 {
			t.Errorf("%q spoke %v, want silence", c.say, s)
		}
	}
}

func TestScrollLinesSetting(t *testing.T) {
	r := scrollRig(t)
	r.p.SetScroll(handsfree.ScrollConfig{Lines: 10})
	r.submit(core.TriggerWake, "Footman, scroll down")
	equal(t, "keys", r.input().Keys(), rep("Down", 10))
}

// "next", "stop" and the other media words are never taken by scrolling.
func TestScrollDoesNotTakeMediaWords(t *testing.T) {
	for _, c := range []struct{ say, want string }{
		{"Footman, next", "media next"},
		{"Footman, stop", "media pause"},
		{"Footman, previous", "media previous"},
		{"Footman, play", "media play"},
	} {
		r := scrollRig(t)
		r.submit(core.TriggerWake, c.say)
		equal(t, c.say, r.plat.Controls(), []string{c.want})
		if k := r.input().Keys(); len(k) != 0 {
			t.Errorf("%q pressed %v", c.say, k)
		}
	}
	// "stop scrolling" with nothing scrolling is not pause.
	r := scrollRig(t)
	r.submit(core.TriggerWake, "Footman, stop scrolling")
	if c := r.plat.Controls(); len(c) != 0 {
		t.Errorf("stop scrolling controls = %v", c)
	}
	equal(t, "spoken", spoken(r.tts), []string{"I'm not scrolling."})
}

func TestScrollPhrasesLeftToTheAI(t *testing.T) {
	for _, say := range []string{
		"Footman, scroll through the news and tell me what is new",
		"Footman, how do I scroll down in Vim",
		"Footman, scroll",
		"Footman, page down the hall",
	} {
		r := scrollRig(t)
		r.ai.Queue(lfake.Reply{Text: "Okay."})
		r.submit(core.TriggerWake, say)
		if k := r.input().Keys(); len(k) != 0 {
			t.Errorf("%q pressed %v", say, k)
		}
		if len(r.ai.Requests()) != 1 {
			t.Errorf("%q: the AI was not asked", say)
		}
	}
}

// The text of the focused element scrolls by accessibility, with no key and no
// pointer; any other focus falls to keys.
func TestScrollTopBottomLadder(t *testing.T) {
	spec := func(role platform.Role, caps platform.Capability) pfake.ElementSpec {
		return pfake.ElementSpec{App: "kate", Window: "w", Role: role, Name: "Editor", Caps: caps, Text: "one\ntwo\nthree",
			States: platform.StateEnabled | platform.StateShowing | platform.StateFocusable}
	}
	t.Run("text element uses the accessibility rung", func(t *testing.T) {
		r := scrollRig(t)
		ref := r.plat.A11y.Add(spec(platform.RoleDocument, platform.CapText))
		r.plat.A11y.SetFocus(ref)
		r.submit(core.TriggerWake, "Footman, scroll to the bottom")
		if k := r.input().Keys(); len(k) != 0 {
			t.Errorf("keys %v", k)
		}
		calls := r.plat.A11y.Calls()
		if !slices.ContainsFunc(calls, func(c string) bool {
			return strings.HasPrefix(c, "ScrollTextIntoView") && strings.HasSuffix(c, "[13,13)")
		}) {
			t.Errorf("calls %v: no scroll to the end", calls)
		}
		r.submit(core.TriggerWake, "Footman, scroll to the top")
		calls = r.plat.A11y.Calls()
		if !slices.ContainsFunc(calls, func(c string) bool {
			return strings.HasPrefix(c, "ScrollTextIntoView") && strings.HasSuffix(c, "[0,0)")
		}) {
			t.Errorf("calls %v: no scroll to the start", calls)
		}
		for _, c := range calls {
			if strings.HasPrefix(c, "Click") {
				t.Errorf("pointer call %q without a grant", c)
			}
		}
	})
	t.Run("no text capability falls to keys", func(t *testing.T) {
		r := scrollRig(t)
		ref := r.plat.A11y.Add(spec(platform.RoleGroup, platform.CapComponent))
		r.plat.A11y.SetFocus(ref)
		r.submit(core.TriggerWake, "Footman, scroll to the bottom")
		equal(t, "keys", r.input().Keys(), []string{"Ctrl+End"})
	})
	t.Run("sensitive element is not touched", func(t *testing.T) {
		r := scrollRig(t)
		s := spec(platform.RolePassword, platform.CapText)
		s.Sensitive = true
		r.plat.A11y.SetFocus(r.plat.A11y.Add(s))
		r.submit(core.TriggerWake, "Footman, scroll to the bottom")
		equal(t, "keys", r.input().Keys(), []string{"Ctrl+End"})
		for _, c := range r.plat.A11y.Calls() {
			if strings.HasPrefix(c, "ScrollTextIntoView") {
				t.Errorf("scrolled a sensitive element: %q", c)
			}
		}
	})
	t.Run("relative scrolls use keys", func(t *testing.T) {
		r := scrollRig(t)
		r.plat.A11y.SetFocus(r.plat.A11y.Add(spec(platform.RoleDocument, platform.CapText)))
		r.submit(core.TriggerWake, "Footman, page down")
		equal(t, "keys", r.input().Keys(), []string{"PageDown"})
	})
}

// In a terminal only the scrollback keys are used; Tab, Space, the arrows and
// Enter are never sent.
func TestScrollInTerminal(t *testing.T) {
	for _, c := range []struct {
		say  string
		want []string
	}{
		{"Footman, scroll down", []string{"Shift+PageDown"}},
		{"Footman, scroll up a lot", rep("Shift+PageUp", 3)},
		{"Footman, page up", []string{"Shift+PageUp"}},
		{"Footman, scroll to the top", []string{"Shift+Home"}},
		{"Footman, scroll to the bottom", []string{"Shift+End"}},
		{"Footman, next field", nil},
		{"Footman, previous field", nil},
	} {
		r := scrollRig(t)
		r.input().Terminal = true
		r.submit(core.TriggerWake, c.say)
		equal(t, c.say, r.input().Keys(), c.want)
		if c.want == nil {
			if s := spoken(r.tts); len(s) != 1 || !strings.Contains(s[0], "terminal") {
				t.Errorf("%q spoke %v", c.say, s)
			}
		}
	}
	// A terminal known only by its accessibility role.
	r := scrollRig(t)
	r.plat.A11y.SetFocus(r.plat.A11y.Add(pfake.ElementSpec{App: "x", Window: "w", Role: platform.RoleTerminal, Name: "t", Caps: platform.CapText,
		States: platform.StateEnabled | platform.StateShowing}))
	r.submit(core.TriggerWake, "Footman, scroll to the bottom")
	equal(t, "keys", r.input().Keys(), []string{"Shift+End"})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestKeepScrollingUntilStop(t *testing.T) {
	r := scrollRig(t)
	r.p.SetScroll(handsfree.ScrollConfig{Interval: 2 * time.Millisecond})
	r.submit(core.TriggerWake, "Footman, keep scrolling")
	// The command returned (it does not block), a run is going, and keys keep coming.
	if !r.p.ScrollActive() {
		t.Fatal("no run after keep scrolling")
	}
	if r.p.ScrollContext() == nil {
		t.Error("no follow-up context while scrolling")
	}
	waitFor(t, "several steps", func() bool { return len(r.input().Keys()) >= 5 })
	for _, k := range r.input().Keys() {
		if k != "Down" {
			t.Fatalf("pressed %q", k)
		}
	}
	// A bare "stop" ends the run and is not media pause.
	r.submit(core.TriggerWake, "Footman, stop")
	if r.p.ScrollActive() {
		t.Error("still scrolling after stop")
	}
	waitFor(t, "quiet", func() bool {
		n := len(r.input().Keys())
		time.Sleep(20 * time.Millisecond)
		return n == len(r.input().Keys())
	})
	if c := r.plat.Controls(); len(c) != 0 {
		t.Errorf("stop paused media: %v", c)
	}
	if r.p.ScrollContext() != nil {
		t.Error("context left open")
	}
	// With the run over, "stop" is pause again.
	r.submit(core.TriggerWake, "Footman, stop")
	equal(t, "controls", r.plat.Controls(), []string{"media pause"})
}

func TestKeepScrollingUpAndMaxDuration(t *testing.T) {
	r := scrollRig(t)
	r.p.SetScroll(handsfree.ScrollConfig{Interval: 2 * time.Millisecond, Max: 40 * time.Millisecond})
	r.submit(core.TriggerWake, "Footman, keep scrolling up")
	waitFor(t, "the limit", func() bool { return !r.p.ScrollActive() })
	if len(r.input().Keys()) == 0 {
		t.Error("no steps")
	}
	for _, k := range r.input().Keys() {
		if k != "Up" {
			t.Fatalf("pressed %q", k)
		}
	}
}

func TestBreakGlassEndsKeepScrolling(t *testing.T) {
	r := scrollRig(t)
	r.p.SetScroll(handsfree.ScrollConfig{Interval: 2 * time.Millisecond})
	r.submit(core.TriggerWake, "Footman, keep scrolling down")
	waitFor(t, "steps", func() bool { return len(r.input().Keys()) >= 2 })
	r.p.Stop()
	if r.p.ScrollActive() {
		t.Error("still scrolling after the break-glass stop")
	}
}

func TestKeepScrollingInTerminalUsesScrollbackKeys(t *testing.T) {
	r := scrollRig(t)
	r.input().Terminal = true
	r.p.SetScroll(handsfree.ScrollConfig{Interval: 2 * time.Millisecond, Max: 30 * time.Millisecond})
	r.submit(core.TriggerWake, "Footman, keep scrolling")
	waitFor(t, "end", func() bool { return !r.p.ScrollActive() })
	for _, k := range r.input().Keys() {
		if k != "Shift+PageDown" {
			t.Fatalf("pressed %q in a terminal", k)
		}
	}
}

func TestScrollDeniedChordNotSent(t *testing.T) {
	r := scrollRig(t)
	r.p.SetKeys(core.KeysConfig{Deny: []string{"PageDown"}})
	r.submit(core.TriggerWake, "Footman, page down")
	if k := r.input().Keys(); len(k) != 0 {
		t.Errorf("pressed %v", k)
	}
	if s := spoken(r.tts); len(s) != 1 || !strings.HasPrefix(s[0], "I never press") {
		t.Errorf("spoke %v", s)
	}
}
