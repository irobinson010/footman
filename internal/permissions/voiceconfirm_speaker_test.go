package permissions_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
	sfake "github.com/irobinson010/footman/internal/speech/fake"
)

// The voices (the fake embedder tells them apart by level): Kate is the
// enrolled owner, Noah is someone else.
const (
	kate = 0.3
	noah = 0.5
)

// voiceFrames is n frames of speech in the voice at level from offset at,
// then three silent frames.
func voiceFrames(at time.Duration, n int, level float32) []audio.Frame {
	const size = 320
	out := make([]audio.Frame, 0, n+3)
	for i := range n + 3 {
		s := make([]float32, size)
		if i < n {
			for j := range s {
				s[j] = level
			}
		}
		out = append(out, audio.Frame{Format: audio.Speech, Samples: s, Offset: at + audio.Speech.Duration(i*size)})
	}
	return out
}

// newSpeakerVRig is newVRig with Kate enrolled and speaker.mode limit. It
// returns the recognizer too.
func newSpeakerVRig(t *testing.T, level plugins.Permission) (*vrig, *speaker.Recognizer) {
	t.Helper()
	rec := &speaker.Recognizer{Embedder: sfake.NewSpeakerEmbedder(), Path: speaker.ProfilePath(t.TempDir()), Model: "fake"}
	rec.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, GuestFor: time.Hour})
	en := rec.Enroll()
	for range speaker.Sentences {
		if rd, err := en.Add(context.Background(), sfake.Voice(kate, 3*time.Second)); err != nil || !rd.Accepted {
			t.Fatal(rd, err)
		}
	}
	if _, err := en.Finish(); err != nil {
		t.Fatal(err)
	}
	r := newVRigWith(t, level, "version = 1\n[permissions]\nact = \"confirm\"\n", func(d *core.Deps) { d.Speaker = rec })
	return r, rec
}

// askAsKate has Kate ask, long enough to be recognized, for the tool.
func (r *vrig) askAsKate() {
	r.ai.Queue(
		lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "t1", Name: r.tool.name, Args: json.RawMessage(`{"to":"x@example.com"}`)}}},
		lfake.Reply{Text: "All done."},
	)
	r.wake.Schedule(0)
	r.audio().QueueCapture(voiceFrames(0, 60, kate)...)
	r.stt.Queue(speech.Transcript{Text: "send it", Language: "en", Confidence: 1})
	r.askRun()
}

func (r *vrig) askRun() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*guardTime)
	done := make(chan error, 1)
	go func() { done <- r.p.Run(ctx) }()
	r.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			r.t.Errorf("Run: %v", err)
		}
	})
}

// sayAs has the voice at level say text, n frames long, at offset at.
func (r *vrig) sayAs(text string, at time.Duration, n int, level float32) {
	r.t.Helper()
	r.stt.Queue(speech.Transcript{Text: text, Language: "en", Confidence: 1})
	r.audio().QueueCapture(voiceFrames(at, n, level)...)
}

// A spoken answer to a pending confirmation counts from the owner; from an
// unknown voice or a guest it never does; from an unverified (too short)
// voice a yes counts only for an act confirmation, never an outward one,
// and a no always counts (handleBusySegment, ADR-0077).
func TestSpeakerOfAnAnswerToAConfirmation(t *testing.T) {
	for _, c := range []struct {
		name   string
		level  plugins.Permission
		voice  float32
		frames int
		guest  bool
		answer string
		counts bool
	}{
		{"owner yes", plugins.Outward, kate, 60, false, "yes", true},
		{"unknown yes", plugins.Outward, noah, 60, false, "yes", false},
		{"guest yes", plugins.Outward, noah, 60, true, "yes", false},
		{"unverified yes outward", plugins.Outward, noah, 10, false, "yes", false},
		{"unverified yes act", plugins.Act, noah, 10, false, "yes", true},
		{"unverified no outward", plugins.Outward, noah, 10, false, "no", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, rec := newSpeakerVRig(t, c.level)
			if c.guest {
				if _, err := rec.AllowGuest(rec.Identify(context.Background(), sfake.Voice(noah, 3*time.Second)).Voice); err != nil {
					t.Fatal(err)
				}
			}
			checks := bus.Subscribe(r.bus, core.SpeakerChecked, 16)
			r.askAsKate()
			r.awaitState(core.FollowUp)
			r.sayAs(c.answer, 3*time.Second, c.frames, c.voice)
			if c.counts {
				ev := r.outcome()
				if ev.Confirmation != permissions.HowVoice {
					t.Fatalf("ToolRan = %+v, want decided by voice", ev)
				}
				if want := c.answer == "yes"; (r.tool.runs() == 1) != want {
					t.Errorf("tool ran %d times after %q", r.tool.runs(), c.answer)
				}
				return
			}
			chk := vawait(t, checks, func(e core.SpeakerCheck) bool { return e.Answer })
			if chk.Action != core.VoiceIgnored {
				t.Errorf("answer check = %+v, want ignored", chk)
			}
			if r.tool.runs() != 0 {
				t.Fatal("an answer that does not count approved it")
			}
			// The confirmation still waits for the owner's click.
			r.click(permissions.ActionAllow)
			if ev := r.outcome(); ev.IsError || ev.Confirmation != permissions.HowClick {
				t.Errorf("ToolRan = %+v, want allowed by click", ev)
			}
		})
	}
}
