package main

import (
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/speaker"
)

// The journal line says who and the score, never more (ADR-0077).
func TestSpeakerLine(t *testing.T) {
	for _, c := range []struct {
		in   core.SpeakerCheck
		want string
	}{
		{core.SpeakerCheck{Turn: 4, Speaker: "owner", Score: 0.734, Audio: 2300 * time.Millisecond, Action: core.VoiceAllowed}, "turn 4: voice owner (score 0.73), 2.3 s; allowed"},
		{core.SpeakerCheck{Turn: 5, Speaker: "unverified", Audio: 800 * time.Millisecond, Action: core.VoiceAllowed}, "turn 5: voice unverified, 0.8 s; allowed"},
		{core.SpeakerCheck{Turn: 6, Speaker: "unverified", Audio: 2 * time.Second, Action: core.VoiceAllowed, Err: "speaker model: missing"}, "turn 6: voice unverified (could not be checked: speaker model: missing), 2.0 s; allowed"},
		{core.SpeakerCheck{Speaker: "unknown", Score: 0.2, Action: core.VoiceIgnored, Answer: true}, "spoken answer from voice unknown (score 0.20); ignored"},
	} {
		if got := speakerLine(c.in); got != c.want {
			t.Errorf("speakerLine = %q, want %q", got, c.want)
		}
	}
}

func TestSpeakerSettingsFromConfig(t *testing.T) {
	cfg, err := config.Parse([]byte("version = 1\n[speaker]\nmode = \"owner-only\"\nthreshold = 0.7\nguest_minutes = 15\nadapt = false\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := speakerSettings(cfg)
	if s.Mode != speaker.ModeOwnerOnly || s.Threshold != 0.7 || s.GuestFor != 15*time.Minute || s.Adapt {
		t.Errorf("settings = %+v", s)
	}
	d := speakerSettings(config.Defaults())
	if d.Mode != speaker.ModeOff || d.Threshold != speaker.DefaultThreshold || d.GuestFor != speaker.DefaultGuestFor || !d.Adapt {
		t.Errorf("defaults = %+v", d)
	}
}

// Without the model downloaded, recognition is unavailable and says how to
// fetch it; with --dev-fakes it uses the fake.
func TestNewRecognizer(t *testing.T) {
	dirs := speechDirs{models: t.TempDir()}
	if r, _, why := newRecognizer("no-such-engine", dirs, t.TempDir(), false); r != nil || why == "" {
		t.Errorf("no engine: %v, %q", r, why)
	}
	r, impl, _ := newRecognizer("no-such-engine", dirs, t.TempDir(), true)
	if r == nil || impl != fakeName || r.Model != fakeName || !strings.HasSuffix(r.Path, "owner.json") {
		t.Fatalf("dev fakes: %+v, %q", r, impl)
	}
}
