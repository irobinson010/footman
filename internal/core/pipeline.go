package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/commands"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
	speakerid "github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
)

// ErrBusy is returned by Submit while another utterance is being handled.
var ErrBusy = errors.New("core: busy with another utterance")

// Deps are the pipeline's collaborators. Bus, Platform and STT are required;
// the rest are optional, as noted.
type Deps struct {
	// Bus receives every event.
	Bus *bus.Bus
	// Platform provides input, launching, notifications, the tray and audio.
	Platform platform.Platform
	// VAD splits microphone audio into utterances. Run needs it.
	VAD speech.VAD
	// Wake spots the wake word. Nil means hotkeys only.
	Wake speech.WakeWord
	// STT transcribes utterances.
	STT speech.STT
	// TTS speaks replies. Nil means replies are shown as notifications.
	TTS speech.TTS
	// LLM answers commands the fast path does not match. Nil means only the
	// fast path works.
	LLM llm.Provider
	// Tools are offered to the LLM.
	Tools []plugins.Tool
	// Worker runs long tasks in the background. Nil means the AI is not
	// offered the start_task tool.
	Worker jobs.Worker
	// Layout decides what auto insertion can type. Nil means the platform
	// Input's own check when it has one (on Linux, the compositor's keymap),
	// else dictation.ASCIILayout.
	Layout dictation.Layout
	// Gate decides whether a tool call may run (default DefaultGate).
	Gate Gate
	// Finder finds files by spoken name for "open <file> and write". Nil
	// means that phrase says it cannot search.
	Finder FileFinder
	// Editor does text-aware editing in a dictation session (replace and
	// insert-after, ADR-0045). Nil means dictation.NoEditor, which supports
	// nothing.
	Editor dictation.TextEditor
	// Commands runs run_command's commands (ADR-0076). Nil means the AI is
	// never offered run_command, whatever commands.shell says.
	Commands commands.Runner
	// Speaker recognizes the owner's voice (ADR-0077). Nil means every
	// voice is the owner's, as does a recognizer without a profile or with
	// speaker.mode off.
	Speaker *speakerid.Recognizer
	// Guests asks the owner, by click only, to let a refused voice in as a
	// guest. Nil means no guest is ever offered.
	Guests GuestConfirmer
}

// Config is the pipeline's behaviour. The zero value is usable.
type Config struct {
	// WakeWords are stripped from the start of transcripts that kept them
	// (default "footman").
	WakeWords []string
	// DictateHotkey, CommandHotkey and StopHotkey are the global hotkeys Run
	// registers; empty ones are skipped.
	DictateHotkey, CommandHotkey, StopHotkey string
	// Mic and Speaker are device IDs; empty means the default.
	Mic, Speaker string
	// AGC levels the captured microphone audio before the VAD and wake word
	// (ADR-0035); AGCMaxGainDB caps its gain (0 means the default).
	AGC          bool
	AGCMaxGainDB float64
	// DictateMode and CommandMode say how the dictation and command hotkeys
	// work (default HoldToTalk).
	DictateMode, CommandMode TalkMode
	// ReleaseTail is how long a hold-to-talk recording goes on after the key
	// is released (default DefaultReleaseTail).
	ReleaseTail time.Duration
	// MaxUtterance caps one push-to-talk recording (default
	// DefaultMaxUtterance).
	MaxUtterance time.Duration
	// MinCommand is the least speech that must follow a wake word for the
	// utterance to count; shorter is a false wake and is passed over (zero
	// means any; the daemon uses DefaultMinCommand).
	MinCommand time.Duration
	// VoiceCheckTimeout is how long a turn waits, once transcribed, for
	// its speaker check (ADR-0077); a check that takes longer fails
	// closed. Zero means 2 s.
	VoiceCheckTimeout time.Duration
	// MaxCommand caps the audio of one command said after the wake word
	// (default DefaultMaxCommand).
	MaxCommand time.Duration
	// WakeWindow is how long after the wake word a command may start before
	// the wake is dropped (default DefaultWakeWindow).
	WakeWindow time.Duration
	// VerifyWake turns on the second stage of the wake word (ADR-0041): the
	// audio is transcribed from just before the wake word, and the turn is
	// dropped unless the transcript starts with a wake word (Router.MatchWake).
	// The daemon sets it from speech.wake.verify.
	VerifyWake bool
	// Quiet is quiet mode: no earcon or acknowledgement sound, and replies
	// are shown rather than spoken. See SetQuiet.
	Quiet bool
	// Earcon is a short sound played when the wake word is heard, and when a
	// follow-up window opens, unless quiet. Empty means none. It should be
	// brief and soft: the microphone stays open while it plays.
	Earcon audio.Clip
	// MissCue is a softer sound played when the second stage of the wake
	// word rejects a wake because speech was heard that did not start with a
	// wake word (ADR-0041), so the user knows to say it again. Empty means
	// none; quiet mode silences it too.
	MissCue audio.Clip
	// NoEarcon switches Earcon and MissCue off (config speech.wake.earcon
	// false). Change it while running with SetEarcon.
	NoEarcon bool
	// WakeDebug adds the transcript of a rejected wake to WakeRejection.Text,
	// so wake matching can be tuned (config speech.wake.debug). Off by
	// default: the text of speech that was not a command is otherwise never
	// logged. Change it while running with SetWakeDebug.
	WakeDebug bool
	// FollowUp turns on follow-up listening (config speech.followup.enabled,
	// ADR-0047); FollowUpTimeout is how long a window waits in silence
	// (default DefaultFollowUpTimeout) and FollowUpGuard the pause after
	// Footman's own speech (default DefaultFollowUpGuard). Change them while
	// running with SetFollowUp.
	FollowUp        bool
	FollowUpTimeout time.Duration
	FollowUpGuard   time.Duration
	// FollowMinConfidence is the lowest speech-to-text confidence at which
	// speech in a context window counts (ADR-0065). A transcript with no
	// confidence (0) always counts. 0 means DefaultFollowMinConfidence; a
	// negative value turns the check off.
	FollowMinConfidence float32
	// ContextTurns is how many exchanges the AI remembers across commands
	// (config ai.context.turns, ADR-0052); 0 means none. ContextTTL is how
	// long after the last one they are forgotten (config ai.context.ttl;
	// default DefaultContextTTL, negative means never). Change them while
	// running with SetContext.
	ContextTurns int
	ContextTTL   time.Duration
	// After is the timer for follow-up windows (default time.After).
	After func(time.Duration) <-chan time.Time
	// Insert is the dictation insert mode (default auto).
	Insert dictation.InsertMode
	// TypeMax is the longest text auto mode types (default
	// dictation.DefaultTypeMax).
	TypeMax int
	// Ack supplies the persona's acknowledgement clip, played as a command
	// starts (the clip bank, or FixedAck). Nil means none.
	Ack AckSource
	// Voice is the TTS voice for replies, until SetPersona.
	Voice speech.Voice
	// Speak is the reply policy (config replies.speak): "always",
	// "when-voice" (the default: only for requests that came by voice) or
	// "never". Change it while running with SetReplyPolicy.
	Speak string
	// Notify shows every reply as a notification too, even one that is
	// spoken (config replies.notify). A reply that is not spoken is always
	// shown. Change it while running with SetReplyNotify.
	Notify bool
	// QuietHours is a range like "22:00-07:00" with no spoken replies (config
	// replies.quiet_hours). Empty means none.
	QuietHours string
	// Now is the clock for quiet hours (default time.Now).
	Now func() time.Time
	// System is the LLM system prompt, until SetPersona.
	System string
	// Model overrides the provider's default model.
	Model string
	// MaxToolRounds caps LLM round trips per command (default 8).
	MaxToolRounds int
	// NoCommands turns spoken formatting commands off (config
	// dictation.commands = off).
	NoCommands bool
	// NoTerminal turns off switching to code mode when the focused app is a
	// terminal (config dictation.terminal_mode).
	NoTerminal bool
	// Language picks the phrase lists (default "en").
	Language string
	// Cleaner tidies dictation (default dictation.NewCleaner(nil, nil)).
	Cleaner *dictation.Cleaner
	// Router routes utterances (default NewRouter(WakeWords, nil, nil)).
	Router *Router
	// FastRules are tried before the LLM (default DefaultFastRules(nil)).
	FastRules []FastRule
	// Sites are the owner's own site aliases (spoken name to URL), on top of
	// DefaultSites. Besides "open <site>", a site the owner names by one of
	// these in an utterance is theirs to open even with untrusted content in
	// the task (ADR-0073).
	Sites map[string]string
	// Dictation is the voice-started dictation session's settings (config
	// dictation.notes_dir, stop_phrases and idle_timeout); see SetDictation.
	Dictation DictationConfig
	// Keys is the spoken key commands' settings (config keys.deny); see
	// SetKeys.
	Keys KeysConfig
	// HandsFree is the text-editing settings (config handsfree.*); see
	// SetHandsFree.
	HandsFree HandsFreeConfig
	// Files is the file search settings (config files.*); see SetFiles.
	Files FilesConfig
	// Reading is the settings of reading text aloud (config reading.*);
	// see SetReading.
	Reading ReadingConfig
	// Commands is the settings of run_command (config commands.*); see
	// SetCommands.
	Commands CommandsConfig
	// Net is the settings of the IP address commands (config net.*); see
	// SetNet.
	Net NetConfig
	// FocusTimeout, FocusSettle and FocusPoll time how a new note's window
	// is waited for (defaults DefaultFocusTimeout, DefaultFocusSettle and
	// DefaultFocusPoll). A negative FocusSettle means no pause.
	FocusTimeout, FocusSettle, FocusPoll time.Duration
	// StopCue is a short sound played when a dictation session ends, from
	// the clip bank. Nil means none. (The start of a session is already
	// marked by the acknowledgement clip.)
	StopCue AckSource
	// NotifyChime is the sound for notifications.announce = "chime"
	// (ADR-0054); none means that mode is silent.
	NotifyChime audio.Clip
	// NotifySettle, NotifyMaxWait and NotifyRetry time the announcement of
	// arriving notifications: how long after the latest one to wait for more
	// of a burst, the longest to wait in all, and how often to try again while
	// Footman is busy (defaults DefaultNotifySettle, DefaultNotifyMaxWait and
	// DefaultNotifyRetry).
	NotifySettle, NotifyMaxWait, NotifyRetry time.Duration
	// Reconnect, when positive, lets Run outlive a desktop that is not ready
	// yet or restarts (a daemon started early at login, KWin or PipeWire
	// restarting): hotkeys that cannot be registered, or whose registration
	// ends, are registered again, and a microphone stream that fails or ends
	// on its own is opened again, waiting Reconnect at first and doubling up
	// to MaxReconnect between tries. Zero means Run returns instead.
	Reconnect time.Duration
	// Logf, if set, is told when Run starts waiting for the desktop and when
	// it recovers (Reconnect).
	Logf func(format string, args ...any)
}

// MaxReconnect is the longest wait between tries with Config.Reconnect.
const MaxReconnect = 30 * time.Second

// Pipeline is the voice pipeline state machine. Create one with New, drive it
// with Run (microphone and hotkeys) or Submit (text), and stop everything with
// Stop. A Pipeline is safe for concurrent use.
type Pipeline struct {
	d         Deps
	cfg       Config
	formatter *dictation.Formatter
	// edit is the hands-free text editor: the open candidate list and the
	// last edit (edit.go).
	edit *handsfree.Engine
	// fb is the fallback for editing without accessibility, and the record of
	// what Footman typed (fallback.go, ADR-0069).
	fb *handsfree.Fallback
	// click is the click-by-name engine (ADR-0063); it shares no state with edit.
	click *handsfree.ClickEngine
	// win is the window and app control: its open candidate list or
	// question (windows.go).
	win *handsfree.WindowEngine
	// scr is the "keep scrolling" run, if one is going (scroll.go).
	scr scroller
	// files is the file search: its open candidate list (files.go).
	files *handsfree.FileEngine
	num   *handsfree.NumbersEngine

	// ctx bounds background jobs; Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup // job watchers

	mu         sync.Mutex
	state      State
	turnSeq    uint64
	busy       uint64 // the turn being handled, or 0
	turns      map[uint64]context.CancelFunc
	armed      Trigger
	armedAt    time.Duration // stream offset the wake word ended at, if armedTimed
	armedTimed bool
	// armedHead is the audio of a wake word said on its own, kept for the
	// second stage to check together with the command that follows
	// (VerifyWake).
	armedHead speech.Audio
	// armedRaw is the raw microphone audio around the wake word, taken from
	// rawRing when it was heard, so the second stage hears the wake word
	// even when the VAD never put it in a segment. When it is empty the
	// head comes from armedHead alone.
	armedRaw speech.Segment
	// armGen counts arms and disarms, so a head probe (wakehead.go) acts
	// only on the wake it was started for.
	armGen uint64
	// headProbed is true once armedHead, as it is now, has been probed.
	headProbed bool
	// voiceHead is the audio of a wake word said on its own, with or
	// without VerifyWake, kept so the speaker is checked on the wake word
	// and the command together (ADR-0077): a short command after a pause
	// is then long enough to check.
	voiceHead speech.Audio
	// raw is the ring of the microphone session in progress, or nil.
	raw *rawRing
	// recent is the last segment nothing claimed, cut to its last
	// wakeLookback, in case the spotter reports a wake word after the VAD
	// has ended its segment (VerifyWake, and the speaker check). It is
	// never transcribed unless a wake word follows.
	recent speech.Segment
	muted  bool
	// noticeCancel ends the spoken "the microphone is off" after a stop, if
	// it is still being said.
	noticeCancel context.CancelFunc
	wakeOff      bool          // wake listening switched off (SetWakeListening)
	quiet        bool          // quiet mode
	changed      chan struct{} // closed, and replaced, when muted, wakeOff or rec change
	micCancel    context.CancelFunc
	mic          micLoop
	rec          *recording // the push-to-talk recording, if any
	lastIns      Insertion
	codeMode     *bool // spoken code mode on/off; nil follows the focused app
	scratchLen   int   // characters of the last insertion "scratch that" can take back
	lastInsAt    time.Time
	sess         *dictSession // the voice-started dictation session, if any
	// holding is true from a wake-word command being claimed until its turn
	// is over; segments that end meanwhile wait in late, in case the command
	// starts a dictation session that should hear them (ADR-0045). They are
	// kept in memory and never transcribed otherwise.
	holding    bool
	late       []speech.Segment
	hotkeyErrs map[string]string // hotkeys that could not be registered
	jobSeq     int
	jobs       map[string]jobs.Job
	persona    Persona     // voice, system prompt and lines (SetPersona)
	system     string      // facts about the computer for the AI, or "" (SetSystemContext)
	webSearch  bool        // offer the AI web search, when the provider has it (SetWebSearch)
	fu         followUp    // the follow-up window and what goes with it (followup.go)
	mem        shortTerm   // the AI's conversation across commands (memory.go)
	nf         notifyState // the notification inbox and its announcements (notify.go)

	settingsOpen SettingsOpener // opens the settings page (settingsui.go)
	coach        coachState     // speech coaching (coaching.go)

	// tap, while a voice enrollment runs, takes every segment instead of
	// the pipeline (TapSegments, ADR-0077).
	tap chan speech.Segment
	// guestAsking is true while the owner is asked to allow a guest.
	guestAsking bool
}

// New builds a pipeline in the Idle state.
func New(d Deps, cfg Config) (*Pipeline, error) {
	if d.Bus == nil || d.Platform == nil || d.STT == nil {
		return nil, errors.New("core: Bus, Platform and STT are required")
	}
	if d.Layout == nil {
		if l, ok := d.Platform.Input().(dictation.Layout); ok {
			d.Layout = l
		} else {
			d.Layout = dictation.ASCIILayout{}
		}
	}
	if d.Gate == nil {
		d.Gate = DefaultGate{}
	}
	if cfg.WakeWords == nil {
		cfg.WakeWords = []string{"footman"}
	}
	if cfg.Insert == "" {
		cfg.Insert = dictation.InsertAuto
	}
	if cfg.DictateMode == "" {
		cfg.DictateMode = HoldToTalk
	}
	if cfg.CommandMode == "" {
		cfg.CommandMode = HoldToTalk
	}
	if cfg.ReleaseTail <= 0 {
		cfg.ReleaseTail = DefaultReleaseTail
	}
	if cfg.MaxUtterance <= 0 {
		cfg.MaxUtterance = DefaultMaxUtterance
	}
	if cfg.TypeMax <= 0 {
		cfg.TypeMax = dictation.DefaultTypeMax
	}
	if cfg.MaxCommand <= 0 {
		cfg.MaxCommand = DefaultMaxCommand
	}
	if cfg.WakeWindow <= 0 {
		cfg.WakeWindow = DefaultWakeWindow
	}
	if cfg.MaxToolRounds <= 0 {
		cfg.MaxToolRounds = 8
	}
	if cfg.FocusTimeout <= 0 {
		cfg.FocusTimeout = DefaultFocusTimeout
	}
	if cfg.FocusSettle == 0 {
		cfg.FocusSettle = DefaultFocusSettle
	} else if cfg.FocusSettle < 0 {
		cfg.FocusSettle = 0
	}
	if cfg.FocusPoll <= 0 {
		cfg.FocusPoll = DefaultFocusPoll
	}
	if cfg.FollowUpTimeout <= 0 {
		cfg.FollowUpTimeout = DefaultFollowUpTimeout
	}
	if cfg.Cleaner == nil {
		// Spoken commands are the formatter's job (ADR-0032).
		cfg.Cleaner = dictation.NewCleaner(nil, []dictation.DictationCommand{})
	}
	if cfg.Router == nil {
		cfg.Router = NewRouter(cfg.WakeWords, nil, nil)
	}
	if cfg.FastRules == nil {
		cfg.FastRules = DefaultFastRules(nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lang := cfg.Language
	if lang == "" {
		lang = "en"
	}
	pl := &Pipeline{
		d: d, cfg: cfg, formatter: dictation.NewFormatter(lang), edit: handsfree.NewEngine(), fb: handsfree.NewFallback(), click: handsfree.NewClickEngine(), win: handsfree.NewWindowEngine(), files: handsfree.NewFileEngine(), num: handsfree.NewNumbersEngine(), ctx: ctx, cancel: cancel,
		state: Idle, quiet: cfg.Quiet, changed: make(chan struct{}),
		turns:   map[uint64]context.CancelFunc{},
		jobs:    map[string]jobs.Job{},
		persona: Persona{Voice: cfg.Voice, System: cfg.System},
		fu:      followUp{enabled: cfg.FollowUp, timeout: cfg.FollowUpTimeout},
		nf:      newNotifyState(cfg.Now),
	}
	pl.setContextLocked(cfg.ContextTurns, cfg.ContextTTL)
	return pl, nil
}

// Close cancels every background job and waits for them to wind down. The
// pipeline must not be used afterwards.
func (p *Pipeline) Close() {
	p.cancel()
	p.wg.Wait()
}

// State returns the current state.
func (p *Pipeline) State() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// LastInsertion returns the most recent dictated insertion and when it
// finished; ok is false if nothing has been dictated yet.
func (p *Pipeline) LastInsertion() (ins Insertion, at time.Time, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastIns, p.lastInsAt, !p.lastInsAt.IsZero()
}

// Jobs returns the IDs of the background jobs that have not finished yet.
func (p *Pipeline) Jobs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.jobs))
}

// setStateLocked changes state and publishes it. p.mu must be held.
func (p *Pipeline) setStateLocked(to State, turn uint64) {
	if p.state == to {
		return
	}
	from := p.state
	p.state = to
	bus.Publish(p.d.Bus, StateChanged, StateChange{From: from, To: to, Turn: turn})
}

// setState changes state for turn, unless the turn has been cancelled by a
// stop (whose own state changes win).
func (p *Pipeline) setState(turn uint64, to State) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy == turn {
		p.setStateLocked(to, turn)
	}
}

// Arm starts listening for an utterance as if trig had fired: the next
// end of speech is handled as a wake-word, dictation or command utterance.
// Run calls it for the wake word and hotkeys; the tray and API may too.
func (p *Pipeline) Arm(trig Trigger) {
	p.arm(trig, 0, false)
}

// arm is Arm; for a wake word, at is the stream offset where it ended, so
// the command is cut from just before that point (timed is true).
func (p *Pipeline) arm(trig Trigger, at time.Duration, timed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed, p.armedAt, p.armedTimed = trig, at, timed
	p.armedHead = speech.Audio{}
	p.armedRaw = speech.Segment{}
	p.voiceHead = speech.Audio{}
	p.armGen++
	p.headProbed = false
	if !p.fu.confirm {
		p.closeFollowLocked() // a wake word starts a command of its own
	}
	if timed && p.recent.End > at-wakeLookback {
		head := trimFrom(p.recent, at-wakeLookback).Audio
		p.voiceHead = head // for the speaker check (ADR-0077)
		if p.cfg.VerifyWake {
			p.armedHead = head
		}
	}
	if timed && p.cfg.VerifyWake && p.raw != nil {
		// One copy per wake word, not per frame.
		if s, start := p.raw.slice(at-wakeRawHead, at); len(s) > 0 {
			p.armedRaw = speech.Segment{Start: start, End: start + audio.Speech.Duration(len(s)),
				Audio: speech.Audio{Format: audio.Speech, Samples: s}}
		}
	}
	p.recent = speech.Segment{}
	if p.busy == 0 {
		p.setStateLocked(Listening, 0)
	}
}

// disarm drops an armed wake that nothing followed, silently (design §17).
// It reports whether a wake was armed.
func (p *Pipeline) disarm() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.armed == 0 {
		return false
	}
	p.clearArmLocked()
	if p.busy == 0 && p.rec == nil {
		p.setStateLocked(Idle, 0)
	}
	return true
}

// clearArmLocked forgets the armed trigger. p.mu must be held.
func (p *Pipeline) clearArmLocked() {
	p.armed, p.armedTimed = 0, false
	p.armedHead = speech.Audio{}
	p.armedRaw = speech.Segment{}
	p.voiceHead = speech.Audio{}
	p.armGen++
}

// claim is a segment handed to the armed trigger.
type claim struct {
	trig Trigger
	seg  speech.Segment
	// verify means seg starts before the wake word and the transcript must
	// begin with one (ADR-0041).
	verify bool
	// wakeAt is when the wake word was heard, for the latency line; zero for
	// the other triggers.
	wakeAt time.Time
	// answer means seg came in a window that answers a confirmation, so it
	// is only ever a yes or no (ADR-0047).
	answer bool
	// context means seg came in a window that belongs to an open context:
	// only what the context accepts is handled (ADR-0065).
	context bool
	// voice, when set, is the audio the speaker is checked on (ADR-0077):
	// the command with the wake word said before it, when the command
	// alone (seg) does not hold it.
	voice speech.Audio
	// alone, when set, is the command's own segment, when the audio the
	// speaker is checked on puts a wake word said on its own in front of
	// it: the command is scored alone too (ADR-0077).
	alone speech.Audio
}

// voiceAudio is the audio c's speaker is checked on.
func (c claim) voiceAudio() speech.Audio {
	if len(c.voice.Samples) > 0 {
		return c.voice
	}
	return c.seg.Audio
}

// claimSegment hands seg to the armed trigger. For a wake word it first cuts
// the audio to the command: from a pre-roll before the end of the wake word
// (so the first word after it is not clipped, nor the wake word kept), to at
// most MaxCommand. A segment that ended before the wake word, or has less
// than MinCommand left after it (the wake word itself, said alone), is not
// claimed and the wake stays armed for the next one. ok is false then, or
// when nothing is armed.
//
// With VerifyWake the cut starts earlier, up to wakeLookback before the end
// of the wake word (at the start of the segment if that is later), so the
// second stage can hear the wake word itself. A wake word said alone is kept
// and put in front of the next segment, with a short gap.
func (p *Pipeline) claimSegment(seg speech.Segment) (c claim, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// One locked step, so a session that starts meanwhile cannot miss it
	// (ADR-0045): a running session takes every segment, and a segment no
	// one claimed while a wake-word command is being handled is kept for the
	// session that command may start.
	if t := p.tap; t != nil {
		// A voice enrollment reads every segment (ADR-0077).
		select {
		case t <- seg:
		default:
		}
		return claim{}, false
	}
	if s := p.sess; s != nil {
		s.push(seg)
		return claim{}, false
	}
	c, ok = p.claimLocked(seg)
	if !ok && p.holding && len(p.late) < maxLate {
		p.late = append(p.late, seg)
	}
	return c, ok
}

// claimLocked is claimSegment with p.mu held.
func (p *Pipeline) claimLocked(seg speech.Segment) (c claim, ok bool) {
	if p.armed == 0 {
		if c, ok := p.claimFollowUpLocked(seg); ok {
			return c, true
		}
		// Kept for the second stage, and for the speaker check (ADR-0077).
		p.recent = trimFrom(seg, seg.End-wakeLookback)
		return claim{}, false
	}
	if p.armedTimed {
		verify := p.cfg.VerifyWake
		if seg.End <= p.armedAt {
			if seg.End > p.armedAt-wakeLookback {
				// The spotter reports late, so a wake word said alone can
				// be a segment that ended before it did.
				head := trimFrom(seg, p.armedAt-wakeLookback).Audio
				p.voiceHead = head
				if verify {
					p.armedHead = head
					p.headProbed = false
				}
			}
			return claim{}, false
		}
		if seg.Start-p.armedAt > p.cfg.WakeWindow {
			// Expired in stream time; the timer in listen does the same in
			// wall-clock time, which runs faster than a fed-in file.
			p.clearArmLocked()
			if p.busy == 0 && p.rec == nil {
				p.setStateLocked(Idle, 0)
			}
			return claim{}, false
		}
		cut := p.armedAt - wakePreRoll
		if seg.End-max(cut, seg.Start) < max(p.cfg.MinCommand, time.Millisecond) {
			if seg.Start <= p.armedAt {
				head := trimFrom(seg, p.armedAt-wakeLookback).Audio
				p.voiceHead = head
				if verify {
					p.armedHead = head
					p.headProbed = false
				}
			}
			return claim{}, false
		}
		limit := p.cfg.MaxCommand
		if verify {
			cut = p.armedAt - wakeLookback
			limit += wakeLookback
		}
		// A segment that started well before the wake word was reported
		// holds it; one that did not needs the wake word kept from before.
		needHead := seg.Start >= p.armedAt-wakePreRoll
		// The speaker is checked on the wake word and the command together
		// (ADR-0077): without the second stage the cut below drops the
		// wake word, so the voice keeps it, and a wake word said on its
		// own before the command is put in front, with no gap.
		var voice, alone speech.Audio
		if !verify {
			voice = trimFrom(seg, p.armedAt-wakeLookback).Audio
			if n := audio.Speech.Samples(limit + wakeLookback); len(voice.Samples) > n {
				voice.Samples = voice.Samples[:n]
			}
			if h := p.voiceHead; needHead && len(h.Samples) > 0 {
				alone = voice
				voice.Samples = append(slices.Clone(h.Samples), voice.Samples...)
			}
		}
		seg = trimFrom(seg, cut)
		if n := audio.Speech.Samples(limit); len(seg.Audio.Samples) > n {
			seg.Audio.Samples = seg.Audio.Samples[:n]
		}
		if verify {
			if h := p.armedRaw; len(h.Audio.Samples) > 0 && seg.Start > h.Start {
				seg = withRawHead(h, seg)
			} else if needHead && len(p.armedHead.Samples) > 0 {
				alone = seg.Audio
				joined := make([]float32, 0, len(p.armedHead.Samples)+audio.Speech.Samples(wakeGap)+len(seg.Audio.Samples))
				joined = append(joined, p.armedHead.Samples...)
				joined = append(joined, make([]float32, audio.Speech.Samples(wakeGap))...)
				seg.Audio.Samples = append(joined, seg.Audio.Samples...)
			}
		}
		c = claim{trig: p.armed, seg: seg, verify: verify, voice: voice, alone: alone}
	} else {
		c = claim{trig: p.armed, seg: seg}
	}
	p.clearArmLocked()
	p.holding, p.late = true, nil
	return c, true
}

// maxLate is how many segments wait while a wake-word command is handled.
const maxLate = 32

// releaseLate forgets the segments held for a command that is over.
func (p *Pipeline) releaseLate() {
	p.mu.Lock()
	p.holding, p.late = false, nil
	p.mu.Unlock()
}

// withRawHead puts the raw audio around the wake word in front of seg, which
// starts after the raw audio does. If seg starts within the raw audio the two
// join with nothing between them; otherwise a short gap separates them, as it
// does a wake word said on its own.
func withRawHead(head, seg speech.Segment) speech.Segment {
	n := audio.Speech.Samples(seg.Start - head.Start)
	gap := 0
	if n > len(head.Audio.Samples) {
		n, gap = len(head.Audio.Samples), audio.Speech.Samples(wakeGap)
	}
	joined := make([]float32, 0, n+gap+len(seg.Audio.Samples))
	joined = append(joined, head.Audio.Samples[:n]...)
	joined = append(joined, make([]float32, gap)...)
	seg.Audio.Samples = append(joined, seg.Audio.Samples...)
	return seg
}

// trimFrom drops the audio of seg before the stream offset from.
func trimFrom(seg speech.Segment, from time.Duration) speech.Segment {
	if n := audio.Speech.Samples(from - seg.Start); n > 0 {
		seg.Audio.Samples = seg.Audio.Samples[min(n, len(seg.Audio.Samples)):]
		seg.Start = from
	}
	return seg
}

// beginTurn claims the pipeline for a new utterance. It returns 0 if another
// utterance is being handled.
func (p *Pipeline) beginTurn(ctx context.Context) (uint64, context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.beginTurnLocked(ctx)
}

// beginTurnLocked is beginTurn with p.mu held.
func (p *Pipeline) beginTurnLocked(ctx context.Context) (uint64, context.Context) {
	if p.busy != 0 {
		return 0, nil
	}
	p.turnSeq++
	id := p.turnSeq
	tctx, cancel := context.WithCancel(ctx)
	p.busy = id
	p.turns[id] = cancel
	return id, tctx
}

// endTurn releases the pipeline and returns to Idle, or to Listening if a
// trigger fired meanwhile.
func (p *Pipeline) endTurn(id uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cancel, ok := p.turns[id]; ok {
		cancel()
		delete(p.turns, id)
	}
	if p.busy != id {
		return
	}
	p.busy = 0
	if p.armed != 0 {
		p.setStateLocked(Listening, 0)
	} else if p.fu.open {
		p.setStateLocked(FollowUp, 0)
	} else {
		p.setStateLocked(Idle, 0)
	}
}

func (p *Pipeline) fail(turn uint64, err error) error {
	p.mu.Lock()
	st := p.state
	p.mu.Unlock()
	bus.Publish(p.d.Bus, Failed, Failure{Turn: turn, State: st, Err: err.Error()})
	return err
}

// Utterance is text to handle, as if it had been spoken after trig.
type Utterance struct {
	Trigger Trigger
	Text    string
	// Typed is true when the text did not come by voice (the local API's
	// say.text); the reply policy "when-voice" does not speak the reply.
	Typed bool
	// Ended is when the speech ended (the push-to-talk key came up), for
	// the latency reported with an insertion; zero if unknown.
	Ended time.Time
}

// Submit handles one utterance whose text is already known, such as text sent
// through the local API, and returns when the pipeline is idle again
// (long tasks keep running as jobs). A break-glass stop phrase after the wake
// word is honoured even while another utterance is being handled; anything
// else then fails with ErrBusy.
func (p *Pipeline) Submit(ctx context.Context, u Utterance) error {
	if p.cfg.Router.BreakGlass(u.Trigger, u.Text) {
		p.stop(StopVoice)
		return nil
	}
	id, tctx := p.beginTurn(ctx)
	if id == 0 {
		return ErrBusy
	}
	defer p.endTurn(id)
	return p.handle(tctx, id, u)
}

// handleSegment handles one utterance of captured speech.
// ended is when the VAD handed over the segment, the first moment the end of
// speech is known.
func (p *Pipeline) handleSegment(ctx context.Context, c claim, ended time.Time) {
	defer p.releaseLate()
	id, tctx := p.beginTurn(ctx)
	if id == 0 {
		p.handleBusySegment(ctx, c)
		return
	}
	if c.answer {
		// Said as the answer to a confirmation that has ended meanwhile:
		// it is not a command.
		p.endTurn(id)
		return
	}
	defer p.endTurn(id)
	p.transcribeAndHandle(tctx, id, c, ended)
}

// transcribeAndHandle transcribes the claimed audio for turn id and handles
// the text. ended is when the speech ended, if known. With c.verify, a
// transcript that does not start with a wake word is dropped (ADR-0041): it
// is reported on WakeRejected, without its text, and not on Transcribed.
func (p *Pipeline) transcribeAndHandle(ctx context.Context, id uint64, c claim, ended time.Time) {
	p.setState(id, Transcribing)
	start := time.Now()
	// Who is speaking is worked out alongside the transcript (ADR-0077).
	voice := p.startVoiceCheck(ctx, c.trig, c.voiceAudio(), c.alone)
	t, err := p.d.STT.Transcribe(ctx, c.seg.Audio)
	if err != nil {
		_ = p.fail(id, fmt.Errorf("transcribe: %w", err))
		return
	}
	took := time.Since(start)
	text := t.Text
	ctx = withClock(ctx, &turnClock{wakeAt: c.wakeAt, ended: ended, transcribe: took})
	if c.verify {
		rest, ok := p.cfg.Router.MatchWake(text)
		if !ok {
			reason := WakeNoMatch
			if len(dictation.NormWords(text)) == 0 {
				reason = WakeNoSpeech
			}
			rej := WakeRejection{Turn: id, Reason: reason, Audio: c.seg.Audio.Duration(), Took: took}
			p.mu.Lock()
			debug := p.cfg.WakeDebug
			p.mu.Unlock()
			if debug {
				rej.Text = text // opt-in, for tuning the match (speech.wake.debug)
			}
			bus.Publish(p.d.Bus, WakeRejected, rej)
			if reason == WakeNoMatch {
				// Speech was heard, but not a wake word: tell the user to
				// say it again. Silence (no_speech) is most likely a false
				// wake of the spotter, which needs no answer.
				p.playCue(p.ctx, p.cfg.MissCue)
			}
			return
		}
		text = rest
	}
	p.handleTranscript(ctx, id, c, t, text, took, ended, voice)
}

// handleTranscript handles the transcript t of claim c for turn id; text is
// what follows the wake word when it was checked. voice is the check of the
// speaker's voice started with the transcription: an unknown voice in
// owner-only mode is ignored here, before its words are published, and the
// rest carry the voice in the context for the speaker policy (ADR-0077).
func (p *Pipeline) handleTranscript(ctx context.Context, id uint64, c claim, t speech.Transcript, text string, took time.Duration, ended time.Time, voice voiceWait) {
	ctx, ok := p.checkVoice(ctx, id, c.trig, voice, text)
	if !ok {
		return
	}
	bus.Publish(p.d.Bus, Transcribed, Transcript{Turn: id, Trigger: c.trig, Text: t.Text, Audio: c.seg.Audio.Duration(), Took: took})
	if p.cfg.Router.BreakGlass(c.trig, text) {
		p.stop(StopVoice)
		return
	}
	if c.trig == TriggerFollowUp && c.context && !p.admitContextSpeech(t, text) {
		return
	}
	if c.trig == TriggerFollowUp && closesFollowUp(p.cfg.Router.Route(c.trig, text).Text) {
		p.closeFollowUp() // "never mind"
		return
	}
	// The turn is accepted: only now may the owner's voice in it adapt the
	// profile (ADR-0077).
	p.adaptVoice(ctx)
	// A dictation of it may be measured for coaching (ADR-0086).
	ctx = withDictSource(ctx, &dictSource{audio: c.seg.Audio, words: t.Words, keyboard: c.trig == TriggerDictate})
	_ = p.handle(ctx, id, Utterance{Trigger: c.trig, Text: text, Ended: ended})
}

// handle routes a transcribed utterance and acts on it.
func (p *Pipeline) handle(ctx context.Context, id uint64, u Utterance) error {
	if u.Trigger == TriggerFollowUp {
		p.consumeFollowUp()
		ctx = context.WithValue(ctx, followUpKey{}, true)
	} else {
		p.dropConvo() // a new request starts a new conversation
	}
	p.setState(id, Routing)
	r := p.cfg.Router.Route(u.Trigger, u.Text)
	bus.Publish(p.d.Bus, RouteChosen, Routed{Turn: id, Route: r})
	if u.Typed {
		ctx = context.WithValue(ctx, typedKey{}, true)
	}
	var err error
	out := Outcome{Turn: id, Trigger: u.Trigger, Route: r.Kind}
	switch r.Kind {
	case RouteDictation:
		if verr := p.voiceAllows(ctx, plugins.Act, false); verr != nil {
			// Typing is acting: not for a voice that may not (ADR-0077).
			out.Handler = "speaker"
			err = p.sayOnly(ctx, id, voiceRefusal(verr))
			break
		}
		err = p.dictate(ctx, id, r.Text, u.Ended)
	case RouteCommand:
		out.Handler, err = p.command(ctx, id, r.Text, u.Ended)
	}
	if err != nil {
		out.Err = err.Error()
	}
	bus.Publish(p.d.Bus, TurnDone, out)
	if r.Kind == RouteCommand {
		if tm, ok := clockFrom(ctx).timing(id, u.Trigger); ok {
			bus.Publish(p.d.Bus, Timing, tm)
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return p.fail(id, err)
	}
	return err
}

func (p *Pipeline) dictate(ctx context.Context, id uint64, text string, ended time.Time) error {
	p.setState(id, Cleaning)
	in := p.d.Platform.Input()
	ed, _ := in.(platform.InputEditing)
	terminal := ed != nil && ed.FocusedTerminal(ctx)
	p.mu.Lock()
	code := terminal && !p.cfg.NoTerminal
	if p.codeMode != nil {
		code = *p.codeMode
	}
	p.mu.Unlock()
	raw := text // as heard, fillers and all, for coaching
	scratchPrev := false
	if !code { // code mode drops fillers itself and keeps repeats ("dash dash")
		text = p.cfg.Cleaner.Clean(text)
	}
	if code || !p.cfg.NoCommands {
		r := p.formatter.Format(text, dictation.FormatState{Terminal: terminal, Code: code})
		text, scratchPrev = r.Text, r.ScratchPrev
		p.mu.Lock()
		if r.Code != code {
			p.codeMode = &r.Code
		}
		p.mu.Unlock()
	}
	if terminal {
		text = strings.NewReplacer("\r", " ", "\n", " ").Replace(text) // never Enter in a terminal
	}
	if scratchPrev && ed != nil {
		p.mu.Lock()
		n := p.scratchLen
		p.scratchLen = 0
		p.mu.Unlock()
		if n > 0 {
			if err := ed.Backspace(ctx, n); err != nil {
				return fmt.Errorf("scratch that: %w", err)
			}
			p.fb.Scratch()
		}
	}
	if text == "" {
		if scratchPrev {
			p.coachDictation(ctx, id, raw)
		}
		return nil
	}
	p.setState(id, Inserting)
	start := time.Now()
	m := dictation.ChooseInsert(p.cfg.Insert, text, p.d.Layout, p.cfg.TypeMax)
	if err := dictation.Insert(ctx, in, m, text); err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	ins := Insertion{Turn: id, Text: text, Method: m, Took: time.Since(start)}
	if !ended.IsZero() {
		ins.Latency = time.Since(ended)
	}
	p.mu.Lock()
	p.lastIns, p.lastInsAt = ins, time.Now()
	p.scratchLen = utf8.RuneCountInString(text)
	p.mu.Unlock()
	p.noteTyped(ctx, text, terminal)
	bus.Publish(p.d.Bus, Inserted, ins)
	p.coachDictation(ctx, id, raw)
	return nil
}

// command acts on a command and says what handled it: a fast-path rule's
// name, HandlerAI, or HandlerNoAI.
func (p *Pipeline) command(ctx context.Context, id uint64, text string, ended time.Time) (string, error) {
	before := p.contextExpiries()
	p.setState(id, Acknowledging)
	ack := p.playAck(ctx, id, ended)
	typed, _ := ctx.Value(typedKey{}).(bool)
	silent := new(bool)
	ctx = context.WithValue(ctx, silentKey{}, silent)
	flags := new(replyFlags)
	ctx = context.WithValue(ctx, replyFlagsKey{}, flags)
	var sp *speaker
	if p.shouldSpeak(typed) {
		sp = p.newSpeaker(ctx, id)
		ctx = withSpeaker(ctx, sp)
	}
	reply, handler, err := p.act(ctx, id, text)
	<-ack // don't talk over the acknowledgement
	if err == nil && reply == "" && !*silent {
		// It worked and there is nothing else to say.
		if reply = p.line(LineDone, ""); sp != nil {
			sp.streamedFinal = false
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		// A spending limit is not a fault: say what happened in plain
		// words, not the persona's error line. The caller still publishes
		// the failure.
		var be *llm.BudgetError
		if errors.As(err, &be) {
			if rerr := p.replyShown(ctx, id, be.Error(), be.Error()); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return handler, err
		}
		// Say the persona's error line; the caller still publishes the
		// failure.
		if l := p.line(LineError, ""); l != "" {
			if rerr := p.replyShown(ctx, id, l, l+"\n"+err.Error()); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return handler, err
		}
	}
	if err != nil || reply == "" {
		if sp != nil {
			sp.Abort()
		}
		return handler, err
	}
	shown := reply
	if flags.shown != "" {
		shown = flags.shown
	}
	if flags.reading && sp != nil {
		sp.shown, sp.literal = true, true
	}
	rerr := p.replyShown(ctx, id, reply, shown)
	if rerr == nil && ctx.Err() == nil && !flags.noFollowUp {
		if p.armContextFollowUp(ctx, before) {
			// A candidate list or question is open: listen for what it
			// accepts, and nothing else (ADR-0065).
		} else if sp != nil && endsWithQuestion(reply) {
			// Footman asked something aloud: listen for the answer (ADR-0047).
			p.openFollowUp(ctx, false)
		}
	}
	return handler, rerr
}

// act runs the fast path or the AI and returns what to say back, and what
// handled the command (see command).
func (p *Pipeline) act(ctx context.Context, id uint64, text string) (reply, handler string, err error) {
	match := stripFillers(text)
	p.hideNumbersFor(match)
	for _, rule := range p.cfg.FastRules {
		if rule.When != nil && !rule.When(p) {
			continue
		}
		var run FastAction
		// Fast-path rules pass the permission gate like tools do; the
		// command text is what the user is asked about. A rule that runs a
		// plugin tool passes the tool's own spec and arguments instead.
		spec := plugins.ToolSpec{Name: rule.Name, Permission: rule.Permission}
		args, _ := json.Marshal(map[string]string{"command": text})
		if rule.Tool != nil {
			toolArgs, ok := rule.Args(match)
			if !ok {
				continue
			}
			spec, args, run = rule.Tool.Spec(), toolArgs, toolAction(rule.Tool, toolArgs)
		} else {
			var ok bool
			if run, ok = rule.Match(match); !ok {
				continue
			}
		}
		p.setState(id, FastPath)
		// A free phrase (stop, cancel, quiet) is let through by the
		// speaker policy here, for the rule that handles it (ADR-0077).
		how, err := p.decide(context.WithValue(ctx, fastRuleKey{}, true), spec, args, false)
		if err != nil {
			bus.Publish(p.d.Bus, FastPathDone, FastPathRan{Turn: id, Rule: rule.Name, Err: "refused: " + err.Error(), Confirmation: how})
			if cerr := ctx.Err(); cerr != nil {
				return "", rule.Name, cerr
			}
			if isVoiceRefusal(err) {
				return voiceRefusal(err), rule.Name, nil
			}
			return "I can't do that: " + err.Error() + ".", rule.Name, nil
		}
		reply, err := run(ctx, p)
		ev := FastPathRan{Turn: id, Rule: rule.Name, Reply: reply, Confirmation: how}
		if f, _ := ctx.Value(replyFlagsKey{}).(*replyFlags); f != nil && f.private {
			ev.Reply = privateNote // personal text is spoken, never recorded (ADR-0054)
		}
		if err != nil {
			ev.Err = err.Error()
		}
		bus.Publish(p.d.Bus, FastPathDone, ev)
		if err != nil {
			return "", rule.Name, fmt.Errorf("fast path %s: %w", rule.Name, err)
		}
		return reply, rule.Name, nil
	}
	// A free phrase no rule handled lifts no limit for the AI (ADR-0077).
	ctx, ok := freeForAI(ctx)
	if !ok {
		if s, _ := ctx.Value(silentKey{}).(*bool); s != nil {
			*s = true
		}
		return "", "speaker", nil
	}
	if p.d.LLM == nil {
		return "Sorry, I can't do that without an AI provider.", HandlerNoAI, nil
	}
	reply, err = p.converse(ctx, id, text)
	return reply, HandlerAI, err
}

// AckSource supplies acknowledgement clips. Ack returns a random clip that
// is ready to play now, or false when there is none. It must not block: the
// acknowledgement exists to be instant.
type AckSource interface {
	Ack() (audio.Clip, bool)
}

type fixedAck audio.Clip

func (f fixedAck) Ack() (audio.Clip, bool) {
	c := audio.Clip(f)
	return c, len(c.Samples) > 0
}

// FixedAck is an AckSource that always returns c (none if c is empty).
func FixedAck(c audio.Clip) AckSource { return fixedAck(c) }

// playAck starts the acknowledgement clip and returns a channel closed when it
// has finished. When the first sample is handed to the player it publishes
// Acknowledged; ended is when the speech ended, if known.
func (p *Pipeline) playAck(ctx context.Context, id uint64, ended time.Time) <-chan struct{} {
	done := make(chan struct{})
	var clip audio.Clip
	ok := false
	if p.cfg.Ack != nil && !p.Quiet() {
		clip, ok = p.cfg.Ack.Ack()
	}
	if !ok || len(clip.Samples) == 0 {
		close(done)
		return done
	}
	began := time.Now()
	st := &ackStream{Stream: audio.NewClipStream(clip, 320), publish: func(at time.Time) {
		a := Acknowledgement{Turn: id, Clip: clip.Duration(), Lead: at.Sub(began)}
		if !ended.IsZero() {
			a.Latency = at.Sub(ended)
		}
		bus.Publish(p.d.Bus, Acknowledged, a)
		markAck(ctx)
	}}
	go func() {
		defer close(done)
		_ = p.d.Platform.Audio().Play(ctx, p.cfg.Speaker, st)
	}()
	return done
}

// ackStream reports the moment the player first reads a sample.
type ackStream struct {
	audio.Stream
	once    sync.Once
	publish func(time.Time)
}

func (s *ackStream) Recv() (audio.Frame, error) {
	f, err := s.Stream.Recv()
	if err == nil {
		s.once.Do(func() { s.publish(time.Now()) })
	}
	return f, err
}

// replyShown speaks text in the persona's voice and also shows shown as a
// notification (replies.notify), or only shows it when the reply policy,
// quiet mode or quiet hours say not to speak. A reply the AI streamed has
// mostly been spoken already; this waits for the rest.
func (p *Pipeline) replyShown(ctx context.Context, id uint64, text, shown string) error {
	p.setState(id, Replying)
	logged := text
	if f, _ := ctx.Value(replyFlagsKey{}).(*replyFlags); f != nil && f.private {
		logged = privateNote // personal text is spoken, never put on the bus (ADR-0054, ADR-0070)
	}
	bus.Publish(p.d.Bus, Replied, Reply{Turn: id, Text: logged})
	sp := speakerFrom(ctx)
	if sp == nil || p.notifyReplies() {
		// The notification outlives the turn.
		_, err := p.d.Platform.Notifier().Notify(p.ctx, platform.Notification{Title: p.replyTitle(), Body: shown})
		if sp == nil {
			return err
		}
		// It is spoken too, so a notification that failed does not fail
		// the reply.
		sp.shown = true
	}
	if !sp.streamedFinal {
		sp.Break()
		sp.Feed(text)
	}
	return sp.Finish()
}

// Stop is the break-glass stop for the hotkey, the tray and the API
// (ADR-0017): it cancels every job and in-flight utterance (which stops any
// speech) and mutes the microphone until Unmute.
func (p *Pipeline) Stop() { p.stop(StopCall) }

func (p *Pipeline) stop(src StopSource) {
	p.mu.Lock()
	if p.noticeCancel != nil {
		p.noticeCancel() // an earlier "I've turned the microphone off" is over
		p.noticeCancel = nil
	}
	turns := len(p.turns)
	for id, cancel := range p.turns {
		cancel()
		delete(p.turns, id)
	}
	running := slices.Collect(maps.Values(p.jobs))
	ids := slices.Sorted(maps.Keys(p.jobs))
	// Forget the jobs now rather than when their watcher sees the final
	// update, so a later stop never reports a job this one already cancelled.
	clear(p.jobs)
	p.busy = 0
	p.clearArmLocked()
	p.closeFollowLocked()
	p.click.Reset()
	p.scr.stop() // and ends a "keep scrolling" run
	p.win.Reset()
	p.files.Reset()
	p.fb.Reset()     // and forgets what was typed
	p.num.Reset()    // and takes the numbers off the screen
	p.edit.Reset()   // and drops an open candidate list (ADR-0046 section 9.10)
	p.forgetLocked() // the break-glass stop forgets the conversation too
	if p.rec != nil {
		p.rec.cancel() // the audio so far is discarded
		p.rec = nil
	}
	p.muted = true
	if p.sess != nil {
		p.sess.end(EndStopped)
	}
	p.pauseWakeLocked()
	p.setStateLocked(Idle, 0)
	p.mu.Unlock()

	for _, j := range running {
		j.Cancel()
	}
	p.setMic(platform.MicOff)
	bus.Publish(p.d.Bus, StopDone, Stopped{Source: src, Jobs: ids, Turns: turns})
	p.wg.Go(p.tellStopped) // the stop must not wait for speech
}

// stoppedNotice is what the owner is told after a stop: the microphone is
// off, and how to turn it back on. It names the configured dictation hotkey.
func (p *Pipeline) stoppedNotice() string {
	if k := strings.TrimSpace(p.cfg.DictateHotkey); k != "" {
		return "Stopped. I've turned the microphone off; press " + k + " or run footman listen on to turn it back on."
	}
	return "Stopped. I've turned the microphone off; run footman listen on to turn it back on."
}

// tellStopped says, or in quiet mode only shows, that a stop turned the
// microphone off (ADR-0073). It is spoken unless quiet mode, quiet hours or
// replies.speak say not to, and shown when it is not spoken or when replies
// are shown too (replies.notify). Pressing a push-to-talk key or
// `footman listen on` while it is being said cuts it short.
func (p *Pipeline) tellStopped() {
	text := p.stoppedNotice()
	speak := p.shouldSpeak(false)
	p.mu.Lock()
	if !p.muted { // unmuted again already
		p.mu.Unlock()
		return
	}
	var (
		id   uint64
		tctx context.Context
	)
	if speak {
		p.turnSeq++
		id = p.turnSeq
		var cancel context.CancelFunc
		tctx, cancel = context.WithCancel(p.ctx)
		p.noticeCancel = cancel
	}
	notify := !speak || p.cfg.Notify
	p.mu.Unlock()
	if notify {
		_, _ = p.d.Platform.Notifier().Notify(p.ctx, platform.Notification{Title: p.replyTitle(), Body: text})
	}
	if speak {
		sp := p.newSpeaker(tctx, id)
		sp.Feed(text)
		_ = sp.Finish()
	}
}

// Muted reports whether the microphone is muted by a stop.
func (p *Pipeline) Muted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.muted
}

// Unmute reopens the microphone after a stop.
func (p *Pipeline) Unmute() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unmuteLocked()
}

func (p *Pipeline) unmuteLocked() {
	if p.noticeCancel != nil {
		p.noticeCancel() // the microphone is on again: stop saying it is off
		p.noticeCancel = nil
	}
	if p.muted {
		p.muted = false
		p.notifyLocked()
	}
}

// notifyLocked wakes the microphone loop to look at muted, wakeOff and rec
// again. p.mu must be held.
func (p *Pipeline) notifyLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// pauseWakeLocked closes the wake-listening microphone, if open, and wakes
// the loop to see why. p.mu must be held.
func (p *Pipeline) pauseWakeLocked() {
	if p.micCancel != nil {
		p.micCancel()
	}
	p.notifyLocked()
}

// SetWakeListening turns always-on wake-word listening on or off while the
// daemon runs (the CLI and API toggle). Off closes the microphone, leaving
// only push-to-talk; it has no effect without a wake-word engine. Turning it
// on also turns the microphone back on after a stop (ADR-0073), so
// `footman listen on` is the way back without a key.
func (p *Pipeline) SetWakeListening(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if on {
		p.unmuteLocked()
	}
	if p.wakeOff == !on {
		return
	}
	p.wakeOff = !on
	defer p.publishListeningLocked()
	if on {
		p.notifyLocked()
		return
	}
	p.clearArmLocked()
	if p.sess != nil {
		p.sess.end(EndListening) // it could not hear anything now
	}
	p.pauseWakeLocked()
	if p.busy == 0 && p.rec == nil {
		p.setStateLocked(Idle, 0)
	}
}

// WakeListening reports whether the microphone is listening for the wake
// word: there is an engine and it has not been switched off.
func (p *Pipeline) WakeListening() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.d.Wake != nil && !p.wakeOff
}

// SetEarcon turns the wake earcon, the follow-up listening cue and the
// "didn't catch that" cue on or off while running (speech.wake.earcon). Quiet
// mode silences them as well.
func (p *Pipeline) SetEarcon(on bool) {
	p.mu.Lock()
	p.cfg.NoEarcon = !on
	p.mu.Unlock()
}

// SetWakeDebug turns the transcript in rejected-wake reports on or off while
// running (speech.wake.debug).
func (p *Pipeline) SetWakeDebug(on bool) {
	p.mu.Lock()
	p.cfg.WakeDebug = on
	p.mu.Unlock()
}

// cueClip returns c, the clip of a cue, if it should play now: it is not
// empty, cues are not switched off and quiet mode is off.
func (p *Pipeline) cueClip(c audio.Clip) (audio.Clip, bool) {
	p.mu.Lock()
	off := p.cfg.NoEarcon
	p.mu.Unlock()
	if off || len(c.Samples) == 0 || p.Quiet() {
		return audio.Clip{}, false
	}
	return c, true
}

// SetQuiet turns quiet mode on or off: no earcon or acknowledgement sound,
// and replies are shown as notifications rather than spoken.
func (p *Pipeline) SetQuiet(on bool) {
	p.mu.Lock()
	changed := p.quiet != on
	p.quiet = on
	if changed {
		p.publishListeningLocked()
	}
	p.mu.Unlock()
}

// publishListeningLocked publishes ListeningChanged. p.mu must be held.
func (p *Pipeline) publishListeningLocked() {
	bus.Publish(p.d.Bus, ListeningChanged, ListenSettings{Wake: p.d.Wake != nil && !p.wakeOff, Quiet: p.quiet})
}

// WakeAvailable reports whether there is a wake-word engine at all; without
// one only push-to-talk works and SetWakeListening has no effect.
func (p *Pipeline) WakeAvailable() bool { return p.d.Wake != nil }

// Quiet reports whether quiet mode is on.
func (p *Pipeline) Quiet() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.quiet
}

func (p *Pipeline) setMic(s platform.TrayStatus) {
	_ = p.d.Platform.Notifier().SetTray(p.ctx, s)
	bus.Publish(p.d.Bus, MicChanged, s)
}
