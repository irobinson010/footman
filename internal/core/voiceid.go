package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
	speakerid "github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
)

// Speaker recognition (ADR-0077). A turn started by the wake word or heard in
// a follow-up window is scored against the owner's voice while it is being
// transcribed. What the voice may do is decided once, before the permission
// gate (decide), so fast-path rules and AI tools get the same answer. Turns
// from a push-to-talk key or the local API are the owner at the keyboard and
// are not checked.

// ErrUnknownVoice refuses a request from a voice that is not the owner's
// (speaker.mode limit), and ErrGuestVoice one from an allowed guest that is
// beyond a guest's level.
var (
	ErrUnknownVoice = errors.New("the voice is not the owner's, so only questions and reading things aloud are allowed (speaker.mode); do not try it another way")
	ErrGuestVoice   = errors.New("the voice is a guest's, and guests may not send, delete, run commands, start tasks or change settings; do not try it another way")
)

// GuestRequest asks the owner whether to let a voice in as a guest.
type GuestRequest struct {
	// Request is what the voice asked for and was refused.
	Request string
	// For is how long the guest would be allowed (speaker.guest_minutes).
	For time.Duration
}

// GuestConfirmer asks the owner, with a click only, whether to allow a
// voice as a guest. permissions.Broker implements it.
type GuestConfirmer interface {
	// AskGuest registers r and returns at once. done is called once, from
	// another goroutine: allowed only after a physical click, never a
	// spoken yes.
	AskGuest(r GuestRequest, done func(allowed bool, how string)) (id string, err error)
}

// Actions of SpeakerCheck.Action.
const (
	VoiceAllowed = "allowed" // the owner, a guest, an unverified voice, or a stop
	VoiceLimited = "limited" // an unknown voice in limit mode: questions and reading only
	VoiceIgnored = "ignored" // an unknown voice in owner-only mode, or its answer to a confirmation
)

// turnVoice is the checked voice of a turn, in its context.
type turnVoice struct {
	check speakerid.Check
	mode  speakerid.Mode
	// free is true for stop, cancel and quiet, which every voice may say.
	free bool
	// text is the request, for the guest offer.
	text string
}

type voiceKey struct{}

func withVoice(ctx context.Context, v *turnVoice) context.Context {
	return context.WithValue(ctx, voiceKey{}, v)
}

func voiceFrom(ctx context.Context) *turnVoice {
	v, _ := ctx.Value(voiceKey{}).(*turnVoice)
	return v
}

// stranger reports whether the turn's voice is unknown with recognition on:
// it gets a fresh conversation, so the owner's is not read out to it.
func stranger(ctx context.Context) bool {
	v := voiceFrom(ctx)
	return v != nil && v.mode != speakerid.ModeOff && v.check.Who == speakerid.Unknown
}

// voiceWait returns a started check's result: the check, the mode in effect,
// and false when nothing was checked.
type voiceWait func() (speakerid.Check, speakerid.Mode, bool)

func noVoiceCheck() (speakerid.Check, speakerid.Mode, bool) {
	return speakerid.Check{}, speakerid.ModeOff, false
}

// voiceActive reports the mode in effect, and whether voices are checked at
// all: a recognizer with a profile and speaker.mode not off.
func (p *Pipeline) voiceActive() (speakerid.Mode, bool) {
	if p.d.Speaker == nil {
		return speakerid.ModeOff, false
	}
	m := p.d.Speaker.Mode()
	return m, m != speakerid.ModeOff
}

// startVoiceCheck scores a's voice in the background, for a turn started by
// trig, so it runs alongside the transcription. Only wake-word and
// follow-up turns are checked.
func (p *Pipeline) startVoiceCheck(ctx context.Context, trig Trigger, a speech.Audio) voiceWait {
	if trig != TriggerWake && trig != TriggerFollowUp {
		return noVoiceCheck
	}
	mode, ok := p.voiceActive()
	if !ok {
		return noVoiceCheck
	}
	ch := make(chan speakerid.Check, 1)
	go func() { ch <- p.d.Speaker.Identify(ctx, a) }()
	return func() (speakerid.Check, speakerid.Mode, bool) { return <-ch, mode, true }
}

// anyVoicePhrases are what every voice may say, whatever speaker.mode is:
// stopping, cancelling and quieting are always safe (ADR-0077). They count
// only as the whole utterance.
var anyVoicePhrases = []string{
	"stop", "stop it", "stop that", "stop talking", "stop speaking", "stop the music",
	"cancel", "cancel that", "never mind", "nevermind", "forget it",
	"quiet", "be quiet", "quiet please", "shut up", "hush", "silence", "pause", "pause the music",
	"quiet mode", "quiet mode on", "turn on quiet mode", "go quiet", "enable quiet mode", "start quiet mode",
}

// anyVoiceMay reports whether text is one of anyVoicePhrases.
func anyVoiceMay(text string) bool {
	w := dropWords(dictation.NormWords(stripFillers(text)), "please")
	if len(w) == 0 {
		return false
	}
	return slices.Contains(anyVoicePhrases, strings.Join(w, " "))
}

// checkVoice waits for the turn's voice check and decides whether the turn
// goes on. It publishes SpeakerChecked and returns the context to handle
// the turn in, or false when the voice is ignored (owner-only mode).
func (p *Pipeline) checkVoice(ctx context.Context, id uint64, wait voiceWait, text string) (context.Context, bool) {
	c, mode, ok := wait()
	if !ok {
		return ctx, true
	}
	v := &turnVoice{check: c, mode: mode, free: anyVoiceMay(text) || p.cfg.Router.BreakGlass(TriggerWake, text), text: text}
	action := VoiceAllowed
	if c.Who == speakerid.Unknown && !v.free {
		action = VoiceLimited
		if mode == speakerid.ModeOwnerOnly {
			action = VoiceIgnored
		}
	}
	bus.Publish(p.d.Bus, SpeakerChecked, SpeakerCheck{Turn: id, Speaker: string(c.Who), Score: c.Score, Audio: c.Audio, Action: action, Err: errText(c.Err)})
	if action == VoiceIgnored {
		return ctx, false
	}
	return withVoice(ctx, v), true
}

// sensitiveTools are built-in tools and rules that change security or hand
// work on: no guest or unknown voice may use them (ADR-0077).
var sensitiveTools = []string{RunCommandTool, StartTaskTool, "settings", "set_setting", "persona"}

// voiceSensitive reports whether a call is security-sensitive for the
// speaker policy: a built-in sensitive tool, or one that always asks (an
// unapproved plugin's, run_command).
func voiceSensitive(spec plugins.ToolSpec) bool {
	return spec.AlwaysConfirm || (spec.Plugin == "" && slices.Contains(sensitiveTools, spec.Name))
}

// voiceAllows applies the speaker policy to a request at level: nil when the
// turn's voice may make it, else ErrUnknownVoice or ErrGuestVoice. A refusal
// of an unknown voice offers the owner to let it in as a guest.
func (p *Pipeline) voiceAllows(ctx context.Context, level plugins.Permission, sensitive bool) error {
	v := voiceFrom(ctx)
	if v == nil || v.free {
		return nil
	}
	switch speakerid.Decide(v.mode, v.check.Who, level, sensitive) {
	case speakerid.Allow:
		return nil
	}
	if v.check.Who == speakerid.Guest {
		return ErrGuestVoice
	}
	p.offerGuest(v)
	return ErrUnknownVoice
}

// voiceRefusal is what is said when the voice may not do what it asked.
func voiceRefusal(err error) string {
	if errors.Is(err, ErrGuestVoice) {
		return "Sorry, guests can't do that. Only the owner can."
	}
	return "Sorry, I don't know your voice, so I can only answer questions."
}

// offerGuest asks the owner, with a click only, whether to let v's voice in
// as a guest. One offer is open at a time, and none in owner-only mode.
func (p *Pipeline) offerGuest(v *turnVoice) {
	if p.d.Guests == nil || p.d.Speaker == nil || v.mode != speakerid.ModeLimit || v.check.Who != speakerid.Unknown || v.check.Voice.Empty() {
		return
	}
	p.mu.Lock()
	if p.guestAsking {
		p.mu.Unlock()
		return
	}
	p.guestAsking = true
	p.mu.Unlock()
	voice := v.check.Voice
	dur := p.d.Speaker.Settings().GuestFor
	_, err := p.d.Guests.AskGuest(GuestRequest{Request: v.text, For: dur}, func(allowed bool, how string) {
		p.mu.Lock()
		p.guestAsking = false
		p.mu.Unlock()
		if !allowed {
			return
		}
		until, err := p.d.Speaker.AllowGuest(voice)
		if err != nil {
			return
		}
		bus.Publish(p.d.Bus, GuestChanged, GuestChange{Allowed: true, Until: until, How: how})
		_, _ = p.d.Platform.Notifier().Notify(p.ctx, platform.Notification{Title: p.replyTitle(),
			Body: fmt.Sprintf("That voice is allowed as a guest until %s: questions and everyday things, but not sending, deleting, commands or settings.", until.Local().Format("15:04"))})
	})
	if err != nil {
		p.mu.Lock()
		p.guestAsking = false
		p.mu.Unlock()
	}
}

// EndGuests ends every guest's access at once (the settings page and
// `footman voice guests end`) and says how many there were.
func (p *Pipeline) EndGuests() int {
	if p.d.Speaker == nil {
		return 0
	}
	n := p.d.Speaker.EndGuests()
	if n > 0 {
		bus.Publish(p.d.Bus, GuestChanged, GuestChange{Ended: n, How: "click"})
	}
	return n
}

// answerVoiceOK reports whether a spoken answer to a confirmation, whose
// voice check wait started, may count: not when the voice is a guest's or
// unknown. It publishes SpeakerChecked for an answer that does not count.
func (p *Pipeline) answerVoiceOK(wait voiceWait) bool {
	c, _, ok := wait()
	if !ok || c.Who == speakerid.Owner || c.Who == speakerid.Unverified {
		return true
	}
	bus.Publish(p.d.Bus, SpeakerChecked, SpeakerCheck{Speaker: string(c.Who), Score: c.Score, Audio: c.Audio, Action: VoiceIgnored, Answer: true, Err: errText(c.Err)})
	return false
}

// Segment taps for voice enrollment.

// ErrNoMicrophone is returned by TapSegments when the always-on microphone
// is not listening.
var ErrNoMicrophone = errors.New("the microphone is not listening: turn listening on (footman listen on) and try again")

// ErrTapped is returned by TapSegments while another tap is open.
var ErrTapped = errors.New("a voice enrollment is already running")

// TapSegments hands every stretch of speech the VAD finds to the returned
// channel, instead of handling it, until stop is called: nothing is
// transcribed and no wake word is needed (voice enrollment, ADR-0077). A
// segment that arrives while the channel is full is dropped. It needs the
// always-on microphone to be listening.
func (p *Pipeline) TapSegments() (segs <-chan speech.Segment, stop func(), err error) {
	if p.Mic().State != MicOn {
		return nil, nil, ErrNoMicrophone
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tap != nil {
		return nil, nil, ErrTapped
	}
	ch := make(chan speech.Segment, 2)
	p.tap = ch
	p.clearArmLocked()
	p.closeFollowLocked()
	return ch, func() {
		p.mu.Lock()
		if p.tap == ch {
			p.tap = nil
		}
		p.mu.Unlock()
	}, nil
}

// tapped reports whether a voice enrollment is reading the segments.
func (p *Pipeline) tapped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tap != nil
}

// VoiceStatus is the recognizer's state, or false when there is none.
func (p *Pipeline) VoiceStatus() (speakerid.Status, bool) {
	if p.d.Speaker == nil {
		return speakerid.Status{}, false
	}
	return p.d.Speaker.Status(), true
}

// sayOnly says line as the turn's reply, spoken when replies are spoken and
// shown otherwise, with nothing else done.
func (p *Pipeline) sayOnly(ctx context.Context, id uint64, line string) error {
	typed, _ := ctx.Value(typedKey{}).(bool)
	if p.shouldSpeak(typed) {
		ctx = withSpeaker(ctx, p.newSpeaker(ctx, id))
	}
	return p.replyShown(ctx, id, line, line)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
