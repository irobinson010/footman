package handsfree

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// The text-edit engine (ADR-0046 section 3, ADR-0060): turns a Command into
// reads, selections and edits through platform.Accessibility, with the
// candidate flow ("two matches; the nearest is selected") and the safety
// rules of section 9. It knows nothing about the pipeline: everything it
// needs from the host comes in through Env.

// EditMode is how an edit reaches the app (config handsfree.edit_mode).
type EditMode string

// Edit modes.
const (
	// ModeSelectThenType selects with Text, then types the replacement the
	// way dictation does, so the app's own undo works (the default).
	ModeSelectThenType EditMode = "select-then-type"
	// ModeDirect edits through EditableText.
	ModeDirect EditMode = "direct"
)

// Defaults of the handsfree.* keys.
const (
	DefaultLargeEdit         = textedit.DefaultLargeEdit
	DefaultReplaceAllConfirm = 5
	// DefaultPendingTTL is how long a candidate list or question stays open.
	DefaultPendingTTL = 30 * time.Second
)

// EditConfig holds the handsfree.* settings of text editing.
type EditConfig struct {
	// LargeEdit is the removed-character count above which an edit asks
	// first (handsfree.large_edit_chars); 0 means DefaultLargeEdit.
	LargeEdit int
	// ReplaceAllConfirm is the match count above which "replace all" asks
	// (handsfree.replace_all_confirm); 0 means DefaultReplaceAllConfirm.
	ReplaceAllConfirm int
	// Mode is handsfree.edit_mode; empty means ModeSelectThenType.
	Mode EditMode
	// TTL is how long a candidate list stays open; 0 means DefaultPendingTTL.
	TTL time.Duration
}

// Guard decides what is sensitive. *permissions.Guard implements it.
type Guard interface {
	SensitiveElement(app, role, name string) bool
	SensitiveWindow(app, title string) bool
}

// Confirmation describes a destructive edit the host must ask about.
type Confirmation struct {
	Op     string // replace, delete, insert
	App    string
	Window string
	Target string // what is touched, in words
	Text   string // the text that would go in
	Reason string // why it asks ("it removes 340 characters")
}

// Env is what the engine needs from its host. Core builds one per command, so
// settings changes apply at once.
type Env struct {
	A11y   platform.Accessibility
	Input  platform.Input
	Config EditConfig
	// Guard is required in practice; nil still honors the platform's own
	// Sensitive flag and the password role.
	Guard Guard
	// IsTerminal says whether an app or role is a terminal; nil uses the
	// terminal role and Input's own report.
	IsTerminal func(app, role string) bool
	// Format runs replacement text through the dictation formatter
	// (ADR-0032); nil leaves it as spoken.
	Format func(text string) string
	// Insert types or pastes text at the caret as dictation does; nil types.
	Insert func(ctx context.Context, text string) error
	// Confirm asks about a Destructive edit and reports the answer. nil
	// refuses every destructive edit.
	Confirm func(ctx context.Context, c Confirmation) (bool, error)
	// Now stamps the open list; nil is time.Now.
	Now func() time.Time
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// EditReply is what to say, and what the result means.
type EditReply struct {
	// Say is the short spoken line.
	Say string
	// Refused says nothing was done on purpose (a password field, a
	// terminal, nothing found).
	Refused bool
	// NoText says the focused thing has no accessible text for us (no
	// field, a terminal, a canvas), so the caller can fall back to key
	// navigation (ADR-0045).
	NoText bool
	// Asks says Say ends with a question that the owner answers with a
	// ParseReply word.
	Asks bool
	// Safe, when set, is Say with the screen text taken out: what the AI
	// tools return, since the AI sees screen text only with the screen
	// context item (ADR-0046 section 9.3).
	Safe string
	// Matches is the number of matches found, 0 for commands without any.
	Matches int
}

type pendKind int

const (
	pendBrowse  pendKind = iota + 1 // a list the owner steps through
	pendConfirm                     // a mutating command waiting for yes
	pendAll                         // a "replace all" waiting for yes
)

// pending is the open candidate list or question. It is the follow-up
// context of #120.
type pending struct {
	kind   pendKind
	cmd    Command
	ref    platform.ElementRef
	cands  *textedit.Candidates
	hits   []textedit.Hit // for pendAll
	text   string         // the element text when the list was made
	exp    time.Time
	fuzzy  bool
	spoken string
}

type lastEdit struct {
	ref           platform.ElementRef
	start         int
	before, after string
}

// Engine runs text-edit commands. One lives for the life of the pipeline; its
// only state is the open candidate list and the last edit.
type Engine struct {
	doMu sync.Mutex // serializes Do

	mu   sync.Mutex // guards the fields below
	pend *pending
	last *lastEdit
}

// NewEngine returns an engine with nothing open.
func NewEngine() *Engine { return &Engine{} }

// FollowContext is an open follow-up context (ADR-0046 section 5, #120): a
// small vocabulary that may be spoken without the wake word until it expires.
type FollowContext interface {
	// Name is "candidates" or "confirm", for the tray and tests.
	Name() string
	// Accepts reports whether text is in the vocabulary.
	Accepts(text string) bool
	// Expires is when the context closes by itself.
	Expires() time.Time
}

type editContext struct {
	name string
	exp  time.Time
}

func (c editContext) Name() string       { return c.name }
func (c editContext) Expires() time.Time { return c.exp }
func (c editContext) Accepts(text string) bool {
	_, ok := ParseReply(text)
	return ok
}

// Context returns the open follow-up context, or nil when there is none or it
// has expired. #120's follow-up window asks this after each command.
func (e *Engine) Context() FollowContext { return e.ContextAt(time.Now()) }

// ContextAt is Context at a given time, for tests and clocks that are not
// wall time.
func (e *Engine) ContextAt(now time.Time) FollowContext {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pend == nil || now.After(e.pend.exp) {
		return nil
	}
	name := "candidates"
	if e.pend.kind != pendBrowse {
		name = "confirm"
	}
	return editContext{name: name, exp: e.pend.exp}
}

// Reset closes the open list and forgets the last edit: the break-glass stop,
// a focus change.
func (e *Engine) Reset() {
	e.mu.Lock()
	e.pend, e.last = nil, nil
	e.mu.Unlock()
}

func (e *Engine) setPending(p *pending) {
	e.mu.Lock()
	e.pend = p
	e.mu.Unlock()
}

func (e *Engine) takePending(now time.Time) *pending {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pend
	if p != nil && now.After(p.exp) {
		e.pend = nil
		return nil
	}
	return p
}

// field is the focused text element and what was read from it.
type field struct {
	el     platform.Element
	text   string
	buf    *textedit.Buffer
	caret  int
	sel    platform.TextRange
	hasSel bool
}

// anchor is the offset "this sentence" and "nearest" count from: the start of
// the selection when there is one, else the caret.
func (f *field) anchor() int {
	if f.hasSel {
		return f.sel.Start
	}
	return f.caret
}

func refuse(say string) EditReply { return EditReply{Say: say, Refused: true} }

// a11yFailure turns a platform error into a refusal where it is one.
func a11yFailure(err error) (EditReply, error) {
	switch {
	case errors.Is(err, platform.ErrSensitive):
		return refuse("That's a sensitive field, so I leave it alone."), nil
	case errors.Is(err, platform.ErrUnsupported):
		return refuse("I can't do that in this app."), nil
	case errors.Is(err, platform.ErrNotFound):
		return refuse("That field is gone."), nil
	case errors.Is(err, platform.ErrRange):
		return refuse("The text changed. Say it again."), nil
	}
	return EditReply{}, err
}

// read finds the focused field and reads it, applying the safety rules of
// ADR-0046 section 9 first: nothing of a password field, a sensitive app or a
// terminal is read.
func (e *Engine) read(ctx context.Context, env Env, needEdit bool) (*field, *EditReply, error) {
	if env.A11y == nil {
		r := refuse("I can't see the text on this desktop yet.")
		r.NoText = true
		return nil, &r, nil
	}
	el, err := env.A11y.Focused(ctx)
	if err != nil {
		if errors.Is(err, platform.ErrNotFound) {
			r := refuse("I can't see any text here.")
			r.NoText = true
			return nil, &r, nil
		}
		r, err := a11yFailure(err)
		return nil, &r, err
	}
	if r := e.guard(ctx, env, el); r != nil {
		return nil, r, nil
	}
	if !el.Caps.Has(platform.CapText) {
		r := refuse("I can't see text in this field.")
		r.NoText = true
		return nil, &r, nil
	}
	if needEdit && (!el.States.Has(platform.StateEditable) || el.States.Has(platform.StateReadOnly)) {
		r := refuse("That text is read-only.")
		return nil, &r, nil
	}
	n, err := env.A11y.TextLen(ctx, el.Ref)
	if err != nil {
		r, err := a11yFailure(err)
		return nil, &r, err
	}
	n = min(n, textedit.DefaultMaxRunes)
	text, err := env.A11y.ReadText(ctx, el.Ref, platform.TextRange{Start: 0, End: n})
	if err != nil {
		r, err := a11yFailure(err)
		return nil, &r, err
	}
	f := &field{el: el, text: text, buf: textedit.FromString(text)}
	if f.caret, err = env.A11y.Caret(ctx, el.Ref); err != nil {
		r, err := a11yFailure(err)
		return nil, &r, err
	}
	f.caret = min(max(f.caret, 0), f.buf.Len())
	if s, ok, err := env.A11y.Selection(ctx, el.Ref); err == nil && ok && f.buf.Valid(s) {
		f.sel, f.hasSel = s, true
	}
	return f, nil, nil
}

// guard applies the sensitive-field, denied-app and terminal rules.
func (e *Engine) guard(ctx context.Context, env Env, el platform.Element) *EditReply {
	role := string(el.Role)
	switch {
	case el.Sensitive || el.Role == platform.RolePassword:
		r := refuse("That's a password field, so I leave it alone.")
		return &r
	case env.Guard != nil && (env.Guard.SensitiveElement(el.App, role, el.Name) || env.Guard.SensitiveWindow(el.App, el.Window)):
		r := refuse("I don't read or edit that app.")
		return &r
	}
	term := el.Role == platform.RoleTerminal
	if env.IsTerminal != nil && env.IsTerminal(el.App, role) {
		term = true
	}
	if ed, ok := env.Input.(platform.InputEditing); ok && ed.FocusedTerminal(ctx) {
		term = true
	}
	if term {
		r := refuse("I never read or edit terminal text, but I can move around by keys.")
		r.NoText = true
		return &r
	}
	return nil
}
