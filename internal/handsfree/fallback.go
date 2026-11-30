package handsfree

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// Fallbacks for editing text without the accessibility layer (ADR-0046
// section 7, ADR-0069). When the engine cannot read the focused field (no
// AT-SPI, screen control off, an app that exposes nothing), Fallback.Do
// tries, in order and for the commands each can do:
//
//  1. the typed record: what Footman itself typed in this window, edited with
//     arrow keys, Backspace and typing, never reading the screen;
//  2. an app recipe: the app's own Find and Replace by keys;
//  3. the clipboard round trip: select all, copy, edit in memory, paste back,
//     only in apps the owner allowed, with the clipboard saved and restored;
//  4. the PRIMARY selection, to replace what is highlighted;
//  5. key navigation: go to the start or end, select a line or everything.
//
// Every rung refuses in a terminal and in a sensitive field or app, and the
// reply says in one short line which rung did the work or why none could.

// Rung names which fallback did the work.
type FallbackRung string

// The rungs.
const (
	FallbackNone      FallbackRung = ""
	FallbackRecord    FallbackRung = "record"
	FallbackRecipe    FallbackRung = "recipe"
	FallbackClipboard FallbackRung = "clipboard"
	FallbackPrimary   FallbackRung = "primary"
	FallbackKeys      FallbackRung = "keys"
)

// DefaultRecordTTL is how long the typed record is trusted after the last
// thing Footman typed: after that the owner may have clicked or typed
// anywhere.
const DefaultRecordTTL = 2 * time.Minute

// recordMax is how many characters of typed text the record keeps (the tail).
const recordMax = 2000

// FallbackConfig holds the settings of the fallbacks.
type FallbackConfig struct {
	// Recipes is the app recipe set; nil means DefaultRecipes().
	Recipes *Recipes
	// ClipboardApps lists the apps where the clipboard round trip may be
	// used (handsfree.clipboard_apps): application identifiers, or
	// "plain-text" for every app a recipe marks plain text. Empty means
	// never.
	ClipboardApps []string
	// RecordTTL is how long the typed record is trusted; 0 means
	// DefaultRecordTTL.
	RecordTTL time.Duration
}

// FallbackEnv is what the fallbacks need from the host, built per command.
type FallbackEnv struct {
	// A11y may be nil, or may not see the focused field; it is used to
	// recognize a sensitive field.
	A11y platform.Accessibility
	// Windows says which app has focus; nil means unknown.
	Windows platform.Windows
	Input   platform.Input
	// Clipboard is the clipboard; optional extensions are found by type
	// assertion (platform.ClipboardSaver, platform.PrimarySelection).
	Clipboard platform.Clipboard
	Config    FallbackConfig
	// Edit holds the large-edit and replace-all limits.
	Edit       EditConfig
	Guard      Guard
	IsTerminal func(app, role string) bool
	// Deny is the chords never pressed by voice.
	Deny DenyList
	// Format, Insert and Confirm are as in Env.
	Format  func(text string) string
	Insert  func(ctx context.Context, text string) error
	Confirm func(ctx context.Context, c Confirmation) (bool, error)
	Now     func() time.Time
	// Sleep waits for d or ctx; nil really waits.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (e FallbackEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e FallbackEnv) wait(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (e FallbackEnv) formatted(text string) string {
	return Env{Format: e.Format}.formatted(text)
}

func (e FallbackEnv) insert(ctx context.Context, text string) error {
	if e.Insert != nil {
		return e.Insert(ctx, text)
	}
	if e.Input == nil {
		return fmt.Errorf("handsfree: typing: %w", platform.ErrUnsupported)
	}
	return e.Input.Type(ctx, text)
}

func (e FallbackEnv) keys() platform.InputKeys {
	k, _ := e.Input.(platform.InputKeys)
	return k
}

// FallbackReply is what a fallback did: the spoken line and which rung did it.
type FallbackReply struct {
	EditReply
	Rung FallbackRung
}

// recordEdit remembers the last edit made through the typed record, for "put
// it back".
type recordEdit struct {
	at       int    // offset of the inserted text in the record
	inserted string // what is there now
	removed  string // what it replaced
}

// Fallback holds the typed record and runs the fallbacks. One lives for the
// life of the pipeline.
type Fallback struct {
	doMu sync.Mutex // serializes Do

	mu      sync.Mutex // guards the record
	text    []rune     // the tail of what Footman typed, in order
	lastLen int        // runes of the last thing typed, 0 when unknown
	win     string     // window the text was typed in
	at      time.Time  // when something was last typed or edited
	last    *recordEdit
}

// NewFallback returns a Fallback with an empty record.
func NewFallback() *Fallback { return &Fallback{} }

// Note records text Footman typed in the window win (any stable name for the
// focused window; "" when unknown). Typing in another window starts the
// record afresh.
func (f *Fallback) Note(text, win string, now time.Time) {
	if text == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.win != win {
		f.text = nil
	}
	f.win, f.at, f.last = win, now, nil
	rs := []rune(text)
	f.text = append(f.text, rs...)
	if n := len(f.text); n > recordMax {
		f.text = append([]rune(nil), f.text[n-recordMax:]...)
	}
	f.lastLen = min(len(rs), len(f.text))
}

// Scratch takes the last thing typed out of the record: "scratch that" took it
// from the screen.
func (f *Fallback) Scratch() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.text = f.text[:len(f.text)-min(f.lastLen, len(f.text))]
	f.lastLen, f.last = 0, nil
}

// Invalidate forgets the record: the caret or the text may have moved by
// something Footman did not type (a key command, a click, a different edit).
func (f *Fallback) Invalidate() {
	f.mu.Lock()
	f.text, f.lastLen, f.last, f.win = nil, 0, nil, ""
	f.mu.Unlock()
}

// Reset is Invalidate, for the break-glass stop.
func (f *Fallback) Reset() { f.Invalidate() }

// HasRecord reports whether something typed lately is on record, so "delete
// that" and "put it back" are worth trying. It does not check the window; Do
// does.
func (f *Fallback) HasRecord(now time.Time, ttl time.Duration) bool {
	if ttl <= 0 {
		ttl = DefaultRecordTTL
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.text) > 0 && now.Sub(f.at) <= ttl
}

// CanPutBack reports whether the last edit made through the record can still
// be taken back, so "put it back" goes there rather than to the text engine.
func (f *Fallback) CanPutBack(now time.Time, ttl time.Duration) bool {
	if ttl <= 0 {
		ttl = DefaultRecordTTL
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last != nil && len(f.text) > 0 && now.Sub(f.at) <= ttl
}

// Typed returns the record, if it is still trusted in window win. It is for
// tests and diagnostics; the text is what Footman itself typed, never screen
// content.
func (f *Fallback) Typed(win string, now time.Time, ttl time.Duration) (string, bool) {
	text, _, ok := f.snapshot(win, now, ttl)
	return string(text), ok
}

func (f *Fallback) snapshot(win string, now time.Time, ttl time.Duration) (text []rune, lastLen int, ok bool) {
	if ttl <= 0 {
		ttl = DefaultRecordTTL
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.text) == 0 || f.win != win || now.Sub(f.at) > ttl {
		return nil, 0, false
	}
	return append([]rune(nil), f.text...), f.lastLen, true
}

// focus is the focused app as far as the fallbacks can tell.
type focus struct {
	app, title, key string
}

func refuseSay(say string) FallbackReply {
	return FallbackReply{EditReply: refuse(say)}
}

// focus finds the focused window and applies the section 9 rules before any
// rung does anything: a sensitive field or app, and a terminal, are refused.
func (f *Fallback) focus(ctx context.Context, env FallbackEnv) (focus, *FallbackReply) {
	var fi focus
	if env.Windows != nil {
		if w, err := env.Windows.Active(ctx); err == nil {
			fi.app, fi.title, fi.key = w.App, w.Title, w.ID
			if fi.key == "" {
				fi.key = w.App
			}
		}
	}
	term := false
	if env.A11y != nil {
		if el, err := env.A11y.Focused(ctx); err == nil {
			role := string(el.Role)
			if fi.app == "" {
				fi.app = el.App
			}
			if el.Sensitive || el.Role == platform.RolePassword ||
				(env.Guard != nil && env.Guard.SensitiveElement(el.App, role, el.Name)) {
				r := refuseSay("That's a password field, so I leave it alone.")
				return fi, &r
			}
			if el.Caps.Has(platform.CapAction) && !el.Caps.Has(platform.CapText) {
				// A button, a link, a menu item: keys and typing here
				// would press things, not edit text.
				r := refuseSay("I can't see text in this field, and it isn't one I can type into.")
				return fi, &r
			}
			term = el.Role == platform.RoleTerminal || (env.IsTerminal != nil && env.IsTerminal(el.App, role))
		}
	}
	if env.Guard != nil && (fi.app != "" || fi.title != "") && env.Guard.SensitiveWindow(fi.app, fi.title) {
		r := refuseSay("I don't read or edit that app.")
		return fi, &r
	}
	if env.IsTerminal != nil && env.IsTerminal(fi.app, "") {
		term = true
	}
	if ed, ok := env.Input.(platform.InputEditing); ok && ed.FocusedTerminal(ctx) {
		term = true
	}
	if term {
		r := refuseSay("I never read or edit terminal text, so I leave it alone.")
		return fi, &r
	}
	return fi, nil
}

func (e FallbackEnv) recipes() *Recipes {
	if e.Config.Recipes != nil {
		return e.Config.Recipes
	}
	return DefaultRecipes()
}

// Do runs cmd through the rungs. It never touches a sensitive field or a
// terminal. A reply with Refused set means nothing was changed (or, for the
// clipboard rung after a failure, that everything was put back).
func (f *Fallback) Do(ctx context.Context, env FallbackEnv, cmd Command) (FallbackReply, error) {
	f.doMu.Lock()
	defer f.doMu.Unlock()
	fi, rep := f.focus(ctx, env)
	if rep != nil {
		return *rep, nil
	}
	if cmd.Op == OpPutBack {
		return f.putBack(ctx, env, fi)
	}
	tgt := cmd.Target
	phrase := tgt.Kind == TargetPhrase
	var hint string // why a rung that could have worked did not

	switch cmd.Op {
	case OpReplace, OpDelete, OpInsertAfter, OpInsertBefore:
		if phrase || tgt.Kind == TargetSelection {
			if !cmd.All {
				if r, done, err := f.viaRecord(ctx, env, fi, cmd); done {
					return r, err
				}
			}
		}
		if phrase && cmd.Op == OpReplace {
			if r, done, err := f.viaRecipe(ctx, env, fi, cmd); done {
				return r, err
			}
		}
		if phrase {
			r, done, why, err := f.viaClipboard(ctx, env, fi, cmd)
			if done {
				return r, err
			}
			hint = why
		}
		if tgt.Kind == TargetSelection && cmd.Op == OpReplace {
			if r, done, err := f.viaPrimary(ctx, env, fi, cmd); done {
				return r, err
			}
		}
	case OpFind, OpSelect:
		if phrase {
			if r, done, err := f.viaRecipe(ctx, env, fi, cmd); done {
				return r, err
			}
		} else if r, done, err := f.viaKeys(ctx, env, fi, cmd); done {
			return r, err
		}
	case OpGoto:
		if !phrase {
			if r, done, err := f.viaKeys(ctx, env, fi, cmd); done {
				return r, err
			}
		}
	}
	return refuseSay(cannotSay(cmd, hint)), nil
}

// cannotSay is the one short line when no rung could do cmd.
func cannotSay(cmd Command, hint string) string {
	switch {
	case hint != "":
		return hint
	case cmd.Target.Kind == TargetSelection || cmd.Target.Kind == TargetNone:
		return "I can't see the text in this app, and I don't have anything of mine to change."
	case cmd.Op == OpFind || cmd.Op == OpSelect || cmd.Op == OpGoto:
		return "I can't see the text in this app, but I can move around by keys."
	}
	return "I can't see the text in this app, and that isn't in what I just typed."
}

// simpleRunes reports whether every character of rs is one key press to move
// over: no combining marks, joiners or variation selectors, whose count in an
// editor differs from the count of runes.
func simpleRunes(rs []rune) bool {
	for _, r := range rs {
		if unicode.IsMark(r) || r == '‍' || r == '\r' || unicode.Is(unicode.Cs, r) {
			return false
		}
	}
	return true
}

// ----- rung 1: the typed record -----

// viaRecord edits what Footman typed, by keys. done is false when the record
// cannot answer (nothing typed, the window changed, the phrase is not in it),
// so the next rung is tried.
func (f *Fallback) viaRecord(ctx context.Context, env FallbackEnv, fi focus, cmd Command) (FallbackReply, bool, error) {
	text, lastLen, ok := f.snapshot(fi.key, env.now(), env.Config.RecordTTL)
	if !ok {
		return FallbackReply{}, false, nil
	}
	buf := textedit.FromString(string(text))
	var target platform.TextRange
	switch cmd.Target.Kind {
	case TargetPhrase:
		res := textedit.Find(buf, cmd.Target.Phrase, textedit.Opts{MaxTier: textedit.TierSpeech})
		if len(res.Hits) == 0 {
			return FallbackReply{}, false, nil
		}
		// The caret is at the end of what was typed, so the match
		// nearest the end is the one meant.
		target = res.Hits[len(res.Hits)-1].Range
	case TargetSelection:
		if lastLen == 0 {
			return FallbackReply{}, false, nil
		}
		target = platform.TextRange{Start: len(text) - lastLen, End: len(text)}
	default:
		return FallbackReply{}, false, nil
	}
	var op textedit.Op
	var done string
	switch cmd.Op {
	case OpReplace:
		op, done = textedit.OpReplace, "Changed it in what I just typed."
	case OpDelete:
		op, done = textedit.OpDelete, "Deleted it from what I just typed."
	case OpInsertAfter:
		op, done = textedit.OpInsertAfter, "Added it to what I just typed."
	case OpInsertBefore:
		op, done = textedit.OpInsertBefore, "Added it to what I just typed."
	default:
		return FallbackReply{}, false, nil
	}
	repl := env.formatted(cmd.Text)
	plan, err := textedit.Plan(buf, textedit.Intent{Op: op, Target: target, Text: repl}, textedit.PlanOpts{LargeEdit: env.Edit.LargeEdit})
	if err != nil || len(plan.Edits) != 1 {
		return FallbackReply{}, false, nil
	}
	if plan.Destructive {
		if r, stop := f.askFallback(ctx, env, fi, cmd, plan.Reason, repl); stop {
			return r, true, nil
		}
	}
	ed := plan.Edits[0]
	r, err := f.applyRecord(ctx, env, text, ed.Range, ed.Text)
	if err != nil || r.Refused {
		return r, true, err
	}
	r.Rung, r.Say = FallbackRecord, done
	return r, true, nil
}

// applyRecord edits the record text over rng with ins by keys, with the caret
// at the end of text: Left to the end of the range, Backspace the range, type
// ins, Right back to the end. It updates the record on success and drops it on
// any error, since the screen may be half edited.
func (f *Fallback) applyRecord(ctx context.Context, env FallbackEnv, text []rune, rng platform.TextRange, ins string) (FallbackReply, error) {
	suffix := len(text) - rng.End
	del := rng.End - rng.Start
	k := env.keys()
	switch {
	case k == nil:
		return refuseSay("This desktop can't press keys for me yet."), nil
	case 2*suffix+del > MaxPresses:
		return refuseSay("That is too far back in what I typed for me to reach by keys."), nil
	case !simpleRunes(text[rng.End:]) || !simpleRunes(text[rng.Start:rng.End]):
		return refuseSay("That has accents or symbols I can't count by keys, so I left it alone."), nil
	}
	press := func(combo string, n int) error {
		for range n {
			if err := k.Key(ctx, combo); err != nil {
				return err
			}
		}
		return nil
	}
	fail := func(err error) (FallbackReply, error) {
		f.Invalidate() // the screen may be half edited
		return FallbackReply{}, err
	}
	if err := press("Left", suffix); err != nil {
		return fail(err)
	}
	if err := press("Backspace", del); err != nil {
		return fail(err)
	}
	if ins != "" {
		if err := env.insert(ctx, ins); err != nil {
			return fail(err)
		}
	}
	if err := press("Right", suffix); err != nil {
		return fail(err)
	}
	removed := string(text[rng.Start:rng.End])
	next := append(append(append([]rune(nil), text[:rng.Start]...), []rune(ins)...), text[rng.End:]...)
	f.mu.Lock()
	f.text, f.at, f.lastLen = next, env.now(), 0
	if suffix == 0 {
		f.lastLen = len([]rune(ins))
	}
	f.last = &recordEdit{at: rng.Start, inserted: ins, removed: removed}
	f.mu.Unlock()
	return FallbackReply{}, nil
}

// putBack undoes the last edit made through the typed record, while the
// record still holds.
func (f *Fallback) putBack(ctx context.Context, env FallbackEnv, fi focus) (FallbackReply, error) {
	text, _, ok := f.snapshot(fi.key, env.now(), env.Config.RecordTTL)
	f.mu.Lock()
	last := f.last
	f.mu.Unlock()
	if !ok || last == nil {
		return refuseSay("I have nothing I typed to put back."), nil
	}
	end := last.at + len([]rune(last.inserted))
	if end > len(text) || string(text[last.at:end]) != last.inserted {
		return refuseSay("The text I typed has changed, so I can't put it back."), nil
	}
	r, err := f.applyRecord(ctx, env, text, platform.TextRange{Start: last.at, End: end}, last.removed)
	if err != nil || r.Refused {
		return r, err
	}
	f.mu.Lock()
	f.last = nil
	f.mu.Unlock()
	r.Rung, r.Say = FallbackRecord, "Put it back."
	return r, nil
}

// askFallback asks about a destructive edit; stop is true when it must not go
// on.
func (f *Fallback) askFallback(ctx context.Context, env FallbackEnv, fi focus, cmd Command, reason, text string) (FallbackReply, bool) {
	if env.Confirm == nil {
		return refuseSay("That is a big change, and I have no way to ask you here, so I left it alone."), true
	}
	ok, err := env.Confirm(ctx, Confirmation{Op: cmd.Op.String(), App: fi.app, Window: fi.title,
		Target: cmd.Target.Phrase, Text: text, Reason: reason})
	if err != nil || !ok {
		return refuseSay("Okay, I left it alone."), true
	}
	return FallbackReply{}, false
}
