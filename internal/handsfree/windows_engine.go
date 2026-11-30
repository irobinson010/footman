package handsfree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// DefaultKeepsState are the applications that keep their own state and
// restore it, so "close this window" does not ask about them first. A
// terminal or an editor is not here: it may hold a running command or unsaved
// work, so it is asked about (ADR-0064).
var DefaultKeepsState = []string{
	"org.kde.dolphin", "org.kde.okular", "org.kde.gwenview", "org.kde.spectacle",
	"brave-browser", "brave", "firefox", "org.mozilla.firefox", "google-chrome", "chromium", "chromium-browser",
}

// maxListed is how many candidates are read aloud.
const maxListed = 5

// WindowEnv is what the window engine needs for one command.
type WindowEnv struct {
	// Windows lists and focuses windows.
	Windows platform.Windows
	// Control is the optional state-change and desktop interface; nil on a
	// desktop that has none.
	Control platform.WindowControl
	// Launcher starts an app when none of its windows is open.
	Launcher platform.Launcher
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// TTL is how long a candidate list or a question stays open; 0 means
	// DefaultPendingTTL.
	TTL time.Duration
}

func (e WindowEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e WindowEnv) ttl() time.Duration {
	if e.TTL > 0 {
		return e.TTL
	}
	return DefaultPendingTTL
}

// WindowReply is what to say, and what the result means.
type WindowReply struct {
	// Say is the short spoken line. It may carry window titles, so it is
	// kept out of logs and events.
	Say string
	// Safe is Say without titles: what the AI tools return and what is
	// logged. Empty means Say is already safe.
	Safe string
	// Refused says nothing was done on purpose or because it could not be.
	Refused bool
	// Asks says Say ends with a question or a list to answer.
	Asks bool
	// Matches is the number of windows a name matched.
	Matches int
}

// Private reports whether Say must stay out of logs.
func (r WindowReply) Private() bool { return r.Safe != "" }

// SafeText is the reply with no titles.
func (r WindowReply) SafeText() string {
	if r.Safe != "" {
		return r.Safe
	}
	return r.Say
}

func refuseWin(say string) WindowReply { return WindowReply{Say: say, Refused: true} }

type winKind int

const (
	winPick    winKind = iota + 1 // a list of windows to pick from
	winConfirm                    // "close this window?" waiting for yes
)

type winPending struct {
	kind winKind
	ids  []string // winPick: the candidates; winConfirm: the one window
	exp  time.Time
}

// WindowEngine runs window commands. Its only state is the open candidate
// list or question, which is a follow-up context (#120).
type WindowEngine struct {
	doMu sync.Mutex

	mu    sync.Mutex
	pend  *winPending
	keeps func(app string) bool
}

// NewWindowEngine returns an engine with nothing open. Applications in
// DefaultKeepsState are closed without asking.
func NewWindowEngine() *WindowEngine { return &WindowEngine{} }

// SetKeepsState sets which applications close without asking. nil restores
// the default list.
func (e *WindowEngine) SetKeepsState(f func(app string) bool) {
	e.mu.Lock()
	e.keeps = f
	e.mu.Unlock()
}

func (e *WindowEngine) keepsState(app string) bool {
	e.mu.Lock()
	f := e.keeps
	e.mu.Unlock()
	if f != nil {
		return f(app)
	}
	return slices.Contains(DefaultKeepsState, strings.ToLower(strings.TrimSuffix(app, ".desktop")))
}

// KeepsStateList builds the function for SetKeepsState from a list of
// application identifiers.
func KeepsStateList(apps []string) func(string) bool {
	set := map[string]bool{}
	for _, a := range apps {
		set[strings.ToLower(strings.TrimSuffix(a, ".desktop"))] = true
	}
	return func(app string) bool { return set[strings.ToLower(strings.TrimSuffix(app, ".desktop"))] }
}

type winContext struct {
	kind winKind
	exp  time.Time
}

func (c winContext) Name() string {
	if c.kind == winConfirm {
		return "confirm"
	}
	return "candidates"
}
func (c winContext) Expires() time.Time { return c.exp }
func (c winContext) Accepts(text string) bool {
	r, ok := ParseReply(text)
	return ok && winReplyOK(c.kind, r)
}

// winReplyOK says which answers each kind of question takes.
func winReplyOK(k winKind, r Reply) bool {
	switch r.Kind {
	case ReplyCancel, ReplyNo:
		return true
	case ReplyYes:
		return k == winConfirm
	case ReplyNth, ReplyLast, ReplyNext, ReplyPrevious:
		return k == winPick
	}
	return false
}

// Context returns the open follow-up context, or nil.
func (e *WindowEngine) Context() FollowContext { return e.ContextAt(time.Now()) }

// ContextAt is Context at a given time.
func (e *WindowEngine) ContextAt(now time.Time) FollowContext {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pend == nil || now.After(e.pend.exp) {
		return nil
	}
	return winContext{kind: e.pend.kind, exp: e.pend.exp}
}

// Reset closes the open list or question (the break-glass stop).
func (e *WindowEngine) Reset() {
	e.mu.Lock()
	e.pend = nil
	e.mu.Unlock()
}

func (e *WindowEngine) setPending(p *winPending) {
	e.mu.Lock()
	e.pend = p
	e.mu.Unlock()
}

func (e *WindowEngine) take(now time.Time) *winPending {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pend
	if p != nil && now.After(p.exp) {
		e.pend = nil
		return nil
	}
	return p
}

// winFailure turns a platform error into a spoken refusal where it is one.
func winFailure(err error) (WindowReply, error) {
	switch {
	case errors.Is(err, platform.ErrUnsupported):
		return refuseWin("This desktop can't do that yet."), nil
	case errors.Is(err, platform.ErrNotFound):
		return refuseWin("That window is gone."), nil
	}
	return WindowReply{}, err
}

// Do runs one command. A refusal is a WindowReply with Refused set and a nil
// error; the error is for failures of the desktop itself.
func (e *WindowEngine) Do(ctx context.Context, env WindowEnv, cmd WindowCommand) (WindowReply, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	e.setPending(nil)
	switch cmd.Op {
	case WinSwitch:
		return e.doSwitch(ctx, env, cmd)
	case WinList:
		return doList(ctx, env)
	case WinClose:
		return e.doClose(ctx, env)
	}
	if env.Control == nil {
		return refuseWin("This desktop can't do that yet."), nil
	}
	c := env.Control
	var (
		say string
		err error
	)
	switch cmd.Op {
	case WinNext:
		err, say = c.Cycle(ctx, true), "Next window."
	case WinPrevious:
		err, say = c.Cycle(ctx, false), "Previous window."
	case WinMinimize:
		err, say = c.Do(ctx, "", platform.WindowMinimize), "Minimized."
	case WinMaximize:
		err, say = c.Do(ctx, "", platform.WindowMaximize), "Maximized."
	case WinRestore:
		err, say = c.Do(ctx, "", platform.WindowRestore), "Restored."
	case WinFullScreen:
		err, say = c.Do(ctx, "", platform.WindowFullScreen), "Full screen."
	case WinGoDesktop:
		err, say = c.GoToDesktop(ctx, cmd.Desktop), "Desktop "+strconv.Itoa(cmd.Desktop)+"."
	case WinMoveDesktop:
		err, say = c.MoveToDesktop(ctx, "", cmd.Desktop), "Moved to desktop "+strconv.Itoa(cmd.Desktop)+"."
	default:
		return WindowReply{}, fmt.Errorf("window command %d: unknown", cmd.Op)
	}
	if errors.Is(err, platform.ErrRange) {
		return e.noSuchDesktop(ctx, env, cmd.Desktop), nil
	}
	if err != nil {
		if (cmd.Op == WinNext || cmd.Op == WinPrevious) && errors.Is(err, platform.ErrNotFound) {
			return refuseWin("There's no other window."), nil
		}
		return winFailure(err)
	}
	return WindowReply{Say: say}, nil
}

func (e *WindowEngine) noSuchDesktop(ctx context.Context, env WindowEnv, n int) WindowReply {
	if d, err := env.Control.Desktops(ctx); err == nil && d.Count > 0 {
		return refuseWin(fmt.Sprintf("There are only %d desktops.", d.Count))
	}
	return refuseWin(fmt.Sprintf("There is no desktop %d.", n))
}

func doList(ctx context.Context, env WindowEnv) (WindowReply, error) {
	ws, err := env.Windows.List(ctx)
	if err != nil {
		return winFailure(err)
	}
	if len(ws) == 0 {
		return WindowReply{Say: "No windows are open."}, nil
	}
	var names []string
	for _, w := range ws {
		l := AppLabel(w.App)
		if !slices.Contains(names, l) {
			names = append(names, l)
		}
	}
	say := fmt.Sprintf("%d %s open: %s.", len(ws), plural(len(ws), "window", "windows"), spokenList(names))
	return WindowReply{Say: say, Matches: len(ws)}, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func spokenList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func (e *WindowEngine) doSwitch(ctx context.Context, env WindowEnv, cmd WindowCommand) (WindowReply, error) {
	ws, err := env.Windows.List(ctx)
	if err != nil {
		return winFailure(err)
	}
	m := MatchWindows(cmd.Query, cmd.ByTitle, ws)
	hits := m.Windows
	if len(hits) > 1 {
		// "switch to Konsole" with Konsole in front means the other one.
		if a, err := env.Windows.Active(ctx); err == nil {
			if other := slices.DeleteFunc(slices.Clone(hits), func(w platform.Window) bool { return w.ID == a.ID }); len(other) > 0 {
				hits = other
			}
		}
	}
	switch len(hits) {
	case 0:
		if !cmd.Launch || env.Launcher == nil {
			return refuseWin(fmt.Sprintf("I couldn't find a window called %s.", cmd.Query)), nil
		}
		if err := env.Launcher.OpenApp(ctx, cmd.Query); err != nil {
			if errors.Is(err, platform.ErrNotFound) {
				return refuseWin(fmt.Sprintf("I couldn't find a window or an app called %s.", cmd.Query)), nil
			}
			return WindowReply{}, err
		}
		return WindowReply{Say: "Opening " + cmd.Query + "."}, nil
	case 1:
		if err := env.Windows.Focus(ctx, hits[0].ID); err != nil {
			return winFailure(err)
		}
		return WindowReply{Say: "Switching to " + AppLabel(hits[0].App) + ".", Matches: 1}, nil
	}
	return e.askWhich(env, hits), nil
}

// askWhich opens a candidate list and reads it. The titles tell the windows
// of one app apart; the safe text has only the count.
func (e *WindowEngine) askWhich(env WindowEnv, hits []platform.Window) WindowReply {
	p := &winPending{kind: winPick, exp: env.now().Add(env.ttl())}
	var say strings.Builder
	fmt.Fprintf(&say, "%d windows match. ", len(hits))
	for i, w := range hits {
		p.ids = append(p.ids, w.ID)
		if i < maxListed {
			fmt.Fprintf(&say, "%d, %s", i+1, AppLabel(w.App))
			if t := shortTitle(w.Title); t != "" {
				say.WriteString(": " + t)
			}
			say.WriteString(". ")
		}
	}
	say.WriteString("Which one?")
	e.setPending(p)
	return WindowReply{
		Say: say.String(), Safe: fmt.Sprintf("%d windows match; asked the user which one.", len(hits)),
		Asks: true, Matches: len(hits),
	}
}

// shortTitle trims a title to what is worth reading aloud.
func shortTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if r := []rune(t); len(r) > 40 {
		t = string(r[:40])
	}
	return t
}

func (e *WindowEngine) doClose(ctx context.Context, env WindowEnv) (WindowReply, error) {
	if env.Control == nil {
		return refuseWin("This desktop can't do that yet."), nil
	}
	a, err := env.Windows.Active(ctx)
	if err != nil {
		if errors.Is(err, platform.ErrNotFound) {
			return refuseWin("No window is active."), nil
		}
		return winFailure(err)
	}
	if e.keepsState(a.App) {
		if err := env.Control.Do(ctx, a.ID, platform.WindowClose); err != nil {
			return winFailure(err)
		}
		return WindowReply{Say: "Closed."}, nil
	}
	e.setPending(&winPending{kind: winConfirm, ids: []string{a.ID}, exp: env.now().Add(env.ttl())})
	return WindowReply{
		Say:  "Close " + AppLabel(a.App) + "? It may have unsaved work.",
		Asks: true, Matches: 1,
	}, nil
}

// Answer handles a reply to the open list or question. ok is false when
// nothing is open or the reply is not for it, so the words reach the other
// rules.
func (e *WindowEngine) Answer(ctx context.Context, env WindowEnv, r Reply) (WindowReply, bool, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	p := e.take(env.now())
	if p == nil || !winReplyOK(p.kind, r) {
		return WindowReply{}, false, nil
	}
	if r.Kind == ReplyCancel || r.Kind == ReplyNo {
		e.setPending(nil)
		return WindowReply{Say: "Okay."}, true, nil
	}
	if p.kind == winConfirm {
		e.setPending(nil)
		if env.Control == nil {
			return refuseWin("This desktop can't do that yet."), true, nil
		}
		if err := env.Control.Do(ctx, p.ids[0], platform.WindowClose); err != nil {
			rep, err := winFailure(err)
			return rep, true, err
		}
		return WindowReply{Say: "Closed."}, true, nil
	}
	var i int
	switch r.Kind {
	case ReplyNth:
		i = r.N - 1
	case ReplyLast:
		i = len(p.ids) - 1
	default: // next and previous: the list is read in order, so say which
		return WindowReply{Say: "Say the first one, the second one, or cancel.", Asks: true}, true, nil
	}
	if i < 0 || i >= len(p.ids) {
		return WindowReply{Say: fmt.Sprintf("There are only %d.", len(p.ids)), Refused: true, Asks: true}, true, nil
	}
	e.setPending(nil)
	if err := env.Windows.Focus(ctx, p.ids[i]); err != nil {
		rep, err := winFailure(err)
		return rep, true, err
	}
	return WindowReply{Say: "Okay."}, true, nil
}
