package core

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/plugins"
	speakerid "github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
)

// Speech coaching (ADR-0086). While coaching.enabled is on, each spoken
// dictation of the owner's is measured once, in memory, from its transcript
// as heard (before fillers are removed), and only the numbers are published
// on Coached; the daemon keeps them. A correction right after a dictation
// (scratch that, undo, replace, delete) is published too. Text typed or sent
// through the local API has no speech to measure and is not counted.

// CoachReader sums up the coaching numbers for the voice rule.
// *coaching.Coach implements it.
type CoachReader interface {
	Summary(ctx context.Context, d time.Duration) (coaching.Summary, error)
}

// CoachingConfig is speech coaching's settings (coaching.*). Change it while
// running with SetCoaching.
type CoachingConfig struct {
	// Enabled is coaching.enabled: nothing is measured while it is off.
	Enabled bool
	// Fillers is coaching.fillers; nil means coaching.DefaultFillers.
	Fillers []string
	// Coach gives the weekly summary; nil means none can be given.
	Coach CoachReader
}

// CoachingSample is published while coaching is on, for each of the owner's
// spoken dictations (Stats) and each correction right after one
// (Correction). It holds numbers only, never text or audio.
type CoachingSample struct {
	Turn  uint64
	Stats *coaching.Stats `json:",omitempty"`
	// Exercise is true when the dictation was the reading of an exercise.
	Exercise bool `json:",omitempty"`
	// Correction is the kind of correction: "scratch", "undo", "replace"
	// or "delete".
	Correction string `json:",omitempty"`
}

// Coached reports coaching samples (ADR-0086).
var Coached = bus.NewTopic[CoachingSample]("coaching.sample")

// Exercise timing.
const (
	// exerciseWait is how long an exercise waits to be read.
	exerciseWait = 5 * time.Minute
	// resultKeep is how long "how did I do" answers after the reading.
	resultKeep = 10 * time.Minute
)

// coachState is coaching's state in the pipeline, under p.mu.
type coachState struct {
	cfg CoachingConfig
	// exercise is the sentence waiting to be read, until exerciseUntil.
	exercise      string
	exerciseUntil time.Time
	exercises     int // how many were given, to pick the next
	// result is how the last exercise went, until resultUntil.
	result      *coaching.Result
	resultUntil time.Time
}

// SetCoaching changes the coaching settings while running. Turning coaching
// off drops a waiting exercise.
func (p *Pipeline) SetCoaching(c CoachingConfig) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.coach.cfg = c
	if !c.Enabled {
		p.coach.exercise, p.coach.result = "", nil
	}
}

func (p *Pipeline) coachingConfig() CoachingConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.coach.cfg
}

// dictSource is the speech a dictation came from, in its context, for
// coaching. It lives only as long as the turn.
type dictSource struct {
	audio speech.Audio
	words []speech.Word
	// keyboard is true for push-to-talk: the owner at the keyboard.
	keyboard bool
	// gapKnown is true in a dictation session after the first utterance,
	// and longGap when the silence before this one was a long pause.
	gapKnown, longGap bool
}

type dictSourceKey struct{}

func withDictSource(ctx context.Context, s *dictSource) context.Context {
	return context.WithValue(ctx, dictSourceKey{}, s)
}

// coachDictation measures a spoken dictation from raw, its text as heard,
// and publishes the numbers, while coaching is on and the voice is the
// owner's.
func (p *Pipeline) coachDictation(ctx context.Context, id uint64, raw string) {
	src, _ := ctx.Value(dictSourceKey{}).(*dictSource)
	cc := p.coachingConfig()
	if src == nil || !cc.Enabled || !p.ownersDictation(ctx, src) {
		return
	}
	s := coaching.Analyze(raw, src.audio.Duration(), src.words, coaching.Options{Fillers: cc.Fillers})
	if src.gapKnown {
		s.PausesKnown = true
		if src.longGap {
			s.LongPauses++
		}
	}
	if s.Words == 0 {
		// Only "scratch that": a correction of the dictation before.
		for range s.Corrections {
			bus.Publish(p.d.Bus, Coached, CoachingSample{Turn: id, Correction: "scratch"})
		}
		return
	}
	ex := p.scoreExercise(raw, s)
	bus.Publish(p.d.Bus, Coached, CoachingSample{Turn: id, Stats: &s, Exercise: ex})
}

// ownersDictation reports whether a dictation counts for coaching: always
// without a voice profile, and for push-to-talk (the owner at the keyboard);
// otherwise only when the voice was recognized as the owner's. A dictation
// whose voice was not checked for the speaker policy (a dictation session,
// or speaker.mode off) is checked here, for coaching only.
func (p *Pipeline) ownersDictation(ctx context.Context, src *dictSource) bool {
	r := p.d.Speaker
	if r == nil || src.keyboard || (!r.Enrolled() && r.Mode() == speakerid.ModeOff) {
		return true
	}
	if v := voiceFrom(ctx); v != nil {
		return v.check.Who == speakerid.Owner
	}
	limit := p.cfg.VoiceCheckTimeout
	if limit <= 0 {
		limit = defaultVoiceCheckTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return r.Identify(cctx, src.audio).Who == speakerid.Owner
}

// coachCorrection publishes a correction of kind, when the last dictation
// was within coaching.CorrectionWindow and the voice may count.
func (p *Pipeline) coachCorrection(ctx context.Context, id uint64, kind string) {
	p.mu.Lock()
	on, at := p.coach.cfg.Enabled, p.lastInsAt
	p.mu.Unlock()
	if !on || at.IsZero() || time.Since(at) > coaching.CorrectionWindow {
		return
	}
	if v := voiceFrom(ctx); v != nil && v.mode != speakerid.ModeOff && v.check.Who != speakerid.Owner {
		return
	}
	bus.Publish(p.d.Bus, Coached, CoachingSample{Turn: id, Correction: kind})
}

// scoreExercise scores the dictation as the waiting exercise, if there is
// one, and reports whether it was.
func (p *Pipeline) scoreExercise(raw string, s coaching.Stats) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &p.coach
	if c.exercise == "" {
		return false
	}
	now := p.now()
	if now.After(c.exerciseUntil) {
		c.exercise = ""
		return false
	}
	r := coaching.Score(c.exercise, raw, s)
	c.exercise, c.result, c.resultUntil = "", &r, now.Add(resultKeep)
	return true
}

// The coaching rule's phrases, matched on normalized words.
var (
	coachSummaryRE = regexp.MustCompile(`^(?:how (?:was|is|has|have|did|does)|how's|hows) (?:my |i been )?(?:dictation|dictating|speaking|speech)(?: been| go| going| doing| gone)?(?: this week| lately| recently| so far)?$` +
		`|^(?:give me |tell me |read me |what's |whats |what is |show me )?(?:my )?(?:weekly )?(?:dictation|coaching|speech|speaking) (?:summary|report|stats|statistics|feedback)(?: for this week| this week)?$`)
	coachExerciseRE = regexp.MustCompile(`^(?:(?:give me|give me another|i want|i'd like|can i have|can i get|can you give me|let's do|let me do|start|do|another|one more)(?: a| an| another)? )?(?:dictation|speaking|speech|reading|coaching) (?:exercise|drill|practice)$`)
	coachResultRE   = regexp.MustCompile(`^(?:how did i do|how was that|how did that go|how did i do on (?:that|the exercise|it)|score (?:that|my exercise|me))$`)
)

// CoachingRule answers "how was my dictation this week" with the weekly
// summary and one tip, and gives a short exercise to read ("give me a
// dictation exercise") (ADR-0086). It reads only numbers; the summary is
// not read to a voice Footman does not recognize as the owner's.
func CoachingRule() FastRule {
	return FastRule{Name: "coaching", Permission: plugins.Read, Match: func(text string) (FastAction, bool) {
		switch w := coachWords(text); {
		case coachSummaryRE.MatchString(w):
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.coachSummary(ctx) }, true
		case coachExerciseRE.MatchString(w):
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.coachExercise(ctx), nil }, true
		}
		return nil, false
	}}
}

// CoachingResultRule answers "how did I do" while an exercise waits to be
// read or its result is fresh: the words mean other things otherwise.
func CoachingResultRule() FastRule {
	return FastRule{Name: "coaching", Permission: plugins.Read,
		When: func(p *Pipeline) bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			now := p.now()
			c := &p.coach
			return (c.result != nil && now.Before(c.resultUntil)) || (c.exercise != "" && now.Before(c.exerciseUntil))
		},
		Match: func(text string) (FastAction, bool) {
			if !coachResultRE.MatchString(coachWords(text)) {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.coachResult(ctx), nil }, true
		}}
}

// coachWords is text as the coaching phrases are matched: normalized words,
// without "please".
func coachWords(text string) string {
	return strings.Join(dropWords(dictation.NormWords(straightApostrophes.Replace(text)), "please"), " ")
}

// coachOff is said when coaching is off.
const coachOff = "Speech coaching is off, so I keep no numbers on your dictation. Say \"turn on speech coaching\" or switch it on in the settings."

func (p *Pipeline) coachSummary(ctx context.Context) (string, error) {
	if stranger(ctx) {
		return "I only go over your dictation with you.", nil
	}
	cc := p.coachingConfig()
	switch {
	case !cc.Enabled:
		return coachOff, nil
	case cc.Coach == nil:
		return "I can't read the coaching numbers right now.", nil
	}
	s, err := cc.Coach.Summary(ctx, coaching.Week)
	if err != nil {
		return "", err
	}
	// The numbers are spoken, not logged: the action log has its own
	// retention and would outlive coaching's (and "forget").
	quoteReply(ctx)
	return s.Spoken, nil
}

func (p *Pipeline) coachExercise(ctx context.Context) string {
	if stranger(ctx) {
		return "Exercises are for the owner's dictation."
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &p.coach
	if !c.cfg.Enabled {
		return coachOff
	}
	c.exercise = coaching.Exercise(c.exercises)
	c.exercises++
	c.exerciseUntil = p.now().Add(exerciseWait)
	c.result = nil
	return "Dictate this, at your normal pace, then ask me how you did: " + c.exercise
}

func (p *Pipeline) coachResult(ctx context.Context) string {
	if stranger(ctx) {
		return "I only go over your dictation with you."
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &p.coach
	now := p.now()
	switch {
	case !c.cfg.Enabled:
		return coachOff
	case c.result != nil && now.Before(c.resultUntil):
		quoteReply(ctx)
		return c.result.Spoken()
	case c.exercise != "" && now.Before(c.exerciseUntil):
		return "I haven't heard you dictate the exercise yet. It was: " + c.exercise
	}
	return "There's no exercise to score. Say \"give me a dictation exercise\" to start one."
}
