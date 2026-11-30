package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Editing without the accessibility layer (ADR-0046 section 7, ADR-0069): when
// the text engine cannot see the focused field, the same commands go to
// handsfree.Fallback, which edits what Footman itself typed, drives the app's
// own Find and Replace, or borrows the clipboard in apps the owner allowed.
// This file plugs it into the pipeline and feeds it the typed record.

// doEdit runs a text command through the engine, then through the fallbacks
// when the engine says it cannot see any text.
func (p *Pipeline) doEdit(ctx context.Context, cmd handsfree.Command) (handsfree.EditReply, error) {
	if cmd.Op == handsfree.OpPutBack && p.fb.CanPutBack(p.now(), p.recordTTL()) {
		return p.viaFallback(ctx, cmd)
	}
	rep, err := p.edit.Do(ctx, p.editEnv(), cmd)
	if err != nil || !rep.NoText {
		return rep, err
	}
	return p.viaFallback(ctx, cmd)
}

func (p *Pipeline) viaFallback(ctx context.Context, cmd handsfree.Command) (handsfree.EditReply, error) {
	fr, err := p.fb.Do(ctx, p.fallbackEnv(), cmd)
	if err != nil {
		return handsfree.EditReply{}, err
	}
	if fr.Rung != handsfree.FallbackNone {
		p.edit.Reset() // an open candidate list or last edit of the engine is stale now
	}
	return fr.EditReply, nil
}

func (p *Pipeline) recordTTL() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg.HandsFree.Fallback.RecordTTL
}

// seamFallback is the fallback for the dictation.TextEditor seam: when the
// engine could not edit because it cannot see text (err wraps ErrUnsupported),
// try the fallbacks. It still returns an error wrapping ErrUnsupported when
// they cannot either, so dictation goes on with key navigation (ADR-0045).
func (p *Pipeline) seamFallback(ctx context.Context, err error, cmd handsfree.Command) error {
	if err == nil || !errors.Is(err, platform.ErrUnsupported) {
		return err
	}
	fr, ferr := p.fb.Do(ctx, p.fallbackEnv(), cmd)
	switch {
	case ferr != nil:
		return ferr
	case fr.Refused:
		return fmt.Errorf("handsfree: editing text: %s: %w", fr.Say, platform.ErrUnsupported)
	}
	return nil
}

// fallbackEnv is what the fallbacks need for one command.
func (p *Pipeline) fallbackEnv() handsfree.FallbackEnv {
	p.mu.Lock()
	hc := p.cfg.HandsFree
	p.mu.Unlock()
	env := handsfree.FallbackEnv{
		Input:      p.d.Platform.Input(),
		Clipboard:  p.d.Platform.Clipboard(),
		Windows:    p.d.Platform.Windows(),
		Config:     hc.Fallback,
		Edit:       hc.Edit,
		Guard:      hc.Guard,
		IsTerminal: hc.IsTerminal,
		Deny:       p.denyList(),
		Now:        p.cfg.Now,
		Format: func(text string) string {
			return p.formatter.Format(text, dictation.FormatState{}).Text
		},
		Insert:  p.typeInto,
		Confirm: p.confirmEdit,
	}
	if a, ok := p.d.Platform.(platform.Accessibility); ok {
		env.A11y = a
	}
	return env
}

// typedWindow names the focused window for the typed record: its ID, else its
// app, else "" when the desktop cannot say.
func (p *Pipeline) typedWindow(ctx context.Context) string {
	win := p.d.Platform.Windows()
	if win == nil {
		return ""
	}
	w, err := win.Active(ctx)
	switch {
	case err != nil:
		return ""
	case w.ID != "":
		return w.ID
	}
	return w.App
}

// noteTyped adds what dictation just typed to the record of the fallbacks. A
// terminal's text is never recorded.
func (p *Pipeline) noteTyped(ctx context.Context, text string, terminal bool) {
	if terminal {
		p.fb.Invalidate()
		return
	}
	p.fb.Note(text, p.typedWindow(ctx), p.now())
}

// EditFallbackRule matches the few edit phrases that work on what Footman
// itself typed without seeing any text, while there is a record of it: "delete
// that" and "put it back". It comes after EditLooseRule, which takes them when
// a text field is in view, and it is the only reason a loose phrase is taken
// elsewhere, so "find a good pizza place" still reaches the AI.
func EditFallbackRule() FastRule {
	return FastRule{Name: "text_edit", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.fb.HasRecord(p.now(), p.recordTTL()) },
		Match: func(text string) (FastAction, bool) {
			cmd, ok := handsfree.ParseEdit(text)
			if !ok || cmd.Strict() {
				return nil, false
			}
			switch {
			case cmd.Op == handsfree.OpPutBack:
			case cmd.Op == handsfree.OpDelete && cmd.Target.Kind == handsfree.TargetSelection:
			default:
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.runEdit(ctx, cmd) }, true
		}}
}
