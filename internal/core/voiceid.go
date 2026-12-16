package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
// (speaker.mode limit), ErrGuestVoice one from an allowed guest that is
// beyond a guest's level, ErrUnverifiedVoice one said too briefly to tell
// whose voice it was, beyond a guest's level, and ErrVoiceUnchecked one whose
// voice could not be checked at all (recognition fails closed).
var (
	ErrUnknownVoice    = errors.New("the voice is not the owner's, so only questions and reading things aloud are allowed (speaker.mode); do not try it another way")
	ErrGuestVoice      = errors.New("the voice is a guest's, and guests may not send, delete, run commands, start tasks or change settings; do not try it another way")
	ErrUnverifiedVoice = errors.New("the request was too short to recognize the voice, so sending, deleting, running commands, starting tasks and changing settings are not allowed (speaker.mode); the owner can say it again with the wake word in one go; do not try it another way")
	ErrVoiceUnchecked  = errors.New("the voice could not be checked, so only questions and reading things aloud are allowed (speaker.mode); do not try it another way")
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
	VoiceAllowed = "allowed" // the owner, a guest, or a stop
	VoiceLimited = "limited" // an unverified voice (a guest's rights), or an unknown or unchecked one in limit mode (questions and reading only)
	VoiceIgnored = "ignored" // an unknown or unchecked voice in owner-only mode, or an answer to a confirmation that does not count
)

// turnVoice is the checked voice of a turn, in its context.
type turnVoice struct {
	check speakerid.Check
	mode  speakerid.Mode
	// free is true for stop, cancel and quiet, which every voice may say.
	// It lifts the speaker policy for the fast-path rule that handles
	// them, never for an AI turn (fastRuleKey).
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

// fastRuleKey marks the context of a fast-path rule's permission check:
// only there does a free phrase (stop, cancel, quiet) lift the policy.
type fastRuleKey struct{}

// stranger reports whether, with recognition on, the turn's voice was not
// recognized as the owner's (unknown, a guest, unverified or unchecked): it
// gets a fresh conversation, so the owner's is not read out to it, and may
// not clear the owner's.
func stranger(ctx context.Context) bool {
	v := voiceFrom(ctx)
	return v != nil && v.mode != speakerid.ModeOff && v.check.Who != speakerid.Owner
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

// defaultVoiceCheckTimeout is Config.VoiceCheckTimeout's default.
const defaultVoiceCheckTimeout = 2 * time.Second

// startVoiceCheck scores a's voice in the background, for a turn started by
// trig, so it runs alongside the transcription. alone, when set, is the
// command's own segment, which a holds after a wake word said on its own;
// it is scored too, and the lower verdict counts (Recognizer.IdentifyParts). Only wake-word and
// follow-up turns are checked. Waiting for the result is bounded: a check
// that has not finished VoiceCheckTimeout after the wait starts, or whose
// context ends, is Failed, which the policy treats as an unknown voice.
func (p *Pipeline) startVoiceCheck(ctx context.Context, trig Trigger, a, alone speech.Audio) voiceWait {
	if trig != TriggerWake && trig != TriggerFollowUp {
		return noVoiceCheck
	}
	mode, ok := p.voiceActive()
	if !ok {
		return noVoiceCheck
	}
	ch := make(chan speakerid.Check, 1)
	go func() { ch <- p.d.Speaker.IdentifyParts(ctx, a, alone) }()
	limit := p.cfg.VoiceCheckTimeout
	if limit <= 0 {
		limit = defaultVoiceCheckTimeout
	}
	var once sync.Once
	var got speakerid.Check
	return func() (speakerid.Check, speakerid.Mode, bool) {
		once.Do(func() {
			t := time.NewTimer(limit)
			defer t.Stop()
			select {
			case got = <-ch:
			case <-t.C:
				got = speakerid.Check{Who: speakerid.Failed, Audio: a.Duration(), Err: fmt.Errorf("the voice check took longer than %v", limit)}
			case <-ctx.Done():
				got = speakerid.Check{Who: speakerid.Failed, Audio: a.Duration(), Err: ctx.Err()}
			}
		})
		return got, mode, true
	}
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
func (p *Pipeline) checkVoice(ctx context.Context, id uint64, trig Trigger, wait voiceWait, text string) (context.Context, bool) {
	c, mode, ok := wait()
	if !ok {
		return ctx, true
	}
	v := &turnVoice{check: c, mode: mode, free: anyVoiceMay(text) || p.cfg.Router.BreakGlass(trig, text), text: text}
	action := VoiceAllowed
	switch {
	case v.free || c.Who == speakerid.Owner || c.Who == speakerid.Guest:
	case c.Who == speakerid.Unverified:
		action = VoiceLimited
	case mode == speakerid.ModeOwnerOnly:
		action = VoiceIgnored
	default:
		action = VoiceLimited
	}
	bus.Publish(p.d.Bus, SpeakerChecked, SpeakerCheck{Turn: id, Speaker: string(c.Who), Score: c.Score, Audio: c.Audio, Action: action, Err: errText(c.Err)})
	if action == VoiceIgnored {
		return ctx, false
	}
	return withVoice(ctx, v), true
}

// sensitiveTools are built-in tools and rules that change security or hand
// work on: no guest or unknown voice may use them (ADR-0077).
var sensitiveTools = []string{RunCommandTool, StartTaskTool, "settings", "set_setting", "persona", ProfilesRule}

// voiceSensitive reports whether a call is security-sensitive for the
// speaker policy: a built-in sensitive tool, or one that always asks (an
// unapproved plugin's, run_command).
func voiceSensitive(spec plugins.ToolSpec) bool {
	return spec.AlwaysConfirm || (spec.Plugin == "" && slices.Contains(sensitiveTools, spec.Name))
}

// voiceLevel is the level the speaker policy weighs a call at. A tool that
// drives the screen is at least Act, even one filed as Read (text_find moves
// the caret and the selection), so an unknown voice in `limit` mode cannot
// drive the screen; and once untrusted content is in the task it is Outward,
// as the gate counts it (ADR-0046 section 9.6, permissions.EffectiveLevel),
// so a guest cannot click or press what a page asked for.
func voiceLevel(spec plugins.ToolSpec, untrusted bool) plugins.Permission {
	level := spec.Permission
	if !spec.Drives {
		return level
	}
	if level == plugins.Read {
		level = plugins.Act
	}
	if untrusted && level != plugins.Destructive {
		level = plugins.Outward
	}
	return level
}

// voiceAllows applies the speaker policy to a request at level: nil when the
// turn's voice may make it, else ErrUnknownVoice, ErrGuestVoice,
// ErrUnverifiedVoice or ErrVoiceUnchecked. A free phrase (stop, cancel,
// quiet) lifts it only for the fast-path rule that handles it. A refusal of
// an unknown voice offers the owner to let it in as a guest.
func (p *Pipeline) voiceAllows(ctx context.Context, level plugins.Permission, sensitive bool) error {
	v := voiceFrom(ctx)
	if v == nil {
		return nil
	}
	if rule, _ := ctx.Value(fastRuleKey{}).(bool); rule && v.free {
		return nil
	}
	if speakerid.Decide(v.mode, v.check.Who, level, sensitive) == speakerid.Allow {
		return nil
	}
	switch v.check.Who {
	case speakerid.Guest:
		return ErrGuestVoice
	case speakerid.Unverified:
		return ErrUnverifiedVoice
	case speakerid.Unknown:
		p.offerGuest(v)
		return ErrUnknownVoice
	}
	return ErrVoiceUnchecked
}

// isVoiceRefusal reports whether err is a refusal by the speaker policy.
func isVoiceRefusal(err error) bool {
	return errors.Is(err, ErrUnknownVoice) || errors.Is(err, ErrGuestVoice) ||
		errors.Is(err, ErrUnverifiedVoice) || errors.Is(err, ErrVoiceUnchecked)
}

// voiceRefusal is what is said when the voice may not do what it asked.
func voiceRefusal(err error) string {
	switch {
	case errors.Is(err, ErrGuestVoice):
		return "Sorry, guests can't do that. Only the owner can."
	case errors.Is(err, ErrUnverifiedVoice):
		return "Sorry, that was too short for me to know your voice. Say it again with my name, in one go."
	case errors.Is(err, ErrVoiceUnchecked):
		return "Sorry, I couldn't check your voice, so I can only answer questions."
	}
	return "Sorry, I don't know your voice, so I can only answer questions."
}

// freeForAI drops a turn's free mark before it goes to the AI: a free
// phrase no fast-path rule handled ("hush") lifts no limit there. In
// owner-only mode, a voice the policy ignores gets no AI turn at all, and
// false is returned.
func freeForAI(ctx context.Context) (context.Context, bool) {
	v := voiceFrom(ctx)
	if v == nil || !v.free {
		return ctx, true
	}
	nv := *v
	nv.free = false
	if speakerid.Decide(nv.mode, nv.check.Who, plugins.Read, false) == speakerid.Ignore {
		return ctx, false
	}
	return withVoice(ctx, &nv), true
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

// answerVoiceOK reports whether a spoken answer (yes when yes is true) to a
// confirmation at level, whose voice check wait started, may count: always
// from the owner; from an unverified voice (a bare "yes" is too short to
// check) only a no, or a yes to a read or act confirmation, never to an
// outward, destructive or other one; never from a guest, an unknown voice
// or one that could not be checked. It publishes SpeakerChecked for an
// answer that does not count.
func (p *Pipeline) answerVoiceOK(wait voiceWait, level string, yes bool) bool {
	c, _, ok := wait()
	switch {
	case !ok || c.Who == speakerid.Owner:
		return true
	case c.Who == speakerid.Unverified && (!yes || level == plugins.Read.String() || level == plugins.Act.String()):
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

// adaptVoice folds the owner's voice of an accepted turn into the profile,
// when its check allows it (speaker.Recognizer.Adapt).
func (p *Pipeline) adaptVoice(ctx context.Context) {
	if v := voiceFrom(ctx); v != nil && p.d.Speaker != nil {
		p.d.Speaker.Adapt(v.check)
	}
}
