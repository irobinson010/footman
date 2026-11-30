package core_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/plugins"
)

const clickWindow = "Compose - Mail"

type clickRig struct {
	*rig
	conf *askRecorder
	n    int
}

func newClickRig(t *testing.T, answer bool) *clickRig {
	t.Helper()
	conf := &askRecorder{answer: answer}
	r := newRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	r.plat.A11y.ActivateWindow(clickWindow, "mail")
	return &clickRig{rig: r, conf: conf}
}

func (c *clickRig) button(name string) platform.ElementRef {
	c.n++
	return c.plat.A11y.Add(pfake.ElementSpec{App: "mail", Window: clickWindow, Role: platform.RoleButton, Name: name,
		States: platform.StateShowing | platform.StateEnabled | platform.StateFocusable,
		Caps:   platform.CapAction | platform.CapComponent, Bounds: platform.Rect{X: 1, Y: c.n, W: 40, H: 10}, Actions: []string{"click"}})
}

func (c *clickRig) say(s string) string {
	c.t.Helper()
	n := len(spoken(c.tts))
	c.submit(core.TriggerWake, "Footman, "+s)
	return strings.Join(spoken(c.tts)[n:], " ")
}

func (c *clickRig) follow(s string) string {
	c.t.Helper()
	n := len(spoken(c.tts))
	c.submit(core.TriggerFollowUp, s)
	return strings.Join(spoken(c.tts)[n:], " ")
}

func (c *clickRig) clicks() []string {
	var out []string
	for _, call := range c.plat.A11y.Calls() {
		if strings.HasPrefix(call, "Do ") || strings.HasPrefix(call, "Focus ") {
			out = append(out, call)
		}
	}
	return out
}

func (c *clickRig) noAI() {
	c.t.Helper()
	if n := len(c.ai.Requests()); n != 0 {
		c.t.Errorf("the AI was asked %d times", n)
	}
}

// The done-when of #118 from utterance to click: Send and Send later ask which,
// "the second one" (no wake word) clicks the right one after asking about the
// risky label.
func TestClickAcceptanceScript(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Send")
	later := r.button("Send later")
	r.button("Save draft")

	if got := r.say("click Send"); got != "Send, or Send later?" {
		t.Errorf("tie: %q", got)
	}
	if len(r.clicks()) != 0 {
		t.Fatal("clicked before the answer")
	}
	if c := r.p.ClickContext(); c == nil || !c.Accepts("the second one") {
		t.Errorf("click context %+v", c)
	}
	if got := r.follow("the second one"); got != "Clicked Send later." {
		t.Errorf("answer: %q", got)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(later) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	reqs := r.conf.requests()
	if len(reqs) != 1 || reqs[0].Level != plugins.Outward || reqs[0].ClickOnly || reqs[0].Question != "Click Send later in mail?" {
		t.Fatalf("requests %+v", reqs)
	}
	if !strings.Contains(reqs[0].Detail, "drives the screen") || !strings.Contains(reqs[0].Detail, "Send later") {
		t.Errorf("detail %q", reqs[0].Detail)
	}

	// An ordinary label needs no question.
	if got := r.say("press the Save draft button"); got != "Clicked Save draft." || len(r.conf.requests()) != 1 {
		t.Errorf("save: %q", got)
	}
	if r.p.ClickContext() != nil {
		t.Error("the click context stayed open")
	}
	r.noAI()
}

func TestClickRiskyNoAndDelete(t *testing.T) {
	r := newClickRig(t, false)
	r.button("Send")
	r.button("Delete")
	r.say("click Send")
	r.say("click Delete")
	if len(r.clicks()) != 0 {
		t.Errorf("clicked after a no: %v", r.clicks())
	}
	reqs := r.conf.requests()
	if len(reqs) != 2 || reqs[0].Level != plugins.Outward || reqs[1].Level != plugins.Destructive || !reqs[1].ClickOnly {
		t.Fatalf("requests %+v", reqs)
	}
	r.noAI()
}

func TestClickSameNameOrdinal(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Reply")
	second := r.button("Reply")
	if got := r.say("click the second Reply"); got != "Clicked Reply." {
		t.Errorf("second: %q", got)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(second) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	if got := r.say("click Reply"); got != "Two Reply buttons. The first one or the second one?" {
		t.Errorf("tie: %q", got)
	}
	r.follow("cancel")
	if r.p.ClickContext() != nil {
		t.Error("cancel left it open")
	}
}

// "press control T" is a key chord, and "press the Save button" is a click.
func TestPressVersusClickOrdering(t *testing.T) {
	r := newClickRig(t, true)
	save := r.button("Save")
	r.button("Tab")
	r.say("press control T")
	r.say("press tab")
	equal(t, "keys", r.input().Keys(), []string{"Ctrl+T", "Tab"})
	if len(r.clicks()) != 0 {
		t.Fatalf("a chord clicked: %v", r.clicks())
	}
	if got := r.say("press the Save button"); got != "Clicked Save." {
		t.Errorf("click: %q", got)
	}
	equal(t, "keys", r.input().Keys(), []string{"Ctrl+T", "Tab"})
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(save) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	r.noAI()
}

// Ordinary talk and open-an-app phrases still go where they went.
func TestClickLeavesOtherPhrasesAlone(t *testing.T) {
	for _, say := range []string{"press coverage of the election", "check the weather"} {
		r := newClickRig(t, true)
		r.button("Save")
		r.ai.Queue(lfake.Reply{Text: "Okay."})
		r.say(say)
		if len(r.clicks()) != 0 || len(r.ai.Requests()) != 1 {
			t.Errorf("%q: clicks %v, AI asked %d times", say, r.clicks(), len(r.ai.Requests()))
		}
	}
	r := newClickRig(t, true)
	r.button("Firefox")
	r.say("open Firefox")
	if len(r.clicks()) != 0 || len(r.plat.Launcher().(*pfake.Launcher).Opened()) != 1 {
		t.Errorf("open Firefox: clicks %v", r.clicks())
	}
}

func TestClickOpenMenu(t *testing.T) {
	r := newClickRig(t, true)
	r.plat.A11y.Add(pfake.ElementSpec{App: "mail", Window: clickWindow, Role: platform.RoleMenu, Name: "File",
		States: platform.StateShowing | platform.StateEnabled, Caps: platform.CapAction, Actions: []string{"click"}})
	if got := r.say("open the File menu"); got != "Opened File." {
		t.Errorf("open: %q", got)
	}
	if len(r.plat.Launcher().(*pfake.Launcher).Opened()) != 0 {
		t.Error("it launched an app")
	}
}

func TestUIClickTool(t *testing.T) {
	call := func(args string) lfake.Reply {
		return lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "c1", Name: core.UIClickTool, Args: json.RawMessage(args)}}}
	}
	r := newClickRig(t, true)
	save := r.button("Save")
	r.ai.Queue(call(`{"name":"Save","role":"button"}`), lfake.Reply{Text: "Done."})
	r.submit(core.TriggerWake, "Footman, save my draft")
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(save) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	// The result the AI sees carries no element name.
	msgs := r.ai.Requests()[1].Messages
	if res := msgs[len(msgs)-1]; res.IsError || strings.Contains(res.Text, "Save") {
		t.Errorf("tool result %+v", res)
	}

	// A risky label asks, even from the AI; a no is an error result.
	r = newClickRig(t, false)
	r.button("Send")
	r.ai.Queue(call(`{"name":"Send"}`), lfake.Reply{Text: "Not sent."})
	r.submit(core.TriggerWake, "Footman, email it")
	if len(r.clicks()) != 0 || len(r.conf.requests()) != 1 {
		t.Errorf("clicks %v, requests %d", r.clicks(), len(r.conf.requests()))
	}
	msgs = r.ai.Requests()[1].Messages
	if res := msgs[len(msgs)-1]; !res.IsError {
		t.Errorf("tool result %+v, want an error", res)
	}
}

// What reaches the action log of a click is the operation and the place, never
// the element's name.
func TestClickLogArgsDropTheName(t *testing.T) {
	got := permissions.ScreenLogArgs(json.RawMessage(`{"action":"click","name":"Send later","role":"button","app":"mail","window":"Compose - Mail"}`))
	if strings.Contains(got, "Send") || strings.Contains(got, "Compose") || !strings.Contains(got, "click") {
		t.Errorf("log args %q", got)
	}
}
