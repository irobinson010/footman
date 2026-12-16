package core

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/speech"
)

// Run drives the pipeline from the microphone and the global hotkeys until ctx
// is done (it then returns ctx's error) or the microphone stream ends on its
// own, as when the device goes away (it then returns nil once the utterances
// in flight are handled, unless one of them stopped everything). While muted
// by a stop it keeps serving the hotkeys and reopens the microphone on
// Unmute.
//
// The dictation and command hotkeys are push-to-talk (ADR-0030): a press
// opens the microphone for that utterance alone, and the release (hold to
// talk) or the VAD's end of speech or a second tap (tap to talk) ends it.
//
// With a wake-word engine, the microphone is also open the whole time:
// frames go to the wake-word spotter and the VAD (the tray shows "listening
// for the wake word"). The wake word (or Arm) arms the pipeline (Listening),
// and the VAD's next end of speech is then cut to the command (a short
// pre-roll before the end of the wake word, at most MaxCommand), transcribed
// and handled. A wake word nothing follows within WakeWindow is dropped
// silently. Speech that ends while nothing is armed is ignored, so nothing
// said without the wake word or a hotkey is ever transcribed. While a
// push-to-talk recording runs, or after SetWakeListening(false), the wake
// microphone is closed, so the device is never opened twice. Without an
// engine, the microphone is closed except while a hotkey records, and Run
// returns only when ctx is done.
func (p *Pipeline) Run(ctx context.Context) error {
	if p.d.VAD == nil {
		return errors.New("core: Run needs a VAD")
	}
	p.mu.Lock()
	p.mic = micLoop{started: true, pttOnly: p.d.Wake == nil}
	p.mu.Unlock()
	err := p.microphone(ctx)
	p.mu.Lock()
	p.mic.ended = true
	p.mic.err = err
	p.mu.Unlock()
	return err
}

// MicState is what the microphone loop is doing (see Pipeline.Mic).
type MicState string

// Microphone loop states.
const (
	// MicOff means Run has not been started, so the microphone is not used.
	MicOff MicState = "off"
	// MicOn means the microphone loop is running.
	MicOn MicState = "on"
	// MicMuted means the loop is running but muted by a stop.
	MicMuted MicState = "muted"
	// MicStopped means the loop has returned and will not listen again.
	MicStopped MicState = "stopped"
	// MicPushToTalk means there is no wake word, or it was switched off: the
	// microphone is closed and opens only while a push-to-talk hotkey
	// records.
	MicPushToTalk MicState = "push_to_talk"
	// MicRecording means a push-to-talk hotkey is recording right now.
	MicRecording MicState = "recording"
)

// MicStatus is the microphone loop's state. Error says why it stopped.
type MicStatus struct {
	State MicState `json:"state"`
	Error string   `json:"error,omitempty"`
}

// micLoop records how Run went, for Mic.
type micLoop struct {
	started, ended bool
	// pttOnly means there is no wake-word loop: the microphone opens only
	// for push-to-talk.
	pttOnly bool
	err     error
	// waiting says why the microphone is closed while Run waits to open it
	// again (Config.Reconnect); "" while it is open.
	waiting string
}

// Mic reports what the microphone loop is doing: whether it is on, muted by a
// stop, not started, or stopped, with the error that stopped it. A loop that
// ended without an error (the device went away) is stopped too.
func (p *Pipeline) Mic() MicStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.mic.ended:
		msg := "the microphone stream ended"
		if p.mic.err != nil {
			msg = p.mic.err.Error()
		}
		return MicStatus{State: MicStopped, Error: msg}
	case !p.mic.started:
		return MicStatus{State: MicOff}
	case p.rec != nil:
		return MicStatus{State: MicRecording}
	case p.muted:
		return MicStatus{State: MicMuted}
	case p.mic.pttOnly || p.wakeOff:
		return MicStatus{State: MicPushToTalk}
	case p.mic.waiting != "":
		// After mute and listening off: a microphone the owner closed is
		// not waiting to open again.
		return MicStatus{State: MicStopped, Error: p.mic.waiting + "; trying again"}
	}
	return MicStatus{State: MicOn}
}

// microphone is the body of Run, after the VAD check.
func (p *Pipeline) microphone(ctx context.Context) error {
	hctx, stopHotkeys := context.WithCancel(ctx)
	var hotkeys, recs sync.WaitGroup
	defer func() {
		stopHotkeys()
		hotkeys.Wait()
		recs.Wait()
	}()
	// A dictation session cannot outlive the microphone, but first types
	// what was already heard.
	defer func() { p.closeSession(EndMicrophone, ctx.Err() == nil) }()
	if combos := nonEmpty(p.cfg.DictateHotkey, p.cfg.CommandHotkey, p.cfg.StopHotkey); len(combos) > 0 {
		if p.cfg.Reconnect > 0 {
			hotkeys.Go(func() { p.keepHotkeys(hctx, &recs, combos) })
		} else {
			chans, err := p.registerHotkeys(hctx, combos)
			if err != nil {
				return err
			}
			for _, ch := range chans {
				hotkeys.Go(func() { p.hotkeyLoop(hctx, &recs, ch) })
			}
		}
	}

	if p.d.Wake == nil {
		// Push-to-talk only: nothing listens until a hotkey is pressed.
		p.setMic(platform.MicOff)
		<-ctx.Done()
		return ctx.Err()
	}

	var turns sync.WaitGroup
	defer turns.Wait()
	retry := backoff{first: p.cfg.Reconnect}
	for {
		p.mu.Lock()
		muted, off, recording, changed := p.muted, p.wakeOff, p.rec != nil, p.changed
		if muted || off {
			p.mic.waiting = "" // closed on purpose now, not waiting to reopen
		}
		p.mu.Unlock()
		if muted || off || recording {
			if !recording { // a recording shows its own status
				p.setMic(platform.MicOff)
			}
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		opened := time.Now()
		ended, err := p.listen(ctx, &turns)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && !ended {
			continue
		}
		// Let the last utterances finish; if one of them was a stop, stay up
		// muted for the hotkeys rather than returning.
		turns.Wait()
		if err == nil && p.closedOnPurpose() {
			continue
		}
		if p.cfg.Reconnect <= 0 {
			return err
		}
		// The sound server is not up yet, restarted, or the device went
		// away: open the microphone again after a wait, keeping the
		// hotkeys. A stream that ran a while starts the waits afresh.
		why := "the microphone stream ended"
		if err != nil {
			why = err.Error()
		}
		if time.Since(opened) > MaxReconnect {
			retry.reset()
		}
		if retry.tries == 0 {
			p.logf("microphone: %s; opening it again until it works", why)
		}
		p.setMic(platform.MicOff)
		p.mu.Lock()
		p.mic.waiting = why
		p.mu.Unlock()
		if !retry.wait(ctx) {
			return ctx.Err()
		}
	}
}

// closedOnPurpose reports whether the microphone is muted (a stop) or
// wake-word listening is off, so a stream that ended is not a failure to
// retry.
func (p *Pipeline) closedOnPurpose() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.muted || p.wakeOff
}

// backoff is the wait between tries with Config.Reconnect: first, doubling
// up to MaxReconnect.
type backoff struct {
	first time.Duration
	next  time.Duration
	tries int
}

// wait sleeps for the next wait, or until ctx is done (then false).
func (b *backoff) wait(ctx context.Context) bool {
	if b.next <= 0 {
		b.next = b.first
	}
	t := time.NewTimer(b.next)
	defer t.Stop()
	b.tries++
	b.next = min(2*b.next, MaxReconnect)
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (b *backoff) reset() { b.next, b.tries = 0, 0 }

// micWorks is called at the first frame of each capture: a microphone Run
// was waiting to open again (Config.Reconnect) works again.
func (p *Pipeline) micWorks() {
	p.mu.Lock()
	was := p.mic.waiting
	p.mic.waiting = ""
	p.mu.Unlock()
	if was != "" {
		p.logf("microphone: open again")
	}
}

// logf writes to Config.Logf, if set.
func (p *Pipeline) logf(format string, args ...any) {
	if p.cfg.Logf != nil {
		p.cfg.Logf(format, args...)
	}
}

// keepHotkeys registers combos and serves them until ctx is done. When they
// cannot be registered (the desktop's shortcut service has not started yet)
// or their registration ends (it restarted), it registers them again after a
// wait (Config.Reconnect), and logs once when it starts waiting and once
// when they work again.
func (p *Pipeline) keepHotkeys(ctx context.Context, recs *sync.WaitGroup, combos []string) {
	retry := backoff{first: p.cfg.Reconnect}
	lost := false
	for ctx.Err() == nil {
		chans, err := p.registerHotkeys(ctx, combos)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if retry.tries == 0 {
				p.logf("hotkeys not registered yet (tried again until they are): %v", err)
				bus.Publish(p.d.Bus, Failed, Failure{State: Idle, Err: "hotkeys: " + err.Error()})
			}
			p.mu.Lock()
			p.hotkeyErrs = map[string]string{}
			for _, c := range combos {
				p.hotkeyErrs[c] = err.Error()
			}
			p.mu.Unlock()
			if !retry.wait(ctx) {
				return
			}
			continue
		}
		if retry.tries > 0 || lost {
			p.logf("hotkeys registered again")
		}
		served := time.Now()
		var loops sync.WaitGroup
		for _, ch := range chans {
			loops.Go(func() { p.hotkeyLoop(ctx, recs, ch) })
		}
		loops.Wait()
		if ctx.Err() != nil {
			return
		}
		// The desktop dropped them (its shortcut service or portal
		// restarted). Waits start afresh after a registration that held.
		lost = true
		if time.Since(served) > MaxReconnect {
			retry.reset()
		}
		p.logf("hotkeys: the desktop dropped them (its shortcut service restarted?); registering them again")
		if !retry.wait(ctx) {
			return
		}
	}
}

// registerHotkeys registers combos together, or, if that fails, each on its
// own, so that a key another app holds (say the command key) does not take
// dictation down with it. It fails only if none can be registered; the keys
// that failed are reported by HotkeyErrors and published as failures.
func (p *Pipeline) registerHotkeys(ctx context.Context, combos []string) ([]<-chan platform.HotkeyEvent, error) {
	in := p.d.Platform.Input()
	ch, err := in.Hotkeys(ctx, combos)
	if err == nil || len(combos) == 1 {
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.hotkeyErrs = nil
		p.mu.Unlock()
		return []<-chan platform.HotkeyEvent{ch}, nil
	}
	var chans []<-chan platform.HotkeyEvent
	failed := map[string]string{}
	for _, c := range combos {
		ch, cerr := in.Hotkeys(ctx, []string{c})
		if cerr != nil {
			failed[c] = cerr.Error()
			continue
		}
		chans = append(chans, ch)
	}
	if len(chans) == 0 {
		return nil, err
	}
	p.mu.Lock()
	p.hotkeyErrs = failed
	p.mu.Unlock()
	for _, c := range combos {
		if msg, ok := failed[c]; ok {
			bus.Publish(p.d.Bus, Failed, Failure{State: Idle, Err: "hotkey " + c + ": " + msg})
		}
	}
	return chans, nil
}

// HotkeyErrors returns, for each hotkey that could not be registered, why.
func (p *Pipeline) HotkeyErrors() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.hotkeyErrs)
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p *Pipeline) hotkeyLoop(ctx context.Context, recs *sync.WaitGroup, ch <-chan platform.HotkeyEvent) {
	for ev := range ch {
		switch ev.Hotkey {
		case p.cfg.StopHotkey:
			if ev.Pressed {
				p.stop(StopHotkey)
			}
		case p.cfg.DictateHotkey:
			p.talkKey(ctx, recs, ev, TriggerDictate, p.cfg.DictateMode)
		case p.cfg.CommandHotkey:
			p.talkKey(ctx, recs, ev, TriggerCommand, p.cfg.CommandMode)
		}
	}
}

// listen runs one microphone session. It reports ended=true if the stream
// ended on its own rather than being muted or cancelled.
func (p *Pipeline) listen(ctx context.Context, turns *sync.WaitGroup) (ended bool, err error) {
	mctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	if p.muted || p.wakeOff || p.rec != nil {
		p.mu.Unlock()
		return false, nil
	}
	p.micCancel = cancel
	var ring *rawRing
	if p.d.Wake != nil {
		ring = newRawRing(rawRingLen)
		p.raw = ring
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.micCancel = nil
		p.raw = nil
		p.mu.Unlock()
	}()

	defer p.disarm()        // a wake word nothing followed before the stream ended
	defer p.closeFollowUp() // and a follow-up window has no microphone without it
	frames, err := p.d.Platform.Audio().Capture(mctx, p.cfg.Mic, audio.Speech)
	if err != nil {
		return false, err
	}
	frames = p.trackCapture(mctx, frames)
	p.setMic(p.idleMic())
	frames = p.level(mctx, frames)

	var wakes <-chan speech.WakeEvent
	vadIn := frames
	if p.d.Wake != nil {
		var wakeIn <-chan audio.Frame
		wakeIn, vadIn = tee(mctx, frames, ring)
		wakes = p.d.Wake.Listen(mctx, wakeIn)
	}
	segs := p.d.VAD.Detect(mctx, vadIn)

	// A wake word that no command follows is dropped when this fires.
	var expire <-chan time.Time
	// The tray shows the microphone as capturing speech from a wake word
	// until the command is claimed or the wake expires.
	capturing := false
	defer func() {
		if capturing {
			p.setMic(p.idleMic())
		}
	}()
	idle := func() {
		if capturing {
			capturing = false
			p.setMic(p.idleMic())
		}
	}
	var wakeAt time.Time // when the last wake word was heard
	var probes sync.WaitGroup
	for segs != nil || wakes != nil {
		select {
		case <-expire:
			expire = nil
			if p.disarm() {
				bus.Publish(p.d.Bus, WakeExpired, Wake{})
			}
			idle()
		case w, ok := <-wakes:
			if !ok {
				wakes = nil
				continue
			}
			if w.Kind == speech.WakeKindBreakGlass {
				// The spotter heard the stop phrase right after a wake
				// word (ADR-0017): stop at once, without waiting for the
				// utterance to be transcribed.
				p.stop(StopVoice)
				continue
			}
			if p.dictating() || p.tapped() {
				continue // a dictation session needs no wake word (ADR-0045), nor does an enrollment (ADR-0077)
			}
			bus.Publish(p.d.Bus, WakeHeard, Wake{Keyword: w.Keyword, At: w.At})
			p.arm(TriggerWake, w.At, true)
			p.warmUp()
			expire = time.After(p.cfg.WakeWindow)
			wakeAt = time.Now()
			p.startHeadProbe(ctx, turns, &probes, wakeAt) // "Alfred, play" said in one breath
			p.earcon(mctx)
			capturing = true
			p.setMic(platform.Recording)
		case seg, ok := <-segs:
			if !ok {
				segs = nil
				continue
			}
			segAt := time.Now()
			c, ok := p.claimSegment(seg)
			if !ok {
				p.startHeadProbe(ctx, turns, &probes, wakeAt) // a short command kept as the head
				continue                                      // not addressed to Footman, or only the wake word
			}
			expire = nil
			idle()
			if c.trig == TriggerWake {
				c.wakeAt = wakeAt
			}
			turns.Go(func() { p.handleSegment(ctx, c, segAt) })
		}
	}
	if mctx.Err() == nil {
		// The stream ended: a head probe may still be transcribing the
		// command said in one breath with the wake word, and the deferred
		// disarm would make it drop that command as expired.
		probes.Wait()
	}
	return mctx.Err() == nil, nil
}

// earcon plays the short wake sound, unless there is none, it is switched off
// or quiet mode is on. It does not wait for the sound to end. The microphone
// stays open while it plays, so it is short and soft (audio.WakeEarcon); a
// speaker that leaks into the microphone adds a faint blip to the start of
// the command, which the second stage and the speech-to-text engine ignore,
// and a blip alone is shorter than MinCommand, so it never starts a turn.
func (p *Pipeline) earcon(ctx context.Context) { p.playCue(ctx, p.cfg.Earcon) }

// playCue plays a cue in the background if cueClip says it should play.
func (p *Pipeline) playCue(ctx context.Context, c audio.Clip) {
	c, ok := p.cueClip(c)
	if !ok {
		return
	}
	go func() {
		_ = p.d.Platform.Audio().Play(ctx, p.cfg.Speaker, audio.NewClipStream(c, 320))
	}()
}

// tee copies every frame to two unbuffered channels, the wake-word spotter's
// first. Because the copy to the spotter blocks until it is taken, a wake
// word is always reported before the VAD sees the frames after it, so the
// utterance that follows is never mistaken for unaddressed speech. Each
// frame is also written to ring (if any) before the spotter gets it, so the
// ring holds the audio up to a wake word when it is reported.
func tee(ctx context.Context, in <-chan audio.Frame, ring *rawRing) (first, second <-chan audio.Frame) {
	a, b := make(chan audio.Frame), make(chan audio.Frame)
	go func() {
		defer close(a)
		defer close(b)
		for f := range in {
			if ring != nil {
				ring.write(f)
			}
			for _, ch := range []chan audio.Frame{a, b} {
				select {
				case ch <- f:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return a, b
}

// level applies the level normaliser (ADR-0035) to captured frames when it is
// on. Each capture gets its own, so gain never carries between sessions.
func (p *Pipeline) level(ctx context.Context, in <-chan audio.Frame) <-chan audio.Frame {
	if !p.cfg.AGC {
		return in
	}
	return audio.NewAGC(audio.AGCConfig{MaxGainDB: p.cfg.AGCMaxGainDB}).Stream(ctx, in)
}
