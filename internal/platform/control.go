package platform

import (
	"context"
	"time"
)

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

// FileEntry is one file or folder a file search found. Paths and names are
// personal: callers keep them out of logs and events (ADR-0067).
type FileEntry struct {
	// Path is the absolute path.
	Path string
	// Dir says the entry is a folder.
	Dir bool
	// Exec says an execute permission bit is set.
	Exec bool
	// Modified is the modification time; zero if unknown.
	Modified time.Time
}

// FileScan bounds one walk over the user's folders.
type FileScan struct {
	// Roots are the folders to walk. Empty means the platform's default
	// user folders (Documents, Downloads, Desktop, Pictures, Music, Videos).
	Roots []string
	// Exclude are folder names (a glob such as "node_modules" or "*.cache")
	// or absolute paths that are never entered.
	Exclude []string
	// Timeout and MaxEntries bound the walk; zero means the platform's
	// default. MaxDepth 0 means the platform's default depth.
	Timeout    time.Duration
	MaxEntries int
	MaxDepth   int
}

// FileList is the result of a walk.
type FileList struct {
	Entries []FileEntry
	// Truncated says the time or entry budget ran out before the walk
	// finished.
	Truncated bool
}

// FileSearch is an optional extension of Platform for finding the user's
// files by name (ADR-0067). The caller asks with a type assertion on the
// Platform. Every method returns an error wrapping ErrUnsupported where the
// platform cannot. Nothing here reads file contents, and nothing changes,
// moves or deletes a file.
type FileSearch interface {
	// RecentFiles lists the files the desktop remembers as recently used,
	// newest first, at most max (0 means 50). Missing files are left out.
	RecentFiles(ctx context.Context, max int) ([]FileEntry, error)
	// ListFiles walks the folders of scan within its budget and returns what
	// it saw. It never follows symbolic links, hidden folders or other
	// mounts, and never reads past the budget.
	ListFiles(ctx context.Context, scan FileScan) (FileList, error)
	// LookupFiles asks the desktop's own search index (KDE Baloo) for files
	// whose name has all of words. ErrUnsupported when there is no index.
	LookupFiles(ctx context.Context, words []string, max int) ([]FileEntry, error)
	// StatFile describes one path for opening: ErrNotFound when it is gone.
	StatFile(ctx context.Context, path string) (FileEntry, error)
	// FileFolders returns the user's folders by name: "documents",
	// "downloads", "desktop", "pictures", "music", "videos" and "home".
	FileFolders(ctx context.Context) (map[string]string, error)
}
