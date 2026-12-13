package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech/fake"
	"github.com/irobinson010/footman/internal/speech/models"
)

// The journal line says who and the score, never more (ADR-0077).
func TestSpeakerLine(t *testing.T) {
	for _, c := range []struct {
		in   core.SpeakerCheck
		want string
	}{
		{core.SpeakerCheck{Turn: 4, Speaker: "owner", Score: 0.734, Audio: 2300 * time.Millisecond, Action: core.VoiceAllowed}, "turn 4: voice owner (score 0.73), 2.3 s; allowed"},
		{core.SpeakerCheck{Turn: 5, Speaker: "unverified", Audio: 800 * time.Millisecond, Action: core.VoiceAllowed}, "turn 5: voice unverified, 0.8 s; allowed"},
		{core.SpeakerCheck{Turn: 6, Speaker: "failed", Audio: 2 * time.Second, Action: core.VoiceLimited, Err: "speaker model: missing"}, "turn 6: voice failed (could not be checked: speaker model: missing), 2.0 s; limited"},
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

// With a voice profile on disk and no way to score voices, recognition
// fails closed: there is a recognizer, it says why it cannot check, and
// every voice long enough to check is failed, treated as unknown.
func TestNewRecognizerFailsClosedWithAProfile(t *testing.T) {
	dirs := speechDirs{models: t.TempDir()}
	data := t.TempDir()
	p := &speaker.Profile{Version: speaker.ProfileVersion, Model: models.SpeakerModel, Dim: 2, Count: 6, Centroid: []float32{1, 0}}
	if err := speaker.SaveProfile(speaker.ProfilePath(data), p); err != nil {
		t.Fatal(err)
	}
	r, _, why := newRecognizer("no-such-engine", dirs, data, false)
	if r == nil || why == "" {
		t.Fatalf("with a profile: %v, %q", r, why)
	}
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit})
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	if m := r.Mode(); m != speaker.ModeLimit {
		t.Errorf("Mode = %v, want limit", m)
	}
	if st := r.Status(); st.Problem == "" || !st.Enrolled {
		t.Errorf("Status = %+v, want the problem shown", st)
	}
	if c := r.Identify(context.Background(), fake.Voice(0.3, 3*time.Second)); c.Who != speaker.Failed || c.Err == nil {
		t.Errorf("Identify = %+v, want failed", c)
	}
}
