package handsfree

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// The scroll engine (ADR-0066): turns a ScrollCommand into an accessibility
// scroll or key presses. It has no state; "keep scrolling" is a loop the
// pipeline runs with ScrollStep.

// DefaultScrollLines is how many lines a plain "scroll down" moves
// (handsfree.scroll_lines).
const DefaultScrollLines = 5

// ScrollConfig holds the handsfree.* settings of scrolling.
type ScrollConfig struct {
	// Lines is how many arrow presses "scroll down" makes; "a bit" is half
	// and "a lot" three times as many. 0 means DefaultScrollLines.
	Lines int
	// Interval is the pause between steps of "keep scrolling"; 0 means
	// DefaultScrollInterval.
	Interval time.Duration
	// Max is the longest a "keep scrolling" run lasts; 0 means
	// DefaultScrollMax.
	Max time.Duration
}

// Defaults of a "keep scrolling" run: a step of a few lines every 150 ms, for
// at most 30 seconds, so a missed "stop" cannot scroll forever.
const (
	DefaultScrollInterval = 150 * time.Millisecond
	DefaultScrollMax      = 30 * time.Second
)

// StepEvery is the pause between steps of a run.
func (c ScrollConfig) StepEvery() time.Duration {
	if c.Interval <= 0 {
		return DefaultScrollInterval
	}
	return c.Interval
}

// MaxRun is the longest a run lasts.
func (c ScrollConfig) MaxRun() time.Duration {
	if c.Max <= 0 {
		return DefaultScrollMax
	}
	return c.Max
}

func (c ScrollConfig) lines() int {
	if c.Lines <= 0 {
		return DefaultScrollLines
	}
	return min(c.Lines, MaxRepeat/3)
}

// Rung is the step of the ladder a scroll used.
type Rung string

// The rungs, best first. A pointer axis event is the last rung of ADR-0046
// section 5 and needs the pointer grant (#119); it is not built, so a command
// never reaches for a pointer.
const (
	RungA11y Rung = "a11y"
	RungKeys Rung = "keys"
	RungNone Rung = "none"
)

// ScrollEnv is what the engine needs from its host, built per command.
type ScrollEnv struct {
	// A11y is nil when the platform has no accessibility backend; scrolling
	// then goes by keys, so it works with screen control off.
	A11y platform.Accessibility
	// Keys presses keys; nil means the desktop cannot.
	Keys platform.InputKeys
	// Terminal says whether the focused app is a terminal, however the
	// host can tell (the input's own report, the accessibility role).
	Terminal func(ctx context.Context) bool
	// Guard and IsTerminal are the section 9 rules for elements.
	Guard      Guard
	IsTerminal func(app, role string) bool
	Config     ScrollConfig
	// Deny is the chords never pressed by voice.
	Deny DenyList
}

// ScrollReply is what a scroll command did.
type ScrollReply struct {
	// Say is what to speak; empty for a scroll that worked, because the
	// result is on the screen.
	Say string
	// Refused says nothing was done on purpose or because it cannot be.
	Refused bool
	Rung    Rung
}

func (e ScrollEnv) terminal(ctx context.Context) bool {
	return e.Terminal != nil && e.Terminal(ctx)
}

// ScrollSteps is the keys that make cmd in an app that is (or is not) a
// terminal, and why not when there are none. In a terminal only the scrollback
// keys are used, which move the view and send nothing to the shell; Tab, Space
// and the arrows are never used there, because they complete, type or recall
// history.
func ScrollSteps(cmd ScrollCommand, terminal bool, cfg ScrollConfig) (Sequence, string) {
	n := cfg.lines()
	lines := n
	switch cmd.Amount {
	case AmountLittle:
		lines = max(1, n/2)
	case AmountLot:
		lines = n * 3
	}
	if terminal {
		pages := 1
		if cmd.Amount == AmountLot {
			pages = 3
		}
		switch cmd.Dir {
		case ScrollDown, ScrollPageDown:
			return Sequence{{Combo: "Shift+PageDown", Count: pages}}, ""
		case ScrollUp, ScrollPageUp:
			return Sequence{{Combo: "Shift+PageUp", Count: pages}}, ""
		case ScrollTop:
			return Sequence{{Combo: "Shift+Home", Count: 1}}, ""
		case ScrollBottom:
			return Sequence{{Combo: "Shift+End", Count: 1}}, ""
		}
		return nil, "I won't tab around in a terminal; it would complete a command."
	}
	switch cmd.Dir {
	case ScrollDown:
		return Sequence{{Combo: "Down", Count: lines}}, ""
	case ScrollUp:
		return Sequence{{Combo: "Up", Count: lines}}, ""
	case ScrollPageDown:
		return Sequence{{Combo: "PageDown", Count: 1}}, ""
	case ScrollPageUp:
		return Sequence{{Combo: "PageUp", Count: 1}}, ""
	case ScrollTop:
		return Sequence{{Combo: "Ctrl+Home", Count: 1}}, ""
	case ScrollBottom:
		return Sequence{{Combo: "Ctrl+End", Count: 1}}, ""
	case ScrollNextField:
		return Sequence{{Combo: "Tab", Count: 1}}, ""
	case ScrollPrevField:
		return Sequence{{Combo: "Shift+Tab", Count: 1}}, ""
	}
	return nil, "I don't know that way to scroll."
}

// Do runs one scroll command: the accessibility rung where the focused
// element supports it, otherwise keys.
func (e ScrollEnv) Do(ctx context.Context, cmd ScrollCommand) (ScrollReply, error) {
	terminal := e.terminal(ctx)
	if !terminal && (cmd.Dir == ScrollTop || cmd.Dir == ScrollBottom) && e.scrollText(ctx, cmd.Dir) {
		return ScrollReply{Rung: RungA11y}, nil
	}
	seq, why := ScrollSteps(cmd, terminal, e.Config)
	if why != "" {
		return ScrollReply{Say: why, Refused: true, Rung: RungNone}, nil
	}
	return e.send(ctx, seq)
}

// Step presses one tick of a "keep scrolling" run, by keys.
func (e ScrollEnv) Step(ctx context.Context, cmd ScrollCommand) (ScrollReply, error) {
	cmd.Amount = AmountLittle
	seq, why := ScrollSteps(cmd, e.terminal(ctx), e.Config)
	if why != "" {
		return ScrollReply{Say: why, Refused: true, Rung: RungNone}, nil
	}
	return e.send(ctx, seq)
}

func (e ScrollEnv) send(ctx context.Context, seq Sequence) (ScrollReply, error) {
	if combo, denied := e.Deny.FirstDenied(seq); denied {
		return ScrollReply{Say: "I never press " + SpokenCombo(combo) + " by voice.", Refused: true, Rung: RungNone}, nil
	}
	if e.Keys == nil {
		return ScrollReply{Say: "This desktop can't press keys for me yet.", Refused: true, Rung: RungNone}, nil
	}
	if err := Send(ctx, e.Keys, seq); err != nil {
		if errors.Is(err, context.Canceled) {
			return ScrollReply{}, err
		}
		return ScrollReply{}, fmt.Errorf("scroll: %w", err)
	}
	return ScrollReply{Rung: RungKeys}, nil
}

// scrollText scrolls the start or the end of the focused text element into
// view, without moving the caret. It reports whether it did; any refusal,
// from a missing capability to a sensitive element, falls through to keys.
func (e ScrollEnv) scrollText(ctx context.Context, dir ScrollDir) bool {
	if e.A11y == nil {
		return false
	}
	el, err := e.A11y.Focused(ctx)
	if err != nil || !el.Caps.Has(platform.CapText) || e.forbidden(el) {
		return false
	}
	at := 0
	if dir == ScrollBottom {
		n, err := e.A11y.TextLen(ctx, el.Ref)
		if err != nil {
			return false
		}
		at = n
	}
	return e.A11y.ScrollTextIntoView(ctx, el.Ref, platform.TextRange{Start: at, End: at}) == nil
}

func (e ScrollEnv) forbidden(el platform.Element) bool {
	role := string(el.Role)
	switch {
	case el.Sensitive || el.Role == platform.RolePassword || el.Role == platform.RoleTerminal:
		return true
	case e.Guard != nil && (e.Guard.SensitiveElement(el.App, role, el.Name) || e.Guard.SensitiveWindow(el.App, el.Window)):
		return true
	case e.IsTerminal != nil && e.IsTerminal(el.App, role):
		return true
	}
	return false
}
