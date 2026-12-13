package handsfree

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// Do runs one command. A refusal (nothing found, a password field, a
// terminal) is an EditReply with Refused set and a nil error; the error is
// for failures of the desktop itself.
func (e *Engine) Do(ctx context.Context, env Env, cmd Command) (EditReply, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	switch cmd.Op {
	case OpUndo:
		e.setPending(nil)
		return e.undo(ctx, env)
	case OpPutBack:
		e.setPending(nil)
		return e.putBack(ctx, env)
	}
	f, r, err := e.read(ctx, env, cmd.Mutating())
	if r != nil {
		return *r, err
	}
	e.setPending(nil) // any new command closes an open list
	if cmd.Mutating() && cmd.Target.Kind == TargetAll && f.buf.Truncated {
		return refuse("That's too much text for me to edit all at once."), nil
	}
	switch cmd.Target.Kind {
	case TargetPhrase:
		return e.phrase(ctx, env, f, cmd, cmd.Target.Phrase)
	case TargetRange:
		return e.rangeSelect(ctx, env, f, cmd)
	}
	rng, rep := e.simpleTarget(f, cmd.Target)
	if rep != nil {
		return *rep, nil
	}
	switch cmd.Op {
	case OpFind, OpSelect:
		if err := env.A11y.SetSelection(ctx, f.el.Ref, rng); err != nil {
			return a11yFailure(err)
		}
		_ = env.A11y.ScrollTextIntoView(ctx, f.el.Ref, rng)
		return EditReply{Say: "Selected."}, nil
	case OpGoto:
		if cmd.Text == "" {
			at := rng.End
			if cmd.AtStart {
				at = rng.Start
			}
			if err := env.A11y.SetCaret(ctx, f.el.Ref, at); err != nil {
				return a11yFailure(err)
			}
			_ = env.A11y.ScrollTextIntoView(ctx, f.el.Ref, platform.TextRange{Start: at, End: at})
			return EditReply{Say: "Moved."}, nil
		}
		op := textedit.OpInsertAfter
		if cmd.AtStart {
			op = textedit.OpInsertBefore
		}
		return e.mutate(ctx, env, f, cmd, op, rng, cmd.Text, "Written.")
	case OpDelete:
		return e.mutate(ctx, env, f, cmd, textedit.OpDelete, rng, "", "Deleted.")
	case OpReplace:
		return e.mutate(ctx, env, f, cmd, textedit.OpReplace, rng, cmd.Text, "Replaced.")
	case OpInsertAfter:
		return e.mutate(ctx, env, f, cmd, textedit.OpInsertAfter, rng, cmd.Text, "Inserted.")
	case OpInsertBefore:
		return e.mutate(ctx, env, f, cmd, textedit.OpInsertBefore, rng, cmd.Text, "Inserted.")
	}
	return refuse("I don't know how to do that."), nil
}

// simpleTarget resolves a target that is not a phrase: the selection, a unit
// or everything.
func (e *Engine) simpleTarget(f *field, t Target) (platform.TextRange, *EditReply) {
	switch t.Kind {
	case TargetAll:
		if f.buf.Len() == 0 {
			r := refuse("There's no text here.")
			return platform.TextRange{}, &r
		}
		return platform.TextRange{Start: 0, End: f.buf.Len()}, nil
	case TargetSelection:
		if !f.hasSel {
			r := refuse("Nothing is selected.")
			return platform.TextRange{}, &r
		}
		return f.sel, nil
	case TargetUnit:
		if r, ok := unitRange(f, t); ok {
			return r, nil
		}
		rep := refuse("I can't find that.")
		return platform.TextRange{}, &rep
	}
	r := refuse("I don't know what you mean.")
	return platform.TextRange{}, &r
}

func unitList(b *textedit.Buffer, u textedit.Unit) []platform.TextRange {
	switch u {
	case textedit.Sentence:
		return b.Sentences()
	case textedit.Paragraph:
		return b.Paragraphs()
	case textedit.Line:
		return b.Lines()
	case textedit.Word:
		return b.Words()
	}
	return nil
}

// unitRange resolves "this sentence", "the last paragraph", "the second
// line", "the next word".
func unitRange(f *field, t Target) (platform.TextRange, bool) {
	list := unitList(f.buf, t.Unit)
	if len(list) == 0 {
		return platform.TextRange{}, false
	}
	// cur is the index of the unit holding the anchor.
	a := f.anchor()
	cur := sort.Search(len(list), func(i int) bool { return list[i].Start > a }) - 1
	cur = max(cur, 0)
	i := cur
	switch t.Which {
	case WhichLast:
		i = len(list) - 1
	case WhichFirst:
		i = 0
	case WhichNth:
		i = t.N - 1
	case WhichNext:
		i = cur + 1
	case WhichPrevious:
		i = cur - 1
	}
	if i < 0 || i >= len(list) {
		return platform.TextRange{}, false
	}
	// A blank unit (an empty line) is not a target for editing.
	return list[i], true
}

// rangeSelect is "select from A to B", and replacing or deleting such a
// range, which only the AI's text_replace asks for (ParseTarget).
func (e *Engine) rangeSelect(ctx context.Context, env Env, f *field, cmd Command) (EditReply, error) {
	switch cmd.Op {
	case OpSelect, OpFind, OpReplace, OpDelete:
	default:
		return refuse("I can only select, replace or delete a range."), nil
	}
	a := textedit.Find(f.buf, cmd.Target.Phrase, textedit.Opts{})
	if len(a.Hits) == 0 {
		return refuse("I can't find " + cmd.Target.Phrase + "."), nil
	}
	if cmd.Op == OpReplace || cmd.Op == OpDelete {
		// Changing a range is done in one go, with no candidate list to
		// step through, so its start must be one exact place: a guess at
		// the nearest of several, or a close spelling, would change a
		// passage nobody named.
		if a.Tier != textedit.TierExact {
			return refuse("I can't find " + cmd.Target.Phrase + " exactly. Give the first words as they are written."), nil
		}
		if len(a.Hits) > 1 {
			return refuse(fmt.Sprintf("%s is in %d places. Give more of the first words.", cmd.Target.Phrase, len(a.Hits))), nil
		}
	}
	ha, _ := textedit.NewCandidates(a.Hits, f.anchor()).Current()
	b := textedit.Find(f.buf, cmd.Target.To, textedit.Opts{})
	if (cmd.Op == OpReplace || cmd.Op == OpDelete) && len(b.Hits) > 0 && b.Tier != textedit.TierExact {
		return refuse("I can't find " + cmd.Target.To + " exactly. Give the last words as they are written."), nil
	}
	var hb *textedit.Hit
	for i := range b.Hits {
		if b.Hits[i].Range.Start >= ha.Range.End {
			hb = &b.Hits[i]
			break
		}
	}
	if hb == nil {
		return refuse("I can't find " + cmd.Target.To + " after that."), nil
	}
	rng := platform.TextRange{Start: ha.Range.Start, End: hb.Range.End}
	switch cmd.Op {
	case OpReplace:
		return e.mutate(ctx, env, f, cmd, textedit.OpReplace, rng, cmd.Text, "Replaced.")
	case OpDelete:
		return e.mutate(ctx, env, f, cmd, textedit.OpDelete, rng, "", "Deleted.")
	}
	if err := env.A11y.SetSelection(ctx, f.el.Ref, rng); err != nil {
		return a11yFailure(err)
	}
	_ = env.A11y.ScrollTextIntoView(ctx, f.el.Ref, rng)
	return EditReply{Say: "Selected."}, nil
}

var spokenCounts = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}

func count(n int) string {
	if n >= 0 && n < len(spokenCounts) {
		return spokenCounts[n]
	}
	return fmt.Sprint(n)
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// verbOf is the question word of a mutating command.
func verbOf(c Command) string {
	switch c.Op {
	case OpReplace:
		return "Replace"
	case OpDelete:
		return "Delete"
	case OpInsertAfter:
		return "Insert after"
	case OpInsertBefore:
		return "Insert before"
	}
	return "Go"
}

// showHit selects the hit (or moves the caret to it, for "move after X") so
// the owner sees it.
func (e *Engine) showHit(ctx context.Context, env Env, f *field, cmd Command, h textedit.Hit) error {
	if cmd.Op == OpGoto {
		at := h.Range.End
		if cmd.AtStart {
			at = h.Range.Start
		}
		if err := env.A11y.SetCaret(ctx, f.el.Ref, at); err != nil {
			return err
		}
		return env.A11y.ScrollTextIntoView(ctx, f.el.Ref, platform.TextRange{Start: at, End: at})
	}
	if err := env.A11y.SetSelection(ctx, f.el.Ref, h.Range); err != nil {
		return err
	}
	return env.A11y.ScrollTextIntoView(ctx, f.el.Ref, h.Range)
}

// phrase handles every command whose target is text to find.
func (e *Engine) phrase(ctx context.Context, env Env, f *field, cmd Command, phrase string) (EditReply, error) {
	res := textedit.Find(f.buf, phrase, textedit.Opts{})
	if len(res.Hits) == 0 {
		return refuse("I can't find " + phrase + "."), nil
	}
	fuzzy := res.Tier == textedit.TierFuzzy
	if cmd.All {
		return e.replaceAll(ctx, env, f, cmd, res)
	}
	cands := textedit.NewCandidates(res.Hits, f.anchor())
	hit, _ := cands.Current()
	n := cands.Len()
	mk := func(kind pendKind) *pending {
		return &pending{kind: kind, cmd: cmd, ref: f.el.Ref, cands: cands, text: f.text,
			exp: env.now().Add(ttl(env)), fuzzy: fuzzy, spoken: phrase}
	}
	if !cmd.Mutating() {
		if err := e.showHit(ctx, env, f, cmd, hit); err != nil {
			return a11yFailure(err)
		}
		switch {
		case fuzzy:
			e.setPending(mk(pendBrowse))
			return EditReply{Say: fmt.Sprintf("The closest match, %s, is selected.", hit.Text), Safe: "The closest match is selected.", Matches: n, Asks: false}, nil
		case n == 1:
			if cmd.Op == OpGoto {
				return EditReply{Say: "Moved.", Matches: 1}, nil
			}
			return EditReply{Say: "Found it.", Matches: 1}, nil
		}
		e.setPending(mk(pendBrowse))
		return EditReply{Say: fmt.Sprintf("%s matches; the nearest is selected. Say 'next' or 'the second one'.", capital(count(n))), Matches: n}, nil
	}
	if !fuzzy && (n == 1 || cmd.NoAsk) {
		return e.applyHit(ctx, env, f, cmd, hit)
	}
	if fuzzy && cmd.NoAsk {
		return refuse("I only found a close match, not the exact words."), nil
	}
	if err := e.showHit(ctx, env, f, cmd, hit); err != nil {
		return a11yFailure(err)
	}
	e.setPending(mk(pendConfirm))
	if fuzzy {
		return EditReply{Say: fmt.Sprintf("I found '%s'. %s it?", hit.Text, verbOf(cmd)), Safe: "I found a close match. " + verbOf(cmd) + " it?", Asks: true, Matches: n}, nil
	}
	return EditReply{Say: fmt.Sprintf("%s matches; the nearest is selected. Say yes, next, or the second one. %s this one?", capital(count(n)), verbOf(cmd)), Asks: true, Matches: n}, nil
}

func ttl(env Env) time.Duration {
	if env.Config.TTL > 0 {
		return env.Config.TTL
	}
	return DefaultPendingTTL
}

// applyHit does a mutating command on one hit.
func (e *Engine) applyHit(ctx context.Context, env Env, f *field, cmd Command, h textedit.Hit) (EditReply, error) {
	switch cmd.Op {
	case OpReplace:
		return e.mutate(ctx, env, f, cmd, textedit.OpReplace, h.Range, cmd.Text, "Replaced.")
	case OpDelete:
		return e.mutate(ctx, env, f, cmd, textedit.OpDelete, h.Range, "", "Deleted.")
	case OpInsertAfter:
		return e.mutate(ctx, env, f, cmd, textedit.OpInsertAfter, h.Range, cmd.Text, "Inserted.")
	case OpInsertBefore:
		return e.mutate(ctx, env, f, cmd, textedit.OpInsertBefore, h.Range, cmd.Text, "Inserted.")
	}
	return refuse("I don't know how to do that."), nil
}

// formatted runs replacement text through the dictation formatter.
func (e Env) formatted(text string) string {
	if e.Format == nil || text == "" {
		return text
	}
	if t := e.Format(text); t != "" {
		return t
	}
	return text
}

// mutate plans and applies one edit, asking first when the plan is
// destructive.
func (e *Engine) mutate(ctx context.Context, env Env, f *field, cmd Command, op textedit.Op, rng platform.TextRange, text, done string) (EditReply, error) {
	text = env.formatted(text)
	plan, err := textedit.Plan(f.buf, textedit.Intent{Op: op, Target: rng, Text: text}, textedit.PlanOpts{LargeEdit: env.Config.LargeEdit})
	if err != nil {
		if errors.Is(err, textedit.ErrEmptyTarget) {
			return refuse("There's nothing there to change."), nil
		}
		return refuse("The text changed. Say it again."), nil
	}
	if cmd.Op == OpDelete && cmd.Target.Kind == TargetAll {
		plan.Destructive, plan.Reason = true, "it removes everything"
	}
	if plan.Destructive {
		if rep, stop := e.ask(ctx, env, f, cmd, plan.Reason, text); stop {
			return rep, nil
		}
	}
	if err := e.exec(ctx, env, f, plan); err != nil {
		return a11yFailure(err)
	}
	e.record(f, plan)
	return EditReply{Say: done}, nil
}

// ask asks the host about a destructive edit; stop is true when the edit must
// not go on.
func (e *Engine) ask(ctx context.Context, env Env, f *field, cmd Command, reason, text string) (EditReply, bool) {
	if env.Confirm == nil {
		return refuse("That would " + strings.TrimPrefix(reason, "it ") + ", so I need you to confirm it, and I can't ask right now."), true
	}
	target := cmd.Target.Phrase
	switch cmd.Target.Kind {
	case TargetAll:
		target = "everything"
	case TargetUnit:
		target = "the " + unitName(cmd.Target.Unit)
	case TargetSelection:
		target = "the selection"
	case TargetRange:
		target = "from " + cmd.Target.Phrase + " to " + cmd.Target.To
	}
	ok, err := env.Confirm(ctx, Confirmation{Op: cmd.Op.String(), App: f.el.App, Window: f.el.Window, Target: target, Text: text, Reason: reason})
	if err != nil || !ok {
		return EditReply{Say: "OK, nothing changed.", Refused: true}, true
	}
	return EditReply{}, false
}

func unitName(u textedit.Unit) string {
	switch u {
	case textedit.Word:
		return "word"
	case textedit.Line:
		return "line"
	case textedit.Sentence:
		return "sentence"
	case textedit.Paragraph:
		return "paragraph"
	}
	return "text"
}

// record remembers what the edit changed, for "put it back".
func (e *Engine) record(f *field, p textedit.EditPlan) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(p.Edits) != 1 {
		e.last = nil
		return
	}
	ed := p.Edits[0]
	before, _ := f.buf.Slice(ed.Range)
	e.last = &lastEdit{ref: f.el.Ref, start: ed.Range.Start, before: before, after: ed.Text}
}

// exec makes the edits of a plan through the accessibility layer: select
// then type by default, so the app's undo works, or directly through
// EditableText.
func (e *Engine) exec(ctx context.Context, env Env, f *field, p textedit.EditPlan) error {
	for i := len(p.Edits) - 1; i >= 0; i-- {
		if err := e.execOne(ctx, env, f.el.Ref, p.Edits[i]); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) execOne(ctx context.Context, env Env, ref platform.ElementRef, ed textedit.Edit) error {
	if env.Config.Mode != ModeDirect {
		err := e.selectThenType(ctx, env, ref, ed)
		if !errors.Is(err, platform.ErrUnsupported) {
			return err
		}
	}
	// Direct EditableText edit.
	if !ed.Range.Empty() {
		if err := env.A11y.DeleteText(ctx, ref, ed.Range); err != nil {
			return err
		}
	}
	if ed.Text != "" {
		return env.A11y.InsertText(ctx, ref, ed.Range.Start, ed.Text)
	}
	return nil
}

func (e *Engine) selectThenType(ctx context.Context, env Env, ref platform.ElementRef, ed textedit.Edit) error {
	var err error
	if ed.Range.Empty() {
		err = env.A11y.SetCaret(ctx, ref, ed.Range.Start)
	} else {
		err = env.A11y.SetSelection(ctx, ref, ed.Range)
	}
	if err != nil {
		return err
	}
	if ed.Text != "" {
		if env.Insert != nil {
			return env.Insert(ctx, ed.Text)
		}
		if env.Input == nil {
			return platform.ErrUnsupported
		}
		return env.Input.Type(ctx, ed.Text)
	}
	k, ok := env.Input.(platform.InputKeys)
	if !ok {
		return platform.ErrUnsupported
	}
	return k.Key(ctx, "Delete")
}

// replaceAll is "replace all A with B".
func (e *Engine) replaceAll(ctx context.Context, env Env, f *field, cmd Command, res textedit.Result) (EditReply, error) {
	hits := res.Hits
	limit := env.Config.ReplaceAllConfirm
	if limit <= 0 {
		limit = DefaultReplaceAllConfirm
	}
	fuzzy := res.Tier == textedit.TierFuzzy
	if (fuzzy || len(hits) > limit) && !cmd.NoAsk {
		p := &pending{kind: pendAll, cmd: cmd, ref: f.el.Ref, hits: hits, text: f.text, exp: env.now().Add(ttl(env)), fuzzy: fuzzy}
		e.setPending(p)
		if fuzzy {
			return EditReply{Say: fmt.Sprintf("I found %s close matches, such as '%s'. Replace all of them?", count(len(hits)), hits[0].Text),
				Safe: fmt.Sprintf("I found %s close matches. Replace all of them?", count(len(hits))), Asks: true, Matches: len(hits)}, nil
		}
		return EditReply{Say: fmt.Sprintf("%s matches. Replace all of them?", capital(count(len(hits)))), Asks: true, Matches: len(hits)}, nil
	}
	if fuzzy {
		return refuse("I only found close matches, not the exact words."), nil
	}
	return e.applyAll(ctx, env, f, cmd, hits)
}

func (e *Engine) applyAll(ctx context.Context, env Env, f *field, cmd Command, hits []textedit.Hit) (EditReply, error) {
	text := env.formatted(cmd.Text)
	var plans []textedit.EditPlan
	removed, destructive := 0, false
	reason := ""
	for _, h := range hits {
		p, err := textedit.Plan(f.buf, textedit.Intent{Op: textedit.OpReplace, Target: h.Range, Text: text}, textedit.PlanOpts{LargeEdit: env.Config.LargeEdit})
		if err != nil {
			return refuse("The text changed. Say it again."), nil
		}
		plans = append(plans, p)
		removed += p.Removed
		if p.Destructive {
			destructive, reason = true, p.Reason
		}
	}
	large := env.Config.LargeEdit
	if large <= 0 {
		large = textedit.DefaultLargeEdit
	}
	if removed > large && !destructive {
		destructive, reason = true, fmt.Sprintf("it removes %d characters", removed)
	}
	if destructive {
		if rep, stop := e.ask(ctx, env, f, cmd, reason, text); stop {
			return rep, nil
		}
	}
	// Last to first, so the offsets of the earlier hits stay valid.
	for i := len(plans) - 1; i >= 0; i-- {
		if err := e.exec(ctx, env, f, plans[i]); err != nil {
			return a11yFailure(err)
		}
	}
	e.mu.Lock()
	e.last = nil
	e.mu.Unlock()
	return EditReply{Say: "Replaced " + count(len(hits)) + ".", Matches: len(hits)}, nil
}

// Answer handles a word said into the open list or question: next, "the
// second one", yes, no, cancel. It returns false when nothing is open (the
// caller then treats the words as an ordinary command).
func (e *Engine) Answer(ctx context.Context, env Env, r Reply) (EditReply, bool, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	p := e.takePending(env.now())
	if p == nil {
		return EditReply{}, false, nil
	}
	switch r.Kind {
	case ReplyNo, ReplyCancel:
		e.setPending(nil)
		if p.kind == pendBrowse {
			return EditReply{Say: "OK."}, true, nil
		}
		return EditReply{Say: "OK, nothing changed."}, true, nil
	}
	f, rep, err := e.read(ctx, env, p.cmd.Mutating())
	if rep != nil {
		e.setPending(nil)
		return *rep, true, err
	}
	if f.el.Ref != p.ref || f.text != p.text {
		e.setPending(nil)
		return refuse("The text changed. Say it again."), true, nil
	}
	switch r.Kind {
	case ReplyYes:
		e.setPending(nil)
		switch p.kind {
		case pendBrowse:
			return EditReply{Say: "OK."}, true, nil
		case pendAll:
			rep, err := e.applyAll(ctx, env, f, p.cmd, p.hits)
			return rep, true, err
		}
		h, _ := p.cands.Current()
		rep, err := e.applyHit(ctx, env, f, p.cmd, h)
		return rep, true, err
	}
	if p.kind == pendAll {
		return EditReply{Say: "Say yes to replace them all, or no.", Asks: true}, true, nil
	}
	var (
		h  textedit.Hit
		ok bool
	)
	switch r.Kind {
	case ReplyNext:
		h, ok = p.cands.Next()
	case ReplyPrevious:
		h, ok = p.cands.Prev()
	case ReplyNth:
		h, ok = p.cands.Nth(r.N)
	case ReplyLast:
		h, ok = p.cands.Last()
	case ReplyFirstInDoc:
		h, ok = p.cands.FirstInDocument()
	case ReplyLastInDoc:
		h, ok = p.cands.LastInDocument()
	}
	p.exp = env.now().Add(ttl(env))
	e.setPending(p)
	if !ok {
		say := "There's no such match."
		switch r.Kind {
		case ReplyNext:
			say = "That was the last one."
		case ReplyPrevious:
			say = "That was the first one."
		}
		if p.kind == pendConfirm {
			say += " " + verbOf(p.cmd) + " this one?"
		}
		return EditReply{Say: say, Asks: p.kind == pendConfirm}, true, nil
	}
	if err := e.showHit(ctx, env, f, p.cmd, h); err != nil {
		rep, err := a11yFailure(err)
		return rep, true, err
	}
	pos := fmt.Sprintf("Match %d of %d.", p.cands.Position(), p.cands.Len())
	if p.kind == pendConfirm {
		return EditReply{Say: verbOf(p.cmd) + " this one?", Asks: true}, true, nil
	}
	return EditReply{Say: pos}, true, nil
}

// undo presses the app's own undo.
func (e *Engine) undo(ctx context.Context, env Env) (EditReply, error) {
	if env.A11y != nil {
		if el, err := env.A11y.Focused(ctx); err == nil {
			if rep := e.guard(ctx, env, el); rep != nil {
				return *rep, nil
			}
		}
	}
	k, ok := env.Input.(platform.InputKeys)
	if !ok {
		return e.putBack(ctx, env)
	}
	if err := k.Key(ctx, "Ctrl+Z"); err != nil {
		return EditReply{}, err
	}
	e.mu.Lock()
	e.last = nil
	e.mu.Unlock()
	return EditReply{Say: "Undone."}, nil
}

// putBack restores what the last edit replaced, where the app's undo does not
// cover it.
func (e *Engine) putBack(ctx context.Context, env Env) (EditReply, error) {
	e.mu.Lock()
	last := e.last
	e.mu.Unlock()
	if last == nil {
		return refuse("There's nothing to put back."), nil
	}
	f, rep, err := e.read(ctx, env, true)
	if rep != nil {
		return *rep, err
	}
	end := last.start + len([]rune(last.after))
	cur, ok := f.buf.Slice(platform.TextRange{Start: last.start, End: end})
	if f.el.Ref != last.ref || !ok || cur != last.after {
		return refuse("I can't put that back; the text has changed since."), nil
	}
	op := textedit.OpReplace
	if last.before == "" {
		op = textedit.OpDelete
	}
	plan, err := textedit.Plan(f.buf, textedit.Intent{Op: op, Target: platform.TextRange{Start: last.start, End: end}, Text: last.before}, textedit.PlanOpts{NoTidy: true, LargeEdit: 1 << 30})
	if err != nil {
		if last.after == "" { // the edit was a plain deletion: insert again
			plan, err = textedit.Plan(f.buf, textedit.Intent{Op: textedit.OpInsertAfter, Target: platform.TextRange{Start: last.start, End: last.start}, Text: last.before}, textedit.PlanOpts{NoTidy: true})
		}
		if err != nil {
			return refuse("I can't put that back."), nil
		}
	}
	if err := e.exec(ctx, env, f, plan); err != nil {
		return a11yFailure(err)
	}
	e.mu.Lock()
	e.last = nil
	e.mu.Unlock()
	return EditReply{Say: "Put it back."}, nil
}

// ErrRefused wraps the spoken reason when a seam call (Replace, InsertAfter)
// was refused on purpose.
var ErrRefused = errors.New("handsfree: refused")

// Replace replaces old with new in the focused field without asking
// anything: the nearest exact match goes. It is the dictation.TextEditor
// seam (ADR-0045); it returns an error wrapping platform.ErrUnsupported when
// there is no accessibility.
func (e *Engine) Replace(ctx context.Context, env Env, old, repl string) error {
	return e.seam(ctx, env, Command{Op: OpReplace, Target: Target{Kind: TargetPhrase, Phrase: old}, Text: repl, NoAsk: true})
}

// InsertAfter inserts text after anchor in the focused field; see Replace.
func (e *Engine) InsertAfter(ctx context.Context, env Env, anchor, text string) error {
	return e.seam(ctx, env, Command{Op: OpInsertAfter, Target: Target{Kind: TargetPhrase, Phrase: anchor}, Text: text, NoAsk: true})
}

func (e *Engine) seam(ctx context.Context, env Env, cmd Command) error {
	if env.A11y == nil {
		return fmt.Errorf("handsfree: editing text: %w", platform.ErrUnsupported)
	}
	rep, err := e.Do(ctx, env, cmd)
	if err != nil {
		return err
	}
	if rep.NoText {
		return fmt.Errorf("handsfree: editing text: %w (%s)", platform.ErrUnsupported, rep.Say)
	}
	if rep.Refused {
		return fmt.Errorf("%w: %s", ErrRefused, rep.Say)
	}
	return nil
}
