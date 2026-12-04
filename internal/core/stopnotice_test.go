package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

// until polls cond until it holds or the guard runs out.
func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// awaitSaid waits until everything spoken so far, a sentence at a time, reads
// as want.
func awaitSaid(t *testing.T, r *rig, want string) {
	t.Helper()
	got := func() string { return strings.Join(spoken(r.tts), " ") }
	deadline := time.Now().Add(guard)
	for got() != want {
		if time.Now().After(deadline) {
			t.Fatalf("spoken = %q, want %q", got(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

const stoppedF8 = "Stopped. I've turned the microphone off; press F8 or run footman listen on to turn it back on."

// After a stop the owner is told the microphone is off and how to turn it
// back on, naming the configured dictation hotkey (ADR-0072).
func TestStopSaysTheMicrophoneIsOff(t *testing.T) {
	r := newRig(t, nil)
	r.p.Stop()
	awaitSaid(t, r, stoppedF8)
	if !r.p.Muted() {
		t.Error("the microphone is not muted after the stop")
	}
	if n := len(r.plat.Notifier().(*pfake.Notifier).Shown()); n != 0 {
		t.Errorf("%d notifications for a spoken notice, want none (replies.notify is off)", n)
	}
}

func TestStopNoticeNamesTheConfiguredKey(t *testing.T) {
	for _, tc := range []struct{ key, want string }{
		{"Ctrl+Alt+D", "Stopped. I've turned the microphone off; press Ctrl+Alt+D or run footman listen on to turn it back on."},
		{"", "Stopped. I've turned the microphone off; run footman listen on to turn it back on."},
	} {
		r := newRig(t, func(_ *core.Deps, c *core.Config) { c.DictateHotkey = tc.key })
		r.p.Stop()
		awaitSaid(t, r, tc.want)
	}
}

// In quiet mode the notice is shown, not spoken.
func TestStopNoticeInQuietModeIsShown(t *testing.T) {
	r := newRig(t, nil)
	r.p.SetQuiet(true)
	r.p.Stop()
	n := r.plat.Notifier().(*pfake.Notifier)
	until(t, "the notification", func() bool { return len(n.Shown()) > 0 })
	if got := n.Shown()[0].Body; got != stoppedF8 {
		t.Errorf("notification = %q", got)
	}
	if s := spoken(r.tts); len(s) != 0 {
		t.Errorf("spoke %v in quiet mode", s)
	}
}

// A stop by voice says it too.
func TestStopNoticeByVoice(t *testing.T) {
	r := newRig(t, nil)
	r.submit(core.TriggerWake, "Footman, stop everything")
	awaitSaid(t, r, stoppedF8)
}

// `footman listen on` unmutes after a stop, even though wake listening was
// never switched off.
func TestListenOnUnmutesAfterStop(t *testing.T) {
	r := newRig(t, nil)
	r.p.Stop()
	if !r.p.Muted() {
		t.Fatal("not muted after the stop")
	}
	r.p.SetWakeListening(false)
	if !r.p.Muted() {
		t.Error("listen off unmuted the microphone")
	}
	r.p.SetWakeListening(true)
	if r.p.Muted() {
		t.Error("still muted after listen on")
	}
	r.p.Stop()
	r.p.SetWakeListening(true)
	if r.p.Muted() {
		t.Error("listen on while already listening did not unmute")
	}
}
