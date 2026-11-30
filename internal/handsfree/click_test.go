package handsfree_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestParseClick(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want handsfree.ClickCommand
		ok   bool
	}{
		{"click Send", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "send"}, true},
		{"Click on the Send button.", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "send", Role: "button"}, true},
		{"press the Save button", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "save", Role: "button"}, true},
		{"please tap Next", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "next"}, true},
		{"focus the search box", handsfree.ClickCommand{Action: handsfree.ActFocus, Name: "search", Role: "box"}, true},
		{"click the second Reply", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "reply", Nth: 2}, true},
		{"click the last Reply button", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "reply", Role: "button", Nth: -1}, true},
		{"click the third button", handsfree.ClickCommand{Action: handsfree.ActClick, Role: "button", Nth: 3}, true},
		{"open the File menu", handsfree.ClickCommand{Action: handsfree.ActOpen, Name: "file", Role: "menu"}, true},
		{"choose Settings tab", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "settings", Role: "tab"}, true},
		{"tick Remember me", handsfree.ClickCommand{Action: handsfree.ActTick, Name: "remember me"}, true},
		{"untick the remember me check box", handsfree.ClickCommand{Action: handsfree.ActUntick, Name: "remember me", Role: "check box"}, true},
		{"click Menu", handsfree.ClickCommand{Action: handsfree.ActClick, Name: "menu"}, true},
		// Not clicks: ordinary words, answers, the overlay, apps.
		{"open Firefox", handsfree.ClickCommand{}, false},
		{"open the link", handsfree.ClickCommand{}, false},
		{"focus Firefox", handsfree.ClickCommand{}, false},
		{"check the weather", handsfree.ClickCommand{}, false},
		{"tick the remember me button", handsfree.ClickCommand{}, false},
		{"click the second one", handsfree.ClickCommand{}, false},
		{"click it", handsfree.ClickCommand{}, false},
		{"click number 7", handsfree.ClickCommand{}, false},
		{"click", handsfree.ClickCommand{}, false},
		{"press coverage of the election", handsfree.ClickCommand{}, false},
		{"hit the road", handsfree.ClickCommand{}, false},
		{"tap water is safe", handsfree.ClickCommand{}, false},
		{"what is the capital of France", handsfree.ClickCommand{}, false},
	} {
		got, ok := handsfree.ParseClick(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseClick(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// Key chords win only when the whole rest of the phrase is keys.
func TestPressVersusClick(t *testing.T) {
	for _, tc := range []struct {
		in    string
		chord bool
	}{
		{"press control T", true},
		{"press tab", true},
		{"press escape", true},
		{"press down five times", true},
		{"press the Save button", false},
		{"press Send", false},
		{"press the Tab button", false},
	} {
		_, err := handsfree.ParseCommand(tc.in)
		if (err == nil) != tc.chord {
			t.Errorf("ParseCommand(%q): err = %v, want chord %v", tc.in, err, tc.chord)
		}
		if !tc.chord {
			if _, ok := handsfree.ParseClick(tc.in); !ok {
				t.Errorf("%q is not a click either", tc.in)
			}
		}
	}
}

func TestRiskyLabels(t *testing.T) {
	var none handsfree.RiskyLabels
	for label, want := range map[string]handsfree.Risk{
		"Send": handsfree.RiskOutward, "Send later": handsfree.RiskOutward, "Submit order": handsfree.RiskOutward,
		"Pay now": handsfree.RiskOutward, "Share": handsfree.RiskOutward,
		"Delete": handsfree.RiskDestructive, "Empty Trash": handsfree.RiskDestructive,
		"Delete and send": handsfree.RiskDestructive, "Reset": handsfree.RiskDestructive,
		"Resend": handsfree.RiskNone, "Sender": handsfree.RiskNone, "Save": handsfree.RiskNone, "Reply": handsfree.RiskNone,
		"Empty": handsfree.RiskNone, "": handsfree.RiskNone,
	} {
		if got := none.Classify(label); got != want {
			t.Errorf("Classify(%q) = %v, want %v", label, got, want)
		}
	}
	custom := handsfree.RiskyLabels{Outward: []string{"envoyer"}, Destructive: []string{}}
	if custom.Classify("Envoyer") != handsfree.RiskOutward || custom.Classify("Delete") != handsfree.RiskNone || custom.Classify("Send") != handsfree.RiskNone {
		t.Error("a custom list replaces the default, and an empty one turns a class off")
	}
}

type clickRig struct {
	t    *testing.T
	p    *fake.Platform
	e    *handsfree.ClickEngine
	env  handsfree.ClickEnv
	ask  []handsfree.ClickConfirmation
	yes  bool
	now  time.Time
	vars map[string]platform.ElementRef
}

const clickWin = "Compose - Mail"

func newClickRig(t *testing.T) *clickRig {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r := &clickRig{t: t, p: p, e: handsfree.NewClickEngine(), yes: true, now: time.Unix(1_000_000, 0), vars: map[string]platform.ElementRef{}}
	r.env = handsfree.ClickEnv{
		A11y: p,
		Confirm: func(_ context.Context, c handsfree.ClickConfirmation) (bool, error) {
			r.ask = append(r.ask, c)
			return r.yes, nil
		},
		Now: func() time.Time { return r.now },
	}
	p.A11y.ActivateWindow(clickWin, "mail")
	return r
}

const shown = platform.StateShowing | platform.StateEnabled | platform.StateFocusable

// add puts an element in the compose window.
func (r *clickRig) add(role platform.Role, name string, caps platform.Capability, actions ...string) platform.ElementRef {
	ref := r.p.A11y.Add(fake.ElementSpec{App: "mail", Window: clickWin, Role: role, Name: name, States: shown, Caps: caps,
		Bounds: platform.Rect{X: 1, Y: len(r.vars) + 1, W: 50, H: 20}, Actions: actions})
	r.vars[name+string(ref)] = ref
	return ref
}

func (r *clickRig) button(name string) platform.ElementRef {
	return r.add(platform.RoleButton, name, platform.CapAction|platform.CapComponent, "click")
}

func (r *clickRig) do(phrase string) handsfree.EditReply {
	r.t.Helper()
	cmd, ok := handsfree.ParseClick(phrase)
	if !ok {
		r.t.Fatalf("%q is not a click", phrase)
	}
	rep, err := r.e.Do(context.Background(), r.env, cmd)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

func (r *clickRig) answer(phrase string) handsfree.EditReply {
	r.t.Helper()
	rp, ok := handsfree.ParseReply(phrase)
	if !ok {
		r.t.Fatalf("%q is not a reply", phrase)
	}
	rep, handled, err := r.e.Answer(context.Background(), r.env, rp)
	if err != nil || !handled {
		r.t.Fatalf("Answer(%q): handled %v, err %v", phrase, handled, err)
	}
	return rep
}

// did returns the Do and Focus calls the fake received.
func (r *clickRig) did() []string {
	var out []string
	for _, c := range r.p.A11y.Calls() {
		if strings.HasPrefix(c, "Do ") || strings.HasPrefix(c, "Focus ") {
			out = append(out, c)
		}
	}
	return out
}

func TestClickSingleMatch(t *testing.T) {
	r := newClickRig(t)
	save := r.button("Save")
	r.button("Cancel")
	if rep := r.do("click the Save button"); rep.Say != "Clicked Save." || rep.Safe != "Clicked a button." || rep.Refused {
		t.Errorf("reply %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(save) + " click"}) {
		t.Errorf("calls %v", got)
	}
	if len(r.ask) != 0 {
		t.Errorf("asked about Save: %+v", r.ask)
	}
	// Speech-tolerant: number words are digits.
	r.button("Page 2")
	if rep := r.do("click page two"); rep.Say != "Clicked Page 2." {
		t.Errorf("speech tier: %+v", rep)
	}
}

func TestClickRoleFilter(t *testing.T) {
	r := newClickRig(t)
	r.add(platform.RoleLink, "Help", platform.CapAction, "click")
	btn := r.button("Help")
	if rep := r.do("click the Help button"); rep.Say != "Clicked Help." {
		t.Errorf("reply %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(btn) + " click"}) {
		t.Errorf("the button was not chosen: %v", got)
	}
	// Without the role word the two tie.
	if rep := r.do("click Help"); !rep.Asks || rep.Matches != 2 {
		t.Errorf("Help without a role: %+v", rep)
	}
	// A link styled as a button still matches when nothing of that role does.
	r2 := newClickRig(t)
	r2.add(platform.RoleLink, "Learn more", platform.CapAction, "click")
	if rep := r2.do("click the learn more button"); rep.Say != "Clicked Learn more." {
		t.Errorf("fallback: %+v", rep)
	}
}

// The done-when of #118: Send and Send later ask which, "the second one"
// clicks the right one, and Send asks first because its label is risky.
func TestClickTieThenSecondOne(t *testing.T) {
	r := newClickRig(t)
	r.button("Send")
	later := r.button("Send later")
	rep := r.do("click Send")
	if rep.Say != "Send, or Send later?" || !rep.Asks || rep.Matches != 2 {
		t.Fatalf("tie: %+v", rep)
	}
	if strings.Contains(rep.Safe, "Send") {
		t.Errorf("the safe line quotes the screen: %q", rep.Safe)
	}
	if c := r.e.ContextAt(r.now); c == nil || c.Name() != "candidates" || !c.Accepts("the second one") || c.Accepts("yes") || c.Accepts("next") {
		t.Errorf("context %+v", c)
	}
	if len(r.did()) != 0 {
		t.Fatalf("acted before the answer: %v", r.did())
	}
	rep = r.answer("the second one")
	if rep.Say != "Clicked Send later." {
		t.Errorf("answer: %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(later) + " click"}) {
		t.Errorf("calls %v", got)
	}
	if len(r.ask) != 1 || r.ask[0].Risk != handsfree.RiskOutward || r.ask[0].Label != "Send later" || r.ask[0].App != "mail" {
		t.Errorf("confirmation %+v", r.ask)
	}
	if r.e.ContextAt(r.now) != nil {
		t.Error("the list stayed open")
	}
}

func TestClickTieSameName(t *testing.T) {
	r := newClickRig(t)
	first := r.button("Reply")
	second := r.button("Reply")
	rep := r.do("click Reply")
	if rep.Say != "Two Reply buttons. The first one or the second one?" {
		t.Errorf("tie: %q", rep.Say)
	}
	r.answer("the last one")
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(second) + " click"}) {
		t.Errorf("last: %v", got)
	}
	// "click the second Reply" needs no question.
	if rep := r.do("click the first Reply"); rep.Say != "Clicked Reply." {
		t.Errorf("first: %+v", rep)
	}
	if got := r.did(); got[len(got)-1] != "Do "+string(first)+" click" {
		t.Errorf("first: %v", got)
	}
	if rep := r.do("click the third Reply"); !rep.Refused || rep.Say != "There are only two." {
		t.Errorf("third: %+v", rep)
	}
	// An out of range answer keeps the question open.
	r.do("click Reply")
	if rep := r.answer("the fifth one"); !rep.Asks || !strings.HasPrefix(rep.Say, "There are only two.") {
		t.Errorf("fifth: %+v", rep)
	}
	if rep := r.answer("cancel"); rep.Say != "OK." || r.e.ContextAt(r.now) != nil {
		t.Errorf("cancel: %+v", rep)
	}
}

func TestClickListExpires(t *testing.T) {
	r := newClickRig(t)
	r.button("Reply")
	r.button("Reply all")
	r.do("click Reply")
	if r.e.ContextAt(r.now.Add(handsfree.DefaultPendingTTL-time.Second)) == nil {
		t.Error("closed early")
	}
	r.now = r.now.Add(handsfree.DefaultPendingTTL + time.Second)
	if _, handled, _ := r.e.Answer(context.Background(), r.env, handsfree.Reply{Kind: handsfree.ReplyNth, N: 1}); handled {
		t.Error("answered after expiry")
	}
}

func TestClickRiskyAsksFirst(t *testing.T) {
	r := newClickRig(t)
	send := r.button("Send")
	del := r.button("Delete")

	r.yes = false
	if rep := r.do("click Send"); !rep.Refused || rep.Say != "OK, I didn't click it." {
		t.Errorf("no: %+v", rep)
	}
	if len(r.did()) != 0 || len(r.ask) != 1 || r.ask[0].Risk != handsfree.RiskOutward {
		t.Errorf("after no: did %v, asked %+v", r.did(), r.ask)
	}
	r.yes = true
	r.do("click Send")
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(send) + " click"}) {
		t.Errorf("after yes: %v", got)
	}
	r.do("click Delete")
	if len(r.ask) != 3 || r.ask[2].Risk != handsfree.RiskDestructive || r.ask[2].Action != handsfree.ActClick {
		t.Errorf("delete asked %+v", r.ask)
	}
	if got := r.did(); got[len(got)-1] != "Do "+string(del)+" click" {
		t.Errorf("delete: %v", got)
	}
	// Focus is never risky.
	n := len(r.ask)
	r.add(platform.RoleTextField, "Send to", platform.CapComponent)
	if rep := r.do("focus the send to field"); rep.Say != "Focused Send to." || len(r.ask) != n {
		t.Errorf("focus: %+v, asked %d", rep, len(r.ask)-n)
	}
	// With nobody to ask, a risky click is refused.
	r.env.Confirm = nil
	if rep := r.do("click Delete"); !rep.Refused || len(r.did()) != 3 {
		t.Errorf("no confirmer: %+v", rep)
	}
	// A listed label that is not in the default list is Act.
	r.button("Archive")
	r.env.Config.Risky = handsfree.RiskyLabels{Destructive: []string{"archive"}}
	r.env.Confirm = func(_ context.Context, c handsfree.ClickConfirmation) (bool, error) {
		r.ask = append(r.ask, c)
		return true, nil
	}
	r.do("click Archive")
	if last := r.ask[len(r.ask)-1]; last.Risk != handsfree.RiskDestructive || last.Label != "Archive" {
		t.Errorf("custom: %+v", last)
	}
}

func TestClickFuzzyAsks(t *testing.T) {
	r := newClickRig(t)
	save := r.button("Settings")
	rep := r.do("click sertings")
	if rep.Say != "Did you mean Settings?" || !rep.Asks {
		t.Fatalf("fuzzy: %+v", rep)
	}
	if len(r.did()) != 0 {
		t.Fatal("clicked a fuzzy match without a yes")
	}
	if c := r.e.ContextAt(r.now); c == nil || c.Name() != "confirm" || !c.Accepts("yes") || c.Accepts("the second one") {
		t.Errorf("context %+v", c)
	}
	r.answer("yes")
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(save) + " click"}) {
		t.Errorf("after yes: %v", got)
	}
	r.do("click sertings")
	if rep := r.answer("no"); rep.Say != "OK." || len(r.did()) != 1 {
		t.Errorf("no: %+v", rep)
	}
}

func TestClickSensitiveAndDenied(t *testing.T) {
	r := newClickRig(t)
	r.p.A11y.Add(fake.ElementSpec{App: "mail", Window: clickWin, Role: platform.RoleTextField, Name: "Password", States: shown,
		Caps: platform.CapComponent, Sensitive: true})
	r.p.A11y.Add(fake.ElementSpec{App: "mail", Window: clickWin, Role: platform.RolePassword, Name: "Unlock", States: shown, Caps: platform.CapComponent})
	r.button("Save")
	if rep := r.do("focus the password box"); !rep.Refused || rep.Say != "I can't find that here." {
		t.Errorf("password: %+v", rep)
	}
	if len(r.did()) != 0 {
		t.Errorf("acted: %v", r.did())
	}
	// The guard drops a secret-sounding name and a denied app, even where the
	// platform did not flag them.
	r.button("Show PIN")
	r.env.Guard = clickGuard{}
	if rep := r.do("click show pin"); !rep.Refused || len(r.did()) != 0 {
		t.Errorf("guarded: %+v", rep)
	}
	r2 := newClickRig(t)
	r2.env.Guard = clickGuard{apps: []string{"mail"}}
	r2.button("Save")
	if rep := r2.do("click Save"); !rep.Refused || rep.Say != "I leave that window alone." || len(r2.did()) != 0 {
		t.Errorf("denied app: %+v", rep)
	}
	// A terminal's controls are never clicked.
	r3 := newClickRig(t)
	r3.env.IsTerminal = func(app, _ string) bool { return app == "mail" }
	r3.button("Save")
	if rep := r3.do("click Save"); !rep.Refused || len(r3.did()) != 0 {
		t.Errorf("terminal: %+v", rep)
	}
}

type clickGuard struct{ apps []string }

func (g clickGuard) SensitiveElement(app, _, name string) bool {
	return slices.Contains(g.apps, app) || strings.Contains(strings.ToLower(name), "pin")
}
func (g clickGuard) SensitiveWindow(app, _ string) bool { return slices.Contains(g.apps, app) }

// An element that went away, or changed, between the question and the answer is
// not clicked.
func TestClickStaleElement(t *testing.T) {
	r := newClickRig(t)
	r.button("Reply")
	gone := r.button("Reply all")
	r.do("click Reply")
	r.p.A11y.Remove(gone)
	if rep := r.answer("the second one"); !rep.Refused || rep.Say != "That control is gone. Say it again." {
		t.Errorf("gone: %+v", rep)
	}
	if len(r.did()) != 0 {
		t.Errorf("acted: %v", r.did())
	}

	r = newClickRig(t)
	r.button("Reply")
	r.button("Reply all")
	r.do("click Reply")
	r.p.A11y.ActivateWindow("Other", "mail") // the window changed: nothing there now
	if rep := r.do("click Reply"); !rep.Refused {
		t.Errorf("other window: %+v", rep)
	}
}

func TestClickNoActionAndFocusFallback(t *testing.T) {
	r := newClickRig(t)
	r.add(platform.RoleButton, "Mystery", platform.CapComponent) // no action
	if rep := r.do("click Mystery"); !rep.Refused || !strings.Contains(rep.Say, "show numbers") {
		t.Errorf("no action: %+v", rep)
	}
	field := r.add(platform.RoleTextField, "Search", platform.CapComponent|platform.CapText)
	if rep := r.do("click the search box"); rep.Say != "Focused Search." {
		t.Errorf("click on a field: %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Focus " + string(field)}) {
		t.Errorf("calls %v", got)
	}
	if rep := r.do("click Nothing"); !rep.Refused || rep.Say != "I can't find that here." {
		t.Errorf("missing: %+v", rep)
	}
	empty := newClickRig(t)
	if rep := empty.do("click Save"); !rep.Refused || rep.Say != "I can't see anything to click here." {
		t.Errorf("empty window: %+v", rep)
	}
}

func TestClickTick(t *testing.T) {
	r := newClickRig(t)
	box := r.add(platform.RoleCheckBox, "Remember me", platform.CapAction, "toggle")
	if rep := r.do("tick remember me"); rep.Say != "Ticked Remember me." {
		t.Errorf("tick: %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(box) + " toggle"}) {
		t.Errorf("calls %v", got)
	}
	if rep := r.do("untick remember me"); rep.Say != "Remember me is already unticked." {
		t.Errorf("untick of an unchecked box: %+v", rep)
	}
	if len(r.did()) != 1 {
		t.Errorf("toggled twice: %v", r.did())
	}
}

func TestClickBounds(t *testing.T) {
	r := newClickRig(t)
	r.p.A11y.Cost = 100 * time.Millisecond
	for _, n := range []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot"} {
		r.button(n)
	}
	r.env.Config.Max = 3
	if rep := r.do("click Foxtrot"); !rep.Refused || !strings.Contains(rep.Say, "first controls") {
		t.Errorf("truncated: %+v", rep)
	}
}
