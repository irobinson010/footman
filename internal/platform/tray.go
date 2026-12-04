package platform

import "context"

// TrayBusy is what the assistant is doing, apart from the microphone: the
// tray icon shows it when the microphone itself is not recording.
type TrayBusy int

// What the assistant is doing.
const (
	// TrayIdle means nothing is being handled.
	TrayIdle TrayBusy = iota
	// TrayWorking means an utterance is being transcribed, routed, run or
	// answered by the AI.
	TrayWorking
	// TraySpeaking means a reply is being spoken or shown.
	TraySpeaking
)

// TrayConfirmation is a confirmation waiting for the owner, as the tray menu
// lists it.
type TrayConfirmation struct {
	// ID is what TrayHost.Answer takes.
	ID string
	// Title is the one-line question; Detail shows what would run or change.
	Title, Detail string
}

// TrayState is everything the tray menu shows besides the microphone status,
// which arrives through Notifier.SetTray.
type TrayState struct {
	// Persona is the active persona's name ("" if unknown).
	Persona string
	// Busy is what the assistant is doing now.
	Busy TrayBusy
	// WakeAvailable is whether there is a wake-word engine at all; without
	// one only push-to-talk works and the listening switch is disabled.
	WakeAvailable bool
	// Listening is whether the microphone listens for the wake word: it is
	// switched on and not muted by a stop.
	Listening bool
	// Quiet is quiet mode.
	Quiet bool
	// SettingsAvailable is whether the local settings page can be opened.
	SettingsAvailable bool
	// Pending are the confirmations waiting for an answer, oldest first.
	Pending []TrayConfirmation
}

// Pages of the local settings page that the tray opens (TrayHost.OpenSettings).
const (
	// TrayPageSettings is the settings page itself.
	TrayPageSettings = ""
	// TrayPagePlugins is the plugins section.
	TrayPagePlugins = "plugins"
)

// TrayHost is what the tray icon reads and does. The daemon supplies it; the
// tray calls it from its own goroutines, so every method must be safe for
// concurrent use and return quickly (start slow work in the background).
// Every action is the owner's own click on the icon.
type TrayHost interface {
	// State returns what the menu shows now.
	State() TrayState
	// SetListening switches wake-word listening on or off. On also unmutes
	// the microphone after a stop.
	SetListening(on bool)
	// SetQuiet switches quiet mode.
	SetQuiet(on bool)
	// StopEverything is the break-glass stop: cancel all work and speech and
	// mute the microphone (ADR-0017).
	StopEverything()
	// Answer allows or denies the pending confirmation id, as a click.
	Answer(id string, allow bool)
	// OpenSettings opens the local settings page at page (a TrayPage
	// constant), if there is one.
	OpenSettings(page string)
	// Quit stops the daemon cleanly.
	Quit()
}

// TrayMenu is implemented by a Notifier that can show a tray icon with a
// menu (on Linux, a StatusNotifierItem). Others have no tray and the daemon
// carries on without one.
type TrayMenu interface {
	// StartTray shows the icon until ctx ends, then removes it. The returned
	// function asks the tray to read host.State again; it is cheap, never
	// blocks and may be called from any goroutine. The microphone status
	// comes from the Notifier's SetTray. StartTray fails if there is no
	// desktop session to show the icon on; a desktop that has no tray yet is
	// not a failure, the icon appears when one starts.
	StartTray(ctx context.Context, host TrayHost) (refresh func(), err error)
}
