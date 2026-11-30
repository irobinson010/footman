package platform

import "context"

// VolumeControl is an optional extension of Platform for the system volume.
// The fast path checks for it with a type assertion.
type VolumeControl interface {
	// ChangeVolume raises or lowers the output volume by delta percentage
	// points.
	ChangeVolume(ctx context.Context, delta int) error
	// SetVolume sets the output volume to percent (0 to 100).
	SetVolume(ctx context.Context, percent int) error
	// SetMute mutes or unmutes the output.
	SetMute(ctx context.Context, muted bool) error
}

// MediaCommand is a media-player transport command.
type MediaCommand string

// Media commands.
const (
	MediaPlay     MediaCommand = "play"
	MediaPause    MediaCommand = "pause"
	MediaNext     MediaCommand = "next"
	MediaPrevious MediaCommand = "previous"
)

// MediaControl is an optional extension of Platform for the running media
// player (MPRIS on Linux). It returns an error wrapping ErrNotFound when no
// player is running.
type MediaControl interface {
	Media(ctx context.Context, cmd MediaCommand) error
}

// WindowOp is a state change of one window.
type WindowOp string

// Window operations.
const (
	WindowMinimize   WindowOp = "minimize"
	WindowMaximize   WindowOp = "maximize"
	WindowRestore    WindowOp = "restore" // undoes minimize, maximize and full screen
	WindowFullScreen WindowOp = "fullscreen"
	// WindowClose asks the window to close, as its close button does: the
	// app may ask about unsaved work. It never kills the process.
	WindowClose WindowOp = "close"
)

// Desktops describes the virtual desktops.
type Desktops struct {
	// Count is how many desktops there are.
	Count int
	// Current is the number of the shown desktop, 1-based.
	Current int
}

// WindowControl is an optional extension of Platform, found by a type
// assertion on Platform.Windows(), for what Windows cannot do: state changes,
// cycling and virtual desktops (ADR-0064). Methods return an error wrapping
// ErrUnsupported on a desktop that cannot, ErrNotFound for a window that is
// gone and ErrRange for a desktop number that does not exist.
type WindowControl interface {
	// Do changes the window with the given ID; "" means the active window.
	Do(ctx context.Context, id string, op WindowOp) error
	// Cycle activates the next (forward) or the previous window, like
	// Alt+Tab and Alt+Shift+Tab.
	Cycle(ctx context.Context, forward bool) error
	// Desktops reports the number of desktops and the shown one.
	Desktops(ctx context.Context) (Desktops, error)
	// GoToDesktop shows desktop n (1-based).
	GoToDesktop(ctx context.Context, n int) error
	// MoveToDesktop moves the window ("" is the active one) to desktop n
	// (1-based) and leaves the shown desktop alone.
	MoveToDesktop(ctx context.Context, id string, n int) error
}
