package core_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/speaker"
)

// fakeCoach answers the weekly summary with a fixed one.
type fakeCoach struct{ s coaching.Summary }

func (f fakeCoach) Summary(context.Context, time.Duration) (coaching.Summary, error) { return f.s, nil }

// samples drains the coaching samples published so far.
func samples(sub *bus.Subscription[core.CoachingSample]) []core.CoachingSample {
	var out []core.CoachingSample
	for {
		select {
		case ev := <-sub.C():
			out = append(out, ev.Data)
		default:
			return out
		}
	}
}

// A push-to-talk dictation is measured from what was heard, fillers and
// all, while coaching is on; only numbers are published.
func TestCoachingMeasuresPushToTalk(t *testing.T) {
	r := newPTT(t, nil)
	r.p.SetCoaching(core.CoachingConfig{Enabled: true})
	sub := bus.Subscribe(r.bus, core.Coached, 16)
	done := bus.Subscribe(r.bus, core.TurnDone, 16)

	r.say(50)
	r.transcript("Um, I think, you know, Kate should send it.")
	r.input().Press("F8", true)
	r.awaitMic(platform.Recording)
	r.end("F8", false)
	await(t, done, func(core.Outcome) bool { return true })
	got := samples(sub)
	if len(got) != 1 || got[0].Stats == nil {
		t.Fatalf("samples = %+v", got)
	}
	s := got[0].Stats
	if s.Words != 6 || s.Fillers != 2 || s.FillerCounts["um"] != 1 || s.FillerCounts["you know"] != 1 || s.Sentences != 1 || s.Speaking < time.Second || got[0].Exercise {
		t.Errorf("stats = %+v", s)
	}

	// Off: nothing is measured.
	r.p.SetCoaching(core.CoachingConfig{})
	r.say(50)
	r.transcript("Hello Noah.")
	r.input().Press("F8", true)
	r.awaitMic(platform.Recording)
	r.end("F8", false)
	await(t, done, func(core.Outcome) bool { return true })
	if got := samples(sub); len(got) != 0 {
		t.Errorf("measured while off: %+v", got)
	}
}

// Text sent through the local API has no speech, so it is not measured.
func TestCoachingSkipsTypedText(t *testing.T) {
	r := newRig(t, nil)
	r.p.SetCoaching(core.CoachingConfig{Enabled: true})
	sub := bus.Subscribe(r.bus, core.Coached, 16)
	r.submit(core.TriggerDictate, "um hello world")
	equal(t, "typed", r.input().Typed(), []string{"hello world"})
	if got := samples(sub); len(got) != 0 {
		t.Errorf("samples = %+v", got)
	}
}

// In a dictation session each utterance is measured; "scratch that" on its
// own and "undo" right after are corrections of the dictation before.
func TestCoachingSessionCorrections(t *testing.T) {
	r := dictRig(t, nil)
	r.p.SetCoaching(core.CoachingConfig{Enabled: true})
	sub := bus.Subscribe(r.bus, core.Coached, 16)
	r.session("Alfred write", "Um, dear Sam", "scratch that", "Dear Sam Lee", "undo", "stop dictation")
	var kinds []string
	words := 0
	for _, s := range samples(sub) {
		if s.Stats != nil {
			words += s.Stats.Words
			kinds = append(kinds, "stats")
		} else {
			kinds = append(kinds, s.Correction)
		}
	}
	equal(t, "samples", kinds, []string{"stats", "scratch", "stats", "undo"})
	if words != 5 {
		t.Errorf("words = %d", words)
	}
}

// With a voice profile, only the owner's dictation counts. With speaker.mode
// off the voice is not checked for the policy, so it is checked for coaching.
func TestCoachingCountsOnlyTheOwner(t *testing.T) {
	v := newVoiceRig(t, speaker.ModeOff, nil)
	v.p.SetCoaching(core.CoachingConfig{Enabled: true})
	sub := bus.Subscribe(v.bus, core.Coached, 16)
	v.wakeAs(noahVoice, "dictate hello there")
	v.wakeAs(kateVoice, "dictate hello again")
	equal(t, "typed", v.input().Typed(), []string{"hello there", "hello again"})
	got := samples(sub)
	if len(got) != 1 || got[0].Stats == nil || got[0].Stats.Words != 2 {
		t.Fatalf("samples = %+v", got)
	}

	// In limit mode a guest may dictate, but it is not the owner's.
	g := newVoiceRig(t, speaker.ModeLimit, nil)
	g.p.SetCoaching(core.CoachingConfig{Enabled: true})
	gsub := bus.Subscribe(g.bus, core.Coached, 16)
	g.wakeAs(noahVoice, "open youtube")
	g.guests.answer(0, true, "click")
	g.wakeAs(noahVoice, "dictate hello there")
	equal(t, "typed", g.input().Typed(), []string{"hello there"})
	if got := samples(gsub); len(got) != 0 {
		t.Errorf("a guest's dictation counted: %+v", got)
	}
}

// saidSince returns what was spoken since the last call, sentences joined.
func saidSince(r *rig, from *int) string {
	s := spoken(r.tts)
	out := strings.Join(s[*from:], " ")
	*from = len(s)
	return out
}

// "How was my dictation this week" says the summary, or that coaching is
// off.
func TestCoachingSummaryByVoice(t *testing.T) {
	r := newRig(t, nil)
	n := 0
	r.submit(core.TriggerWake, "Footman, how was my dictation this week?")
	if s := saidSince(r, &n); !strings.HasPrefix(s, "Speech coaching is off") {
		t.Fatalf("said %q", s)
	}
	r.p.SetCoaching(core.CoachingConfig{Enabled: true, Coach: fakeCoach{coaching.Summary{Spoken: "This week you dictated 1,240 words. Keep it up."}}})
	for _, say := range []string{"how was my dictation this week", "How's my dictation going?", "give me my dictation summary"} {
		r.submit(core.TriggerWake, "Footman, "+say)
		if s := saidSince(r, &n); s != "This week you dictated 1,240 words. Keep it up." {
			t.Errorf("%q: said %q", say, s)
		}
	}
}

// An exercise is a sentence to dictate; the next spoken dictation is scored,
// and "how did I do" says how it went.
func TestCoachingExercise(t *testing.T) {
	r := newRig(t, nil)
	r.p.SetCoaching(core.CoachingConfig{Enabled: true})
	sub := bus.Subscribe(r.bus, core.Coached, 16)
	n := 0
	r.submit(core.TriggerWake, "Footman, give me a dictation exercise")
	if s := saidSince(r, &n); !strings.HasSuffix(s, coaching.Exercise(0)) {
		t.Fatalf("said %q", s)
	}
	r.submit(core.TriggerWake, "Footman, how did I do")
	if s := saidSince(r, &n); !strings.HasPrefix(s, "I haven't heard you dictate the exercise yet") {
		t.Fatalf("said %q", s)
	}
	r.wake.Schedule(0)
	r.say(100)
	r.transcript("Footman, dictate " + coaching.Exercise(0))
	r.run()
	got := samples(sub)
	if len(got) != 1 || !got[0].Exercise {
		t.Fatalf("samples = %+v", got)
	}
	r.submit(core.TriggerWake, "Footman, how did I do?")
	if s := saidSince(r, &n); !strings.Contains(s, "out of 10. You read it at") {
		t.Fatalf("said %q", s)
	}
	// The next dictation is an ordinary one.
	r.wake.Schedule(0)
	r.say(100)
	r.transcript("Footman, dictate hello")
	r.run()
	if got := samples(sub); len(got) != 1 || got[0].Exercise {
		t.Errorf("samples = %+v", got)
	}
	// The result stays for "how did I do"; with neither a result nor an
	// exercise waiting the words are left to other rules and the AI.
	if !core.CoachingResultRule().When(r.p) {
		t.Error("the fresh result is not offered")
	}
	if core.CoachingResultRule().When(newRig(t, nil).p) {
		t.Error("\"how did I do\" taken with nothing to score")
	}
}

// "Turn on speech coaching" is a setting by voice; "retention days" still
// means the transcripts' (history.retention_days), as before coaching had
// one.
func TestCoachingSettingsByVoice(t *testing.T) {
	sr := settingsRig(t)
	r, st := sr.rig, sr.st
	r.submit(core.TriggerWake, "turn on speech coaching")
	if !st.cur.Bool("coaching.enabled") {
		t.Fatal("coaching.enabled is still off")
	}
	r.submit(core.TriggerWake, "set coaching retention days to 30")
	r.submit(core.TriggerWake, "set retention days to 7")
	if got, hist := st.cur.Int("coaching.retention_days"), st.cur.Int("history.retention_days"); got != 30 || hist != 7 {
		t.Errorf("coaching.retention_days = %d, history.retention_days = %d", got, hist)
	}
	if len(r.ai.Requests()) != 0 {
		t.Error("went to the AI")
	}
}

// The spoken summary is numbers about the owner's dictation: it is said, but
// kept out of the action log's events, which outlive coaching's retention
// and its "forget".
func TestCoachingSummaryNotLogged(t *testing.T) {
	r := newRig(t, nil)
	fast := bus.Subscribe(r.bus, core.FastPathDone, 8)
	replied := bus.Subscribe(r.bus, core.Replied, 8)
	r.p.SetCoaching(core.CoachingConfig{Enabled: true, Coach: fakeCoach{coaching.Summary{Spoken: "This week you dictated 1,240 words."}}})
	r.submit(core.TriggerWake, "Footman, how was my dictation this week?")
	if s := strings.Join(spoken(r.tts), " "); !strings.Contains(s, "1,240 words") {
		t.Fatalf("said %q", s)
	}
	ev := await(t, fast, func(e core.FastPathRan) bool { return e.Rule == "coaching" })
	if strings.Contains(ev.Reply, "1,240") {
		t.Errorf("fast-path event carries the numbers: %q", ev.Reply)
	}
	rep := await(t, replied, func(core.Reply) bool { return true })
	if strings.Contains(rep.Text, "1,240") {
		t.Errorf("reply event carries the numbers: %q", rep.Text)
	}
}
