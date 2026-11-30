package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/plugins"
)

func (c *clickRig) badges() (platform.BadgeSet, bool) { return c.plat.Overlay().Last() }

// The done-when of #119 from utterance to click, on the fake: "show numbers"
// draws the badges, "click 2" with no wake word clicks the right one after
// asking about its risky label, and the numbers go away.
func TestNumbersAcceptanceScript(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Save draft")
	send := r.button("Send")
	r.button("Discard")

	if got := r.say("show numbers"); !strings.Contains(got, "Numbers are showing") {
		t.Fatalf("show: %q", got)
	}
	set, up := r.badges()
	if !up || len(set.Badges) != 3 {
		t.Fatalf("overlay %+v %v", set, up)
	}
	if c := r.p.NumbersContext(); c == nil || !c.Accepts("click 2") || !c.Accepts("seven") || c.Accepts("open firefox") {
		t.Errorf("numbers context %+v", c)
	}
	if got := r.follow("click 2"); got != "Clicked 2." {
		t.Errorf("click: %q", got)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(send) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	reqs := r.conf.requests()
	if len(reqs) != 1 || reqs[0].Level != plugins.Outward || reqs[0].ClickOnly {
		t.Fatalf("requests %+v", reqs)
	}
	if !strings.Contains(reqs[0].Detail, "drives the screen") || !strings.Contains(reqs[0].Detail, "number: 2") {
		t.Errorf("detail %q", reqs[0].Detail)
	}
	if _, up := r.badges(); up || r.p.NumbersContext() != nil {
		t.Error("numbers still showing after the click")
	}
	r.noAI()
}

func TestNumbersRiskyDeclined(t *testing.T) {
	r := newClickRig(t, false)
	r.button("Delete")
	r.say("show numbers")
	if got := r.follow("click 1"); got != "OK, I didn't click it." {
		t.Errorf("declined: %q", got)
	}
	if len(r.clicks()) != 0 {
		t.Errorf("clicked after a no: %v", r.clicks())
	}
	reqs := r.conf.requests()
	if len(reqs) != 1 || reqs[0].Level != plugins.Destructive || !reqs[0].ClickOnly {
		t.Fatalf("requests %+v", reqs)
	}
}

// While numbers show, a bare number, "number two" and "hide numbers" work
// with no wake word, and anything else ends the overlay and goes nowhere.
func TestNumbersFollowUpVocabulary(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	b := r.button("Cancel")
	r.say("show numbers")
	if got := r.follow("number two"); got != "Clicked 2." {
		t.Errorf("number two: %q", got)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(b) + " click"}) {
		t.Errorf("clicks %v", got)
	}

	r.say("show numbers")
	if got := r.follow("hide numbers"); got != "Numbers hidden." {
		t.Errorf("hide: %q", got)
	}
	if _, up := r.badges(); up {
		t.Error("still up after hide numbers")
	}

	r.say("show numbers")
	if got := r.follow("cancel"); got != "Numbers hidden." {
		t.Errorf("cancel: %q", got)
	}

	// Speech the overlay does not take is dropped by the context window
	// (ADR-0065), so the AI never hears it.
	r.say("show numbers")
	if c := r.p.NumbersContext(); c == nil || c.Accepts("what is the weather") || c.Accepts("yes") {
		t.Errorf("numbers context %+v", c)
	}
	r.noAI()
}

// Another command takes the numbers off the screen.
func TestNumbersHiddenByOtherCommand(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	r.say("show numbers")
	if _, up := r.badges(); !up {
		t.Fatal("not showing")
	}
	r.say("press escape")
	if _, up := r.badges(); up || r.p.NumbersContext() != nil {
		t.Error("numbers survive another command")
	}
	// ...but a click by name is another command too.
	r.say("show numbers")
	r.say("click Apply")
	if _, up := r.badges(); up {
		t.Error("numbers survive a click by name")
	}
}

func TestNumbersStopHides(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	r.say("show numbers")
	r.p.Stop()
	if _, up := r.badges(); up || r.p.NumbersContext() != nil {
		t.Error("break-glass stop left the numbers up")
	}
}

func TestNumbersWindowSwitchAndTimeout(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	r.say("show numbers")
	r.plat.A11y.ActivateWindow("Other - App", "other")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, up := r.badges(); !up {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, up := r.badges(); up {
		t.Error("window change left the numbers up")
	}
}

// The overlay is not there on a desktop without a layer shell: the reply says
// so and nothing is half done.
func TestNumbersUnsupportedDesktop(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	r.plat.Overlay().Err = platform.ErrUnsupported
	if got := r.say("show numbers"); !strings.Contains(got, "can't show numbers") {
		t.Errorf("unsupported: %q", got)
	}
	if r.p.NumbersContext() != nil {
		t.Error("a context opened with nothing on screen")
	}
}

// A sensitive element is never numbered, through the live guard.
func TestNumbersSkipsSensitive(t *testing.T) {
	r := newClickRig(t, true)
	r.button("Apply")
	r.plat.A11y.Add(pfake.ElementSpec{App: "mail", Window: clickWindow, Role: platform.RolePassword, Name: "Pin", States: platform.StateShowing | platform.StateEnabled,
		Caps: platform.CapComponent, Bounds: platform.Rect{X: 1, Y: 99, W: 40, H: 10}})
	r.say("show numbers")
	if set, _ := r.badges(); len(set.Badges) != 1 {
		t.Errorf("badges %+v", set.Badges)
	}
}
