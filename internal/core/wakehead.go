package core

import (
	"context"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/speech"
)

// A short command said in one breath with the wake word ("Alfred, play") can
// end before the spotter reports the wake word, or leave too little audio
// after it to make a command. Such a segment is kept as the wake word's head
// (armedHead), as if the wake word had been said alone, and the wake used to
// wait for a command that had already been said, then expire silently.
//
// With VerifyWake, the head is now transcribed as soon as it is kept (a head
// probe). If the transcript is a wake word followed by words, those words
// are the command and are handled at once; a wake word alone leaves the wake
// armed for the command that follows. A probe acts only if the wake it was
// started for is still armed and unclaimed (armGen), so a command that
// follows the head is never handled twice.

// takeHeadProbe returns the head to probe and the arm generation it belongs
// to, or false if there is nothing new to probe.
func (p *Pipeline) takeHeadProbe() (speech.Audio, uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.armed == 0 || !p.armedTimed || !p.cfg.VerifyWake || p.headProbed || len(p.armedHead.Samples) == 0 {
		return speech.Audio{}, 0, false
	}
	p.headProbed = true
	return p.armedHead, p.armGen, true
}

// startHeadProbe probes the armed wake's head in the background, if there is
// a new one. wakeAt is when the wake word was heard. The probe is counted in
// turns, and in probes too, which listen waits on when the stream ends, so
// that the wake is not disarmed under a probe still on its way to claim it.
func (p *Pipeline) startHeadProbe(ctx context.Context, turns, probes *sync.WaitGroup, wakeAt time.Time) {
	head, gen, ok := p.takeHeadProbe()
	if !ok {
		return
	}
	probes.Add(1)
	turns.Go(func() {
		defer probes.Done()
		p.probeHead(ctx, head, gen, wakeAt)
	})
}

// probeHead transcribes head and, if it holds a command after the wake word
// and wake gen is still armed, claims the wake and handles the command.
func (p *Pipeline) probeHead(ctx context.Context, head speech.Audio, gen uint64, wakeAt time.Time) {
	start := time.Now()
	voice := p.startVoiceCheck(ctx, TriggerWake, head, speech.Audio{})
	t, err := p.d.STT.Transcribe(ctx, head)
	if err != nil {
		return // the wake stays armed; the following segment is checked as usual
	}
	took := time.Since(start)
	rest, ok := p.cfg.Router.MatchWake(t.Text)
	if !ok || len(dictation.NormWords(rest)) == 0 {
		return // not a wake word, or the wake word alone
	}
	p.mu.Lock()
	if p.armGen != gen || p.armed == 0 || p.sess != nil {
		p.mu.Unlock()
		return // claimed, expired or re-armed meanwhile
	}
	id, tctx := p.beginTurnLocked(ctx)
	if id == 0 {
		p.mu.Unlock()
		return // busy: the wake stays armed, as it would have
	}
	c := claim{trig: p.armed, seg: speech.Segment{Audio: head}, verify: true}
	p.clearArmLocked()
	p.holding, p.late = true, nil
	p.mu.Unlock()
	defer p.releaseLate()
	defer p.endTurn(id)
	p.setState(id, Transcribing)
	tctx = withClock(tctx, &turnClock{wakeAt: wakeAt, ended: start, transcribe: took})
	p.handleTranscript(tctx, id, c, t, rest, took, start, voice)
}
