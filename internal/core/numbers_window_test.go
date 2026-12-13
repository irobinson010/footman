package core_test

import (
	"slices"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
)

// The real follow-up window (ADR-0065): after "show numbers" the microphone
// hears "click 2" with no wake word, and clicks it.
func TestNumbersContextWindowNoWakeWord(t *testing.T) {
	r := newCtxRig(t, true)
	r.command("show numbers")
	r.awaitState(core.FollowUp)
	r.awaitTurnEnd()
	if _, up := r.plat.Overlay().Last(); !up {
		t.Fatal("numbers are not showing")
	}
	r.transcript("click 2")
	r.speak(2*time.Second, 3)
	tr := await(t, r.said, func(tr core.Transcript) bool { return tr.Text == "click 2" })
	if tr.Trigger != core.TriggerFollowUp {
		t.Errorf("trigger %v", tr.Trigger)
	}
	if out := r.awaitTurnEnd(); out.Err != "" || out.Handler != "numbers_open" {
		t.Errorf("outcome %+v", out)
	}
	if got := r.clicks(); !slices.Equal(got, []string{"Do " + string(r.later) + " click"}) {
		t.Errorf("clicks %v", got)
	}
	if n := len(r.ai.Requests()); n != 0 {
		t.Errorf("the AI was asked %d times", n)
	}
}

// Other speech in the window is dropped, and the AI never hears it.
func TestNumbersContextWindowIgnoresOtherSpeech(t *testing.T) {
	r := newCtxRig(t, true)
	r.command("show numbers")
	r.awaitState(core.FollowUp)
	r.awaitTurnEnd()
	r.transcript("what is the weather in Raleigh")
	r.speak(2*time.Second, 3)
	r.awaitState(core.Idle)
	if n := len(r.ai.Requests()); n != 0 || len(r.clicks()) != 0 {
		t.Errorf("AI asked %d times, clicks %v", n, r.clicks())
	}
}
