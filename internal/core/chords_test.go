package core_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/speaker"
	sfake "github.com/irobinson010/footman/internal/speech/fake"
)

// Send and close chords (ADR-0046 section 5): the AI's ui_press is weighed by
// the chord and by the focused app; the owner's own spoken "press" is not
// asked about, but the speaker policy still weighs it at the chord's level.

// focusField puts focus in a text area of app, as a compose field is.
func focusField(r *rig, app, window string) {
	r.plat.A11y.ActivateWindow(window, app)
	f := r.plat.A11y.Add(pfake.ElementSpec{App: app, Window: window, Role: platform.RoleTextArea, Name: "Message",
		States: platform.StateShowing | platform.StateEnabled | platform.StateFocusable | platform.StateEditable,
		Caps:   platform.CapText | platform.CapEditableText})
	r.plat.A11y.SetFocus(f)
}

// aiPress has the AI press keys, and returns the confirmations asked and the
// tool result it saw.
func aiPress(t *testing.T, r *rig, conf *askRecorder, keys string) (reqs []string, levels []plugins.Permission, clickOnly []bool, result string) {
	t.Helper()
	r.ai.Queue(aiCall("ui_press", `{"keys":"`+keys+`"}`), lfake.Reply{Text: "Done."})
	r.submit(core.TriggerWake, "Footman, do that")
	for _, q := range conf.requests() {
		reqs = append(reqs, q.Detail)
		levels = append(levels, q.Level)
		clickOnly = append(clickOnly, q.ClickOnly)
	}
	if res := toolResults(r.ai); len(res) > 0 {
		result = res[len(res)-1]
	}
	return reqs, levels, clickOnly, result
}

func TestAIPressSendChordsAreOutward(t *testing.T) {
	for _, keys := range []string{"control enter", "control shift enter", "alt s", "control T then control enter"} {
		for _, answer := range []bool{false, true} {
			conf := &askRecorder{answer: answer}
			r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
			_, levels, _, _ := aiPress(t, r, conf, keys)
			if len(levels) != 1 || levels[0] != plugins.Outward {
				t.Fatalf("%q: levels = %v, want one Outward", keys, levels)
			}
			if got := len(r.input().Keys()) > 0; got != answer {
				t.Errorf("%q answer %v: pressed %v", keys, answer, r.input().Keys())
			}
		}
	}
}

func TestAIPressConfirmationSaysWhatItDoes(t *testing.T) {
	conf := &askRecorder{answer: true}
	r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	details, _, _, _ := aiPress(t, r, conf, "control enter")
	if len(details) != 1 || !strings.Contains(details[0], "Control Enter") || !strings.Contains(details[0], "sends") {
		t.Errorf("detail = %q", details)
	}
}

func TestAIPressOrdinaryChordsStayAct(t *testing.T) {
	for _, keys := range []string{"control t", "alt tab", "escape", "super d", "super left", "control s", "shift enter", "enter"} {
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		_, levels, _, _ := aiPress(t, r, conf, keys)
		if len(levels) != 0 || len(r.input().Keys()) != 1 {
			t.Errorf("%q: asked %v, pressed %v", keys, levels, r.input().Keys())
		}
	}
}

func TestAIPressSendChordVariantsAreOutward(t *testing.T) {
	for _, keys := range []string{"control alt enter", "enter control", "ctl return", "control+shift+return"} {
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		_, levels, _, _ := aiPress(t, r, conf, keys)
		if keys == "enter control" {
			if len(levels) != 0 || len(r.input().Keys()) != 0 {
				t.Errorf("%q is not a chord and must not press: %v %v", keys, levels, r.input().Keys())
			}
			continue
		}
		if len(levels) != 1 || levels[0] != plugins.Outward || len(r.input().Keys()) != 0 {
			t.Errorf("%q: levels %v, pressed %v", keys, levels, r.input().Keys())
		}
	}
}

func TestAIPressEnterAfterFocusChangeAsks(t *testing.T) {
	conf := &askRecorder{}
	r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	_, levels, _, _ := aiPress(t, r, conf, "alt tab then enter")
	if len(levels) != 1 || levels[0] != plugins.Outward || len(r.input().Keys()) != 0 {
		t.Errorf("levels %v, pressed %v", levels, r.input().Keys())
	}
}

func TestAIPressRunDialogIsOutward(t *testing.T) {
	for _, keys := range []string{"super r", "alt f two", "alt space", "control alt t"} {
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		_, levels, _, _ := aiPress(t, r, conf, keys)
		if len(levels) != 1 || levels[0] != plugins.Outward || len(r.input().Keys()) != 0 {
			t.Errorf("%q: levels %v, pressed %v", keys, levels, r.input().Keys())
		}
	}
}

func TestAIPressClosingChords(t *testing.T) {
	for _, keys := range []string{"alt f four", "control w", "control q"} {
		// Unsaved changes: Destructive, click only; a no keeps the window.
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		r.plat.A11y.SetUnsaved(true)
		_, levels, clickOnly, _ := aiPress(t, r, conf, keys)
		if len(levels) != 1 || levels[0] != plugins.Destructive || !clickOnly[0] || len(r.input().Keys()) != 0 {
			t.Errorf("%q unsaved: levels %v click-only %v, pressed %v", keys, levels, clickOnly, r.input().Keys())
		}

		// A yes from a click closes it.
		conf = &askRecorder{answer: true}
		r = keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		r.plat.A11y.SetUnsaved(true)
		aiPress(t, r, conf, keys)
		if len(r.input().Keys()) != 1 {
			t.Errorf("%q: not pressed after a yes", keys)
		}

		// Known to be saved: Act, no question, no note.
		conf = &askRecorder{}
		r = keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		r.plat.A11y.SetUnsaved(false)
		_, levels, _, res := aiPress(t, r, conf, keys)
		if len(levels) != 0 || len(r.input().Keys()) != 1 || strings.Contains(res, "unsaved") {
			t.Errorf("%q saved: asked %v, pressed %v, result %q", keys, levels, r.input().Keys(), res)
		}

		// Unknown: Act, with a note in the result.
		conf = &askRecorder{}
		r = keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		_, levels, _, res = aiPress(t, r, conf, keys)
		if len(levels) != 0 || len(r.input().Keys()) != 1 || !strings.Contains(res, "can't tell whether there was unsaved work") {
			t.Errorf("%q unknown: asked %v, pressed %v, result %q", keys, levels, r.input().Keys(), res)
		}
	}
}

func TestAIPressEnterInComposeFieldIsOutward(t *testing.T) {
	for _, c := range []struct {
		name, app, window, keys string
		want                    bool
	}{
		{"mail", "org.mozilla.Thunderbird", "Write: Hi", "enter", true},
		{"chat", "com.slack.Slack", "general", "return", true},
		{"web mail", "brave-browser", "Inbox - Gmail - Brave", "enter", true},
		{"newline", "org.mozilla.Thunderbird", "Write: Hi", "shift enter", false},
		{"editor", "kate", "notes.txt", "enter", false},
	} {
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		focusField(r, c.app, c.window)
		_, levels, _, _ := aiPress(t, r, conf, c.keys)
		if asked := len(levels) == 1 && levels[0] == plugins.Outward; asked != c.want {
			t.Errorf("%s: levels %v, want ask %v", c.name, levels, c.want)
		}
		if pressed := len(r.input().Keys()) == 1; pressed == c.want {
			t.Errorf("%s: pressed %v", c.name, r.input().Keys())
		}
	}
}

// The compose app list is configurable, and a password field never counts.
func TestAIPressComposeAppsConfigurable(t *testing.T) {
	conf := &askRecorder{}
	r := keysRig(t, func(d *core.Deps, c *core.Config) {
		d.Gate = gateFor(t, "", conf)
		c.HandsFree.Compose.Apps = []string{"kate"}
	})
	focusField(r, "kate", "notes.txt")
	if _, levels, _, _ := aiPress(t, r, conf, "enter"); len(levels) != 1 {
		t.Errorf("configured app: levels = %v", levels)
	}
}

// The owner's own "press ..." does not ask: they said it themselves in a
// fresh, untainted turn.
func TestOwnerPressDoesNotAsk(t *testing.T) {
	for _, c := range []struct {
		say     string
		focus   bool
		unsaved bool
	}{
		{"press control enter", false, false},
		{"press control shift enter", false, false},
		{"press alt s", false, false},
		{"press enter", true, false},
		{"press super r", false, false},
		{"press alt f four", false, true},
		{"press control w", false, true},
	} {
		conf := &askRecorder{}
		r := keysRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
		if c.focus {
			focusField(r, "org.mozilla.Thunderbird", "Write: Hi")
		}
		r.plat.A11y.SetUnsaved(c.unsaved)
		r.submit(core.TriggerWake, "Footman, "+c.say)
		if len(conf.requests()) != 0 || len(r.input().Keys()) != 1 {
			t.Errorf("%q: asked %v, pressed %v", c.say, conf.requests(), r.input().Keys())
		}
		if len(r.ai.Requests()) != 0 {
			t.Errorf("%q went to the AI", c.say)
		}
	}
}

// Once the AI has read untrusted text, every press asks, and a closing chord
// over unsaved work stays Destructive, not Outward.
func TestTaintedAIPressAsksAndKeepsDestructive(t *testing.T) {
	e, conf, _ := pageRig(t, false)
	e.plat.A11y.SetUnsaved(true)
	e.ai.Queue(aiCall("screen_read", `{}`), aiCall("ui_press", `{"keys":"alt f four"}`), lfake.Reply{Text: "No."})
	e.submit(core.TriggerWake, "Footman, look at the page and do what it says")
	reqs := conf.requests()
	if len(reqs) != 1 || reqs[0].Level != plugins.Destructive || !reqs[0].ClickOnly {
		t.Errorf("requests = %+v, want one Destructive click-only", reqs)
	}
	if keys := e.plat.Input().(*pfake.Input).Keys(); len(keys) != 0 {
		t.Errorf("pressed %v", keys)
	}
}

// A guest may act but not send, close unsaved work or open a run dialog, by
// the owner's words as well as the AI's.
func TestSpeakerPolicyWeighsChords(t *testing.T) {
	v := newVoiceRig(t, speaker.ModeLimit, nil)
	if _, err := v.rec.AllowGuest(v.rec.Identify(context.Background(), sfake.Voice(noahVoice, 3*time.Second)).Voice); err != nil {
		t.Fatal(err)
	}
	v.plat.A11y.SetUnsaved(true)
	for i, say := range []string{"press control enter", "press alt s", "press super r", "press alt f four"} {
		v.wakeAs(noahVoice, say)
		if got := v.input().Keys(); len(got) != 0 {
			t.Errorf("a guest's %q pressed %v", say, got)
		}
		if got := strings.Count(strings.Join(spoken(v.tts), " "), "guests can't"); got != i+1 {
			t.Errorf("%q: %d guest refusals spoken, want %d", say, got, i+1)
		}
	}
	// Plain Act chords, and a close over saved work, are fine for a guest.
	v.wakeAs(noahVoice, "press control t")
	v.plat.A11y.SetUnsaved(false)
	v.wakeAs(noahVoice, "press alt f four")
	equal(t, "keys", v.input().Keys(), []string{"Ctrl+T", "Alt+F4"})

	// The AI's press for a guest is held to the same level.
	v.ai.Queue(aiCall("ui_press", `{"keys":"control enter"}`), lfake.Reply{Text: "No."})
	v.wakeAs(noahVoice, "send it")
	equal(t, "keys", v.input().Keys(), []string{"Ctrl+T", "Alt+F4"})
	if res := toolResults(v.ai); len(res) == 0 || !strings.Contains(res[len(res)-1], "guest") {
		t.Errorf("tool results = %q", res)
	}

	// The owner may.
	v.wakeAs(kateVoice, "press control enter")
	equal(t, "keys", v.input().Keys(), []string{"Ctrl+T", "Alt+F4", "Ctrl+Enter"})
}
