package handsfree

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// ----- rung 2: app recipes -----

// viaRecipe runs the app's own Find or Replace by keys (recipes/recipes.json).
// It cannot see whether the phrase matched, and says so.
func (f *Fallback) viaRecipe(ctx context.Context, env FallbackEnv, fi focus, cmd Command) (FallbackReply, bool, error) {
	app, ok := env.recipes().For(fi.app)
	if !ok {
		return FallbackReply{}, false, nil
	}
	var steps []RecipeStep
	var done string
	switch {
	case cmd.Op == OpReplace && cmd.All:
		steps, done = app.ReplaceAll, "I used %s's replace all, but I can't see the result."
	case cmd.Op == OpReplace:
		steps, done = app.Replace, "I used %s's replace, but I can't see whether it matched."
	case cmd.Op == OpFind || cmd.Op == OpSelect:
		steps, done = app.Find, "I used %s's find, but I can't see whether it matched."
	}
	if len(steps) == 0 {
		return FallbackReply{}, false, nil
	}
	k := env.keys()
	if k == nil {
		return refuseSay("This desktop can't press keys for me yet."), true, nil
	}
	find, repl := cmd.Target.Phrase, env.formatted(cmd.Text)
	pressed := false
	for _, st := range steps {
		var err error
		if st.Key != "" {
			seq, perr := Parse(st.Key)
			if perr != nil {
				err = perr
			} else if combo, denied := env.Deny.FirstDenied(seq); denied {
				err = fmt.Errorf("handsfree: recipe chord %s is on the deny list", combo)
			} else {
				err = k.Key(ctx, seq.Combos()[0])
			}
		} else {
			err = env.insert(ctx, st.expand(find, repl))
		}
		if err != nil {
			if pressed {
				// Close whatever dialog is open, even when stopped.
				cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				_ = k.Key(cctx, "Escape")
				cancel()
			}
			f.Invalidate()
			return FallbackReply{}, true, err
		}
		pressed = true
	}
	f.Invalidate() // the caret and the selection moved
	name := app.Name
	if name == "" {
		name = app.ID
	}
	return FallbackReply{EditReply: EditReply{Say: fmt.Sprintf(done, name)}, Rung: FallbackRecipe}, true, nil
}

// ----- rung 3: the clipboard round trip -----

// clipboardAllowed says whether the owner allowed the round trip for app.
func (e FallbackEnv) clipboardAllowed(app string) bool {
	if app == "" {
		return false
	}
	rec, hasRec := e.recipes().For(app)
	for _, a := range e.Config.ClipboardApps {
		a = strings.TrimSpace(a)
		switch {
		case a == "":
		case strings.EqualFold(a, "plain-text"):
			if hasRec && rec.PlainText {
				return true
			}
		default:
			if appMatches(app, a) {
				return true
			}
		}
	}
	return false
}

const (
	copyPolls = 20
	copyEvery = 50 * time.Millisecond
	// pasteSettle is how long the app gets to read the clipboard after a
	// paste before it is put back.
	pasteSettle = 150 * time.Millisecond
)

// viaClipboard selects all, copies, edits the text in memory and pastes it
// back, in an app the owner allowed. The clipboard is saved first and restored
// on every path, including an error and the break-glass stop. why is a hint for
// the spoken refusal when the rung was not used.
func (f *Fallback) viaClipboard(ctx context.Context, env FallbackEnv, fi focus, cmd Command) (r FallbackReply, done bool, why string, err error) {
	if env.Clipboard == nil || env.keys() == nil {
		return FallbackReply{}, false, "", nil
	}
	if !env.clipboardAllowed(fi.app) {
		if rec, ok := env.recipes().For(fi.app); ok && rec.PlainText {
			name := rec.Name
			if name == "" {
				name = rec.ID
			}
			return FallbackReply{}, false, fmt.Sprintf("I can't see the text in %s. I can use the clipboard there if you add it to the clipboard apps setting.", name), nil
		}
		return FallbackReply{}, false, "", nil
	}
	k := env.keys()
	cb := env.Clipboard

	saver, hasSaver := cb.(platform.ClipboardSaver)
	var saved platform.ClipboardState
	if hasSaver {
		saved, err = saver.Save(ctx)
	} else {
		var t string
		if t, err = cb.ReadText(ctx); err == nil {
			saved = platform.ClipboardState{Empty: t == "", MIME: "text/plain;charset=utf-8", Data: []byte(t)}
		}
	}
	if err != nil {
		return refuseSay("I couldn't save your clipboard, so I left everything alone."), true, "", nil
	}
	restore := func() {
		// A fresh context: the stop that cancelled ctx must not leave the
		// clipboard overwritten.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var rerr error
		if hasSaver {
			rerr = saver.Restore(rctx, saved)
		} else {
			rerr = cb.WriteText(rctx, string(saved.Data))
		}
		if rerr != nil && err == nil && !r.Refused {
			r = refuseSay("I changed the text, but I couldn't put your clipboard back.")
			r.Rung = FallbackClipboard
		}
	}
	selected := false
	collapse := func() {
		if selected {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = k.Key(cctx, "Right") // Select all must not outlive us: typing would replace everything
			cancel()
		}
	}
	defer func() {
		collapse()
		restore()
		if err != nil || r.Refused {
			f.Invalidate()
		}
	}()

	sentinel := fmt.Sprintf("footman-copy-%d", env.now().UnixNano())
	if err = cb.WriteText(ctx, sentinel); err != nil {
		return FallbackReply{}, true, "", err
	}
	if err = k.Key(ctx, "Ctrl+A"); err != nil {
		return FallbackReply{}, true, "", err
	}
	selected = true
	if err = k.Key(ctx, "Ctrl+C"); err != nil {
		return FallbackReply{}, true, "", err
	}
	var text string
	for range copyPolls {
		if err = env.wait(ctx, copyEvery); err != nil {
			return FallbackReply{}, true, "", err
		}
		if text, err = cb.ReadText(ctx); err != nil {
			return FallbackReply{}, true, "", err
		}
		if text != sentinel {
			break
		}
	}
	if text == sentinel || text == "" {
		return refuseSay("That app didn't give me its text, so I left it alone."), true, "", nil
	}
	buf := textedit.FromString(text)
	if buf.Truncated {
		return refuseSay("That's too much text for me to edit all at once."), true, "", nil
	}
	newText, rep := f.clipboardEdit(ctx, env, fi, cmd, text, buf)
	if rep != nil {
		return *rep, true, "", nil
	}
	if err = env.Input.Paste(ctx, newText); err != nil {
		return FallbackReply{}, true, "", err
	}
	selected = false // the paste replaced the selection
	if err = env.wait(ctx, pasteSettle); err != nil {
		return FallbackReply{}, true, "", err
	}
	f.Invalidate() // the caret moved to the end
	return FallbackReply{EditReply: EditReply{
		Say: "Done through the clipboard. The cursor is at the end now, and your clipboard is back.",
	}, Rung: FallbackClipboard}, true, "", nil
}

// clipboardEdit applies cmd to the copied text in memory. It returns the new
// text, or a reply when it must not go on.
func (f *Fallback) clipboardEdit(ctx context.Context, env FallbackEnv, fi focus, cmd Command, text string, buf *textedit.Buffer) (string, *FallbackReply) {
	no := func(say string) (string, *FallbackReply) { r := refuseSay(say); return "", &r }
	res := textedit.Find(buf, cmd.Target.Phrase, textedit.Opts{MaxTier: textedit.TierSpeech})
	if len(res.Hits) == 0 {
		return no("I can't find " + cmd.Target.Phrase + ".")
	}
	hits := res.Hits
	if len(hits) > 1 && !cmd.All {
		return no(fmt.Sprintf("%s matches, and I can't see the cursor to pick one. Say replace all, or give me more words.", capital(count(len(hits)))))
	}
	var op textedit.Op
	switch cmd.Op {
	case OpReplace:
		op = textedit.OpReplace
	case OpDelete:
		op = textedit.OpDelete
	case OpInsertAfter:
		op = textedit.OpInsertAfter
	case OpInsertBefore:
		op = textedit.OpInsertBefore
	default:
		return no("I can't do that without seeing the text.")
	}
	repl := env.formatted(cmd.Text)
	limit := env.Edit.ReplaceAllConfirm
	if limit <= 0 {
		limit = DefaultReplaceAllConfirm
	}
	cur := text
	reason := ""
	// Last to first, so earlier offsets stay right.
	for i := len(hits) - 1; i >= 0; i-- {
		b := textedit.FromString(cur)
		plan, err := textedit.Plan(b, textedit.Intent{Op: op, Target: hits[i].Range, Text: repl}, textedit.PlanOpts{LargeEdit: env.Edit.LargeEdit})
		if err != nil {
			return no("I can't make that edit.")
		}
		if plan.Destructive && reason == "" {
			reason = plan.Reason
		}
		if cur, err = textedit.Apply(cur, plan); err != nil {
			return no("I can't make that edit.")
		}
	}
	if reason == "" && len(hits) > limit {
		reason = fmt.Sprintf("it changes %d places", len(hits))
	}
	if reason != "" {
		if r, stop := f.askFallback(ctx, env, fi, cmd, reason, repl); stop {
			return "", &r
		}
	}
	return cur, nil
}

// ----- rung 4: the PRIMARY selection -----

// viaPrimary replaces the highlighted text of "replace this with X": the
// selection is in the app, so typing replaces it; the PRIMARY selection is
// read only to know that something is highlighted, and what it holds is never
// spoken or kept.
func (f *Fallback) viaPrimary(ctx context.Context, env FallbackEnv, fi focus, cmd Command) (FallbackReply, bool, error) {
	ps, ok := env.Clipboard.(platform.PrimarySelection)
	if !ok || cmd.Text == "" {
		return FallbackReply{}, false, nil
	}
	sel, err := ps.ReadPrimary(ctx)
	if err != nil || strings.TrimSpace(sel) == "" {
		return FallbackReply{}, false, nil
	}
	if err := env.insert(ctx, env.formatted(cmd.Text)); err != nil {
		return FallbackReply{}, true, err
	}
	f.Invalidate()
	return FallbackReply{EditReply: EditReply{Say: "Typed over the selection."}, Rung: FallbackPrimary}, true, nil
}

// ----- rung 5: key navigation only -----

// viaKeys moves or selects by keys, which needs no text: the start or end of
// the document or line, a whole line, everything. "Go to the end and write X"
// moves, then types.
func (f *Fallback) viaKeys(ctx context.Context, env FallbackEnv, fi focus, cmd Command) (FallbackReply, bool, error) {
	var combos []string
	say := "Moved, by keys."
	tgt := cmd.Target
	line := tgt.Kind == TargetUnit && tgt.Unit == textedit.Line && tgt.Which == WhichThis
	switch {
	case cmd.Op == OpGoto && tgt.Kind == TargetAll && cmd.AtStart:
		combos = []string{"Ctrl+Home"}
	case cmd.Op == OpGoto && tgt.Kind == TargetAll:
		combos = []string{"Ctrl+End"}
	case cmd.Op == OpGoto && line && cmd.Text == "" && cmd.AtStart:
		combos = []string{"Home"}
	case cmd.Op == OpGoto && line && cmd.Text == "":
		combos = []string{"End"}
	case cmd.Op == OpSelect && tgt.Kind == TargetAll:
		combos, say = []string{"Ctrl+A"}, "Selected, by keys."
	case cmd.Op == OpSelect && line:
		combos, say = []string{"Home", "Shift+End"}, "Selected, by keys."
	default:
		return FallbackReply{}, false, nil
	}
	k := env.keys()
	if k == nil {
		return refuseSay("This desktop can't press keys for me yet."), true, nil
	}
	for _, c := range combos {
		if err := k.Key(ctx, c); err != nil {
			f.Invalidate()
			return FallbackReply{}, true, err
		}
	}
	f.Invalidate() // the caret moved
	if cmd.Op == OpGoto && cmd.Text != "" {
		if err := env.insert(ctx, env.formatted(cmd.Text)); err != nil {
			return FallbackReply{}, true, err
		}
		say = "Written at the end, by keys."
	}
	return FallbackReply{EditReply: EditReply{Say: say}, Rung: FallbackKeys}, true, nil
}
