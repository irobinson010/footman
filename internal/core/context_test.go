package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/speech"
)

// ctxRig is a follow-up rig with a mail window that has two buttons whose
// names tie ("Send" and "Send later").
type ctxRig struct {
	*followRig
	conf  *askRecorder
	later platform.ElementRef
}

func newCtxRig(t *testing.T, answer bool) *ctxRig {
	t.Helper()
	conf := &askRecorder{answer: answer}
	f := newFollowRig(t, func(d *core.Deps, _ *core.Config) { d.Gate = gateFor(t, "", conf) })
	f.plat.A11y.ActivateWindow(clickWindow, "mail")
	r := &ctxRig{followRig: f, conf: conf}
	n := 0
	add := func(name string) platform.ElementRef {
		n++
		return f.plat.A11y.Add(pfake.ElementSpec{App: "mail", Window: clickWindow, Role: platform.RoleButton, Name: name,
			States: platform.StateShowing | platform.StateEnabled | platform.StateFocusable,
			Caps:   platform.CapAction | platform.CapComponent, Bounds: platform.Rect{X: 1, Y: n, W: 40, H: 10}, Actions: []string{"click"}})
	}
	add("Send")
	r.later = add("Send later")
	return r
}

// open says "click Send", which asks "Send, or Send later?" and opens the
// window.
func (r *ctxRig) open() {
	r.command("click Send")
	r.awaitState(core.FollowUp)
	r.awaitTurnEnd()
	if got := spoken(r.tts); !slices.Equal(got, []string{"Send, or Send later?"}) {
		r.t.Fatalf("spoken %q", got)
	}
}

func (r *ctxRig) clicks() []string {
	var out []string
	for _, call := range r.plat.A11y.Calls() {
		if strings.HasPrefix(call, "Do ") {
			out = append(out, call)
		}
	}
	return out
}

func (r *ctxRig) heard() int { return len(r.stt.Inputs()) }

// The answer to the open candidate list needs no wake word, runs the click,
// and never reaches the AI.
func TestContextWindowAnswerWithoutWakeWord(t *testing.T) {
	r := newCtxRig(t, true)
	r.open()
	r.transcript("the second one")
	r.speak(2*time.Second, 3)
	tr := await(t, r.said, func(tr core.Transcript) bool { return tr.Text == "the second one" })
	if tr.Trigger != core.TriggerFollowUp {
		t.Errorf("trigger %v", tr.Trigger)
	}
	if out := r.awaitTurnEnd(); out.Err != "" || out.Handler != "click_reply" {
		t.Errorf("outcome %+v", out)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(r.later) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	if n := len(r.ai.Requests()); n != 0 {
		t.Errorf("the AI was asked %d times", n)
	}
	// The list is used up, so the window closes.
	r.awaitState(core.Idle)
}

// Speech the context does not accept is dropped silently and closes the
// window, and later speech still needs the wake word.
func TestContextWindowIgnoresOtherSpeech(t *testing.T) {
	for _, said := range []string{"what is the weather in Raleigh", "yes", "click the first one now"} {
		t.Run(said, func(t *testing.T) {
			r := newCtxRig(t, true)
			r.open()
			r.transcript(said)
			r.speak(2*time.Second, 3)
			r.awaitState(core.Idle)
			if n := len(r.ai.Requests()); n != 0 {
				t.Errorf("%q went to the AI", said)
			}
			if len(r.clicks()) != 0 {
				t.Errorf("clicked on %q: %v", said, r.clicks())
			}
			if got := spoken(r.tts); len(got) != 1 {
				t.Errorf("spoke %q", got)
			}
			// The window is closed: a valid answer now is not heard.
			r.transcript("the second one")
			r.speak(6*time.Second, 3)
			if r.heard() != 2 {
				t.Errorf("heard %d utterances, want 2", r.heard())
			}
			if len(r.clicks()) != 0 {
				t.Errorf("clicked after the window closed: %v", r.clicks())
			}
			// The list is still open for "Alfred, the second one".
			if r.p.ClickContext() == nil {
				t.Error("the context closed with the window")
			}
		})
	}
}

// Speech the speech-to-text is unsure of does not count.
func TestContextWindowNeedsConfidence(t *testing.T) {
	r := newCtxRig(t, true)
	r.open()
	r.stt.Queue(speech.Transcript{Text: "the second one", Language: "en", Confidence: 0.1})
	r.speak(2*time.Second, 3)
	r.awaitState(core.Idle)
	if len(r.clicks()) != 0 {
		t.Errorf("clicked on a doubtful transcript: %v", r.clicks())
	}
}

// A window that nobody answers closes after the timeout.
func TestContextWindowExpires(t *testing.T) {
	r := newCtxRig(t, true)
	r.open()
	if got := r.timers.lastAsked(); got < core.DefaultFollowUpTimeout {
		t.Errorf("window of %v", got)
	}
	r.timers.fireLast()
	r.awaitState(core.Idle)
	r.transcript("the second one")
	r.speak(30*time.Second, 3)
	if r.heard() != 1 || len(r.clicks()) != 0 {
		t.Errorf("heard %d, clicks %v", r.heard(), r.clicks())
	}
}

// Opening a new context closes the old one: the answer goes to the newest.
func TestContextNewestWins(t *testing.T) {
	r := newCtxRig(t, true)
	win := r.plat.Windows().(*pfake.Windows)
	win.Set([]platform.Window{w("1", "org.kde.konsole", "~"), w("2", "brave-browser", "Inbox"), w("3", "brave-browser", "Docs")}, "1")
	r.open()
	r.submit(core.TriggerWake, "Footman, switch to Brave")
	r.awaitState(core.FollowUp)
	if r.p.ClickContext() != nil {
		t.Error("the click list stayed open")
	}
	if c := r.p.WindowsContext(); c == nil || c.Name() != "candidates" {
		t.Fatalf("windows context %v", c)
	}
	r.transcript("the second one")
	r.speak(2*time.Second, 3)
	r.awaitState(core.Idle)
	if a, _ := win.Active(r.ctx()); a.ID != "3" {
		t.Errorf("active window %q", a.ID)
	}
	if len(r.clicks()) != 0 {
		t.Errorf("the old list answered: %v", r.clicks())
	}
}

// "Stop" and "never mind" close the window and the list, with no wake word.
func TestContextWindowStop(t *testing.T) {
	for _, said := range []string{"stop", "never mind", "cancel"} {
		t.Run(said, func(t *testing.T) {
			r := newCtxRig(t, true)
			r.open()
			r.transcript(said)
			r.speak(2*time.Second, 3)
			r.awaitState(core.Idle)
			if r.p.ClickContext() != nil {
				t.Error("the list stayed open")
			}
			if r.p.Mic().State == core.MicMuted {
				t.Error("closing the window muted the microphone")
			}
			if len(r.clicks()) != 0 || len(r.ai.Requests()) != 0 {
				t.Errorf("acted on %q", said)
			}
		})
	}
}

// A risky label still goes through the gate, which asks; a no is a no. The
// window changes who can say the answer, not what is asked.
func TestContextWindowRiskyActionStillAsks(t *testing.T) {
	r := newCtxRig(t, false)
	r.open()
	r.transcript("the second one")
	r.speak(2*time.Second, 3)
	r.awaitTurnEnd()
	reqs := r.conf.requests()
	if len(reqs) != 1 || reqs[0].Level != plugins.Outward || reqs[0].Question != "Click Send later in mail?" {
		t.Fatalf("requests %+v", reqs)
	}
	if len(r.clicks()) != 0 {
		t.Errorf("clicked after a no: %v", r.clicks())
	}
}

// With no context open, a bare "click the second one" is not heard at all.
func TestContextWindowNotOpenedWithoutContext(t *testing.T) {
	r := newCtxRig(t, true)
	r.command("what is the weather", lfake.Reply{Text: "It is sunny."})
	r.awaitTurnEnd()
	r.transcript("click the second one")
	r.speak(3*time.Second, 3)
	if r.heard() != 1 || len(r.clicks()) != 0 {
		t.Errorf("heard %d, clicks %v", r.heard(), r.clicks())
	}
}
