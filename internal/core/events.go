package core

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/platform"
)

// State is where the pipeline is (design §5).
type State int

// Pipeline states.
const (
	// Idle waits for the wake word or a hotkey.
	Idle State = iota + 1
	// Listening captures speech after the wake word or a hotkey.
	Listening
	// Transcribing turns the captured speech into text.
	Transcribing
	// Routing decides between dictation and a command (and checks for the
	// break-glass stop just before).
	Routing
	// Cleaning tidies dictated text: fillers, repeats, mid-dictation
	// commands.
	Cleaning
	// Inserting puts dictated text at the cursor.
	Inserting
	// Acknowledging starts the persona's acknowledgement clip.
	Acknowledging
	// FastPath runs a command matched locally, without the AI.
	FastPath
	// Thinking waits for the AI.
	Thinking
	// RunningTool runs a tool the AI asked for.
	RunningTool
	// Replying speaks or shows the reply.
	Replying
	// FollowUp listens, with no wake word, for the answer to a question
	// Footman just asked (ADR-0047). The microphone is live and the speech
	// is transcribed.
	FollowUp
)

var stateNames = [...]string{
	Idle: "idle", Listening: "listening", Transcribing: "transcribing", Routing: "routing",
	Cleaning: "cleaning", Inserting: "inserting", Acknowledging: "acknowledging",
	FastPath: "fast_path", Thinking: "thinking", RunningTool: "running_tool", Replying: "replying",
	FollowUp: "listening_followup",
}

// String returns the state's snake_case name, as used in API events.
func (s State) String() string {
	if s >= Idle && s <= FollowUp {
		return stateNames[s]
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// MarshalText implements encoding.TextMarshaler, so API events carry names.
func (s State) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// StateChange is published on every state change.
type StateChange struct {
	From, To State
	// Turn identifies the utterance being handled, or 0 when none is.
	Turn uint64
}

// Transcript is published when an utterance has been transcribed.
type Transcript struct {
	Turn    uint64
	Trigger Trigger
	Text    string
	// Audio is how long the transcribed audio was, and Took how long
	// speech-to-text took; both 0 for text that was not spoken.
	Audio, Took time.Duration
}

// Routed is published with the router's decision.
type Routed struct {
	Turn  uint64
	Route Route
}

// Insertion is published when dictated text has been inserted.
type Insertion struct {
	Turn   uint64
	Text   string
	Method dictation.InsertMethod
	// Latency is the time from the end of speech (the push-to-talk key
	// coming up) to the insertion finishing, or 0 when unknown.
	Latency time.Duration
	// Took is how long typing or pasting took.
	Took time.Duration
}

// Acknowledgement is published when the acknowledgement clip's first sample
// is handed to the audio player.
type Acknowledgement struct {
	Turn uint64
	// Latency is the time from the end of speech (the VAD handing over the
	// segment, or the push-to-talk key coming up) to the first sample, or 0
	// when unknown (text submitted through the API).
	Latency time.Duration
	// Lead is the time from the command starting to the first sample: how
	// long picking and starting the clip took.
	Lead time.Duration
	// Clip is the clip's length.
	Clip time.Duration
}

// FastPathRan is published when a command was handled by a fast-path rule.
type FastPathRan struct {
	Turn uint64
	Rule string
	Err  string `json:",omitempty"`
	// Reply is what the rule said back, if anything.
	Reply string `json:",omitempty"`
	// Confirmation is how the permission gate decided ("auto", "click",
	// "voice", "policy" or "timeout"). A refused rule has Err set and did
	// not run.
	Confirmation string `json:",omitempty"`
}

// ToolRan is published for each tool call the AI makes.
type ToolRan struct {
	Turn   uint64
	Name   string
	Args   json.RawMessage
	Result string
	// IsError is true when the tool failed, was refused or does not exist.
	IsError bool
	// Confirmation is how the permission gate decided ("auto", "click",
	// "voice", "policy" or "timeout"); empty for an unknown tool.
	Confirmation string `json:",omitempty"`
	// Drives is true for a tool that drives the screen; the action log then
	// records only the operation, app, role and counts from its arguments,
	// never typed text or element names (ADR-0046 section 9). It is not
	// sent on the API.
	Drives bool `json:"-"`
}

// SpeakerCheck is published for each spoken turn whose voice was checked
// (ADR-0077). It never carries audio or an embedding.
type SpeakerCheck struct {
	// Turn is the turn, or 0 for a spoken answer to a confirmation.
	Turn uint64
	// Speaker is who the voice was: "owner", "guest", "unknown",
	// "unverified" (too short to check) or "failed" (could not be checked).
	Speaker string
	// Score is the cosine similarity against the owner (or the guest
	// matched); 0 when unverified or failed.
	Score float64
	// Audio is how long the checked audio was.
	Audio time.Duration
	// Action is what was done: VoiceAllowed, VoiceLimited or VoiceIgnored.
	Action string
	// Answer is true for a spoken answer to a confirmation.
	Answer bool `json:",omitempty"`
	// Err is why speech long enough to check could not be checked (the
	// model would not load, say); the voice is then failed.
	Err string `json:",omitempty"`
}

// GuestChange is published when the owner allows a voice as a guest (with a
// click) or ends guest access (ADR-0077).
type GuestChange struct {
	// Allowed is true for a new guest, until Until.
	Allowed bool
	Until   time.Time
	// Ended is how many guests' access was ended.
	Ended int
	// How is how the owner decided ("click").
	How string
}

// Actors recorded in the action log (design §29): the owner (or, with
// speaker recognition, the voice recognized, ADR-0077), and local API
// clients.
const (
	ActorOwner = "owner"
	ActorAPI   = "api"
)

// SettingChange is published when a setting changed, whoever changed it: by
// voice, through the local API, or by editing the config file.
type SettingChange struct {
	// Key is the dotted key; Old and New are the values in file form
	// (empty when unset). Secret values are references, never secrets.
	Key, Old, New string
	// Actor is ActorOwner or ActorAPI.
	Actor string
	// How it was confirmed: "voice", "click", or "auto" when no
	// confirmation was needed (the local API, a hand edit).
	How string
	// Reason says what led to it, such as "config.set" or "config file
	// edited".
	Reason string
}

// Reply is published with what Footman says back.
type Reply struct {
	Turn uint64
	Text string
}

// StopSource says what triggered a break-glass stop.
type StopSource string

// Stop sources (ADR-0017).
const (
	StopVoice  StopSource = "voice"  // "<wake word>, stop everything"
	StopHotkey StopSource = "hotkey" // the stop hotkey
	StopCall   StopSource = "call"   // Pipeline.Stop: tray, API (`system.stop_everything`)
)

// Stopped is published after a break-glass stop.
type Stopped struct {
	Source StopSource
	// Jobs lists the IDs of the jobs that were cancelled.
	Jobs []string
	// Turns is how many in-flight utterances (including any speech) were
	// cancelled.
	Turns int
}

// JobEvent is published for every update from a background job.
type JobEvent struct {
	ID     string
	Prompt string
	Update jobs.Update
}

// Wake is published when the spotter hears a wake word, before the second
// stage checks it.
type Wake struct {
	Keyword string
	// At is the stream offset where the wake word ended.
	At time.Duration
}

// Reasons the second stage rejects a wake word (ADR-0041).
const (
	// WakeNoSpeech: the transcript was empty.
	WakeNoSpeech = "no_speech"
	// WakeNoMatch: the transcript did not start with a wake word.
	WakeNoMatch = "no_wake_word"
)

// WakeRejection is published when the second stage drops a wake: the
// transcript of the audio around the wake word did not start with one. The
// text is not included, unless Config.WakeDebug is on.
type WakeRejection struct {
	Turn   uint64
	Reason string
	// Audio is how long the checked audio was, and Took how long
	// speech-to-text took.
	Audio, Took time.Duration
	// Text is the transcript that did not start with a wake word. It is set
	// only with Config.WakeDebug (speech.wake.debug), so that wake matching
	// can be tuned; otherwise it is empty and never logged. The local API
	// does not send it.
	Text string
}

// What handled a command, in Outcome.Handler, besides a fast-path rule's
// name.
const (
	// HandlerAI is the AI provider.
	HandlerAI = "ai"
	// HandlerNoAI means no fast-path rule matched and there is no AI
	// provider.
	HandlerNoAI = "no_ai"
)

// Outcome is published when a routed turn has been handled, successfully or
// not. It carries no text, so it can be logged.
type Outcome struct {
	Turn    uint64
	Trigger Trigger
	Route   RouteKind
	// Handler is what handled a command: a fast-path rule's name,
	// HandlerAI or HandlerNoAI. Empty for dictation and RouteNone.
	Handler string
	// Err is why it failed, if it did ("context canceled" for a stop).
	Err string
}

// InboxChange is published when a notification is kept in the inbox
// (ADR-0054). It carries no text, so it can be logged.
type InboxChange struct {
	// Source is where the notification came from, such as "Teams".
	Source string `json:"source"`
	// Total and Unread count the messages kept now.
	Total  int `json:"total"`
	Unread int `json:"unread"`
}

// Announcement results (Announced.Result).
const (
	// AnnouncedSpoken: "New Teams message from Sam Lee. Read it?" was said.
	AnnouncedSpoken = "spoken"
	// AnnouncedRead: the messages were read out in full.
	AnnouncedRead = "read"
	// AnnouncedChime: the chime played.
	AnnouncedChime = "chime"
	// AnnouncedSkipped: nothing was said, for Reason.
	AnnouncedSkipped = "skipped"
)

// Announced is published when a burst of notifications has been announced or
// passed over. It carries no text, so it can be logged.
type Announced struct {
	// Result is one of the Announced constants.
	Result string `json:"result"`
	// Reason is why nothing was said: "quiet" (quiet mode), "quiet_hours",
	// "muted", "do_not_disturb", "no_voice" or "off".
	Reason string `json:"reason,omitempty"`
	// Count is how many messages the burst held.
	Count int `json:"count"`
}

// Failure is published when handling an utterance fails.
type Failure struct {
	Turn  uint64
	State State
	Err   string
}

// ListenSettings is published when wake-word listening or quiet mode changes.
type ListenSettings struct {
	// Wake is whether the microphone listens for the wake word (see
	// Pipeline.WakeListening); Quiet is quiet mode.
	Wake  bool `json:"wake"`
	Quiet bool `json:"quiet"`
}

// Topics the pipeline publishes on.
var (
	StateChanged = bus.NewTopic[StateChange]("pipeline.state")
	Transcribed  = bus.NewTopic[Transcript]("pipeline.transcript")
	RouteChosen  = bus.NewTopic[Routed]("pipeline.route")
	Inserted     = bus.NewTopic[Insertion]("pipeline.inserted")
	Acknowledged = bus.NewTopic[Acknowledgement]("pipeline.acknowledged")
	FastPathDone = bus.NewTopic[FastPathRan]("pipeline.fast_path")
	ToolCalled   = bus.NewTopic[ToolRan]("pipeline.tool")
	Replied      = bus.NewTopic[Reply]("pipeline.reply")
	StopDone     = bus.NewTopic[Stopped]("pipeline.stop")
	Failed       = bus.NewTopic[Failure]("pipeline.error")
	// WakeHeard is the spotter firing; WakeRejected the second stage
	// dropping it (ADR-0041).
	WakeHeard    = bus.NewTopic[Wake]("pipeline.wake")
	WakeRejected = bus.NewTopic[WakeRejection]("pipeline.wake_rejected")
	// WakeExpired is a wake word that no command followed within the wake
	// window; it is dropped silently (design §17), and only logged.
	WakeExpired = bus.NewTopic[Wake]("pipeline.wake_expired")
	// TurnDone reports how each routed turn ended, without its text.
	TurnDone = bus.NewTopic[Outcome]("pipeline.outcome")
	// MicChanged reports the microphone status, which the tray also shows
	// (design §29).
	MicChanged = bus.NewTopic[platform.TrayStatus]("pipeline.mic")
	// ListeningChanged reports wake-word listening or quiet mode being
	// switched on or off, for the tray menu.
	ListeningChanged = bus.NewTopic[ListenSettings]("pipeline.listening")
	// SettingChanged reports every setting change, for the action log.
	SettingChanged = bus.NewTopic[SettingChange]("settings.changed")
	// JobUpdated carries progress of background jobs.
	JobUpdated = bus.NewTopic[JobEvent]("jobs.update")
	// SpeakerChecked reports whose voice a spoken turn was (ADR-0077).
	SpeakerChecked = bus.NewTopic[SpeakerCheck]("pipeline.speaker")
	// GuestChanged reports a guest allowed or guest access ended.
	GuestChanged = bus.NewTopic[GuestChange]("speaker.guest")
	// InboxChanged reports a notification arriving in the inbox
	// (ADR-0054), with counts only: never the text.
	InboxChanged = bus.NewTopic[InboxChange]("notifications.inbox")
	// InboxAnnounced reports what became of arriving notifications: they
	// were announced, or why they were not (ADR-0054). No text.
	InboxAnnounced = bus.NewTopic[Announced]("notifications.announced")
)
