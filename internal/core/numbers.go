package core

import (
	"context"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// The numbered overlay on the pipeline (ADR-0046 section 4, ADR-0068, #119):
// the fast-path rules for "show numbers", "hide numbers" and, while numbers
// show, "click 7", "seven" and "cancel", and the follow-up context that lets
// those be said without the wake word (ADR-0065). The grammar, the layout
// and the engine live in internal/handsfree; the drawing is a
// platform.Overlay.

// SetNumbers changes the numbered overlay settings while running.
func (p *Pipeline) SetNumbers(c handsfree.NumbersConfig) {
	p.mu.Lock()
	p.cfg.HandsFree.Numbers = c
	p.mu.Unlock()
}

// NumbersContext is the open follow-up context of the numbered overlay (it is
// open while numbers show), or nil.
func (p *Pipeline) NumbersContext() handsfree.FollowContext { return p.num.ContextAt(p.winNow()) }

// numbersEnv is what the engine needs for one command.
func (p *Pipeline) numbersEnv() handsfree.NumbersEnv {
	p.mu.Lock()
	hc := p.cfg.HandsFree
	p.mu.Unlock()
	env := handsfree.NumbersEnv{
		Config:     hc.Numbers,
		Risky:      hc.Click.Risky,
		Guard:      hc.Guard,
		IsTerminal: hc.IsTerminal,
		Confirm:    p.confirmClick,
		Now:        p.winNow,
	}
	if a, ok := p.d.Platform.(platform.Accessibility); ok {
		env.A11y = a
	}
	if o, ok := p.d.Platform.(platform.Overlay); ok {
		env.Overlay = o
	}
	if pc, ok := p.d.Platform.(platform.PointerClick); ok {
		env.Pointer = pc
	}
	return env
}

func (p *Pipeline) runNumbers(ctx context.Context, cmd handsfree.NumbersCommand) (string, error) {
	p.edit.Reset()
	p.click.Reset()
	p.win.Reset()
	p.files.Reset()
	rep, err := p.num.Do(ctx, p.numbersEnv(), cmd)
	if err != nil {
		return "", err
	}
	return p.editSay(ctx, rep), nil
}

// hideNumbersFor takes the numbers off the screen when the command is
// anything but a numbers command: "any other command" hides them (#119).
func (p *Pipeline) hideNumbersFor(text string) {
	if p.num.ContextAt(p.winNow()) == nil {
		return
	}
	if _, ok := handsfree.ParseNumbers(text, true); ok {
		return
	}
	p.num.Reset()
}

// NumbersRule matches "show numbers" and "hide numbers". It applies where
// the platform can read the screen at all; without a layer to draw on the
// reply says so.
func NumbersRule() FastRule {
	return FastRule{Name: "numbers", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.hasAccessibility() },
		Match: func(text string) (FastAction, bool) {
			cmd, ok := handsfree.ParseNumbers(text, false)
			if !ok || cmd.Kind == handsfree.NumbersClick {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.runNumbers(ctx, cmd) }, true
		}}
}

// NumbersOpenRule matches what is said while numbers show: "click 7", "7",
// "number seven", "show numbers" again, "hide numbers", "cancel". It sits
// ahead of the key and click rules, so "press 7" is a badge and not a key
// while the badges are up.
func NumbersOpenRule() FastRule {
	return FastRule{Name: "numbers_open", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.NumbersContext() != nil },
		Match: func(text string) (FastAction, bool) {
			cmd, ok := handsfree.ParseNumbers(text, true)
			if !ok {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.runNumbers(ctx, cmd) }, true
		}}
}
