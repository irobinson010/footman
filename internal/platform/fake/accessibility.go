package fake

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// Accessibility is an in-memory accessibility tree for tests of the hands-free
// tools and grammar (ADR-0046). A test builds elements with Add, drives what
// "the user" does with SetFocus, ActivateWindow, SetText and Undo, and reads
// back what Footman did from Calls and the *Of readers.
//
// It honors the rules a real backend must: an element's operations need its
// capabilities (else platform.ErrUnsupported), a removed element returns
// platform.ErrNotFound, offsets are runes and out-of-range ones return
// platform.ErrRange, and a Sensitive element (or a RolePassword one) refuses
// every operation with platform.ErrSensitive and reports an empty Name.
//
// The text segmentation behind TextAt is deliberately naive (sentences end at
// . ! or ? followed by space); the real rules live in internal/textedit.
//
// Platform exposes it through platform.Accessibility, reached from a test as
// p.(*fake.Platform).A11y.
type Accessibility struct {
	// Err, if set, is returned by every operation, as a backend whose
	// accessibility service is down would.
	Err error
	// NoUndo makes InsertText and DeleteText not enter the app's undo
	// stack, as in apps whose EditableText bypasses it (ADR-0046 section 3).
	NoUndo bool
	// NoPointer makes Platform.Click return ErrUnsupported, as a backend
	// without a pointer grant does.
	NoPointer bool
	// Cost is the simulated time Actionable spends per element it visits.
	// It is virtual: nothing sleeps. It lets a test hit the query's Timeout.
	Cost time.Duration
	// Now stamps events; the default is time.Now.
	Now func() time.Time

	mu      sync.Mutex
	seq     int
	elems   map[platform.ElementRef]*element
	order   []platform.ElementRef
	focused platform.ElementRef
	active  string
	dirty   *bool // SetUnsaved; nil is "cannot tell"
	calls   []string
	subs    []*a11ySub
}

type element struct {
	platform.Element
	text    []rune
	caret   int
	sel     *platform.TextRange
	actions []string
	undo    []snapshot
}

type snapshot struct {
	text  []rune
	caret int
	sel   *platform.TextRange
}

type a11ySub struct {
	ch     chan platform.AccessibilityEvent
	closed bool
}

// ElementSpec describes an element for Add.
type ElementSpec struct {
	App, Window  string
	Role         platform.Role
	Name         string
	States       platform.State // StateFocused is ignored: use SetFocus
	Caps         platform.Capability
	Bounds       platform.Rect
	WindowBounds platform.Rect
	// Sensitive marks the element sensitive. A RolePassword element always
	// is.
	Sensitive bool
	// Text is the initial text, for elements with platform.CapText.
	Text string
	// Actions are the action names, for elements with platform.CapAction.
	Actions []string
}

// NewAccessibility returns an empty tree.
func NewAccessibility() *Accessibility {
	return &Accessibility{elems: map[platform.ElementRef]*element{}}
}

// Add puts an element in the tree and returns its ref. Elements are visited
// in the order they were added ("reading order").
func (a *Accessibility) Add(s ElementSpec) platform.ElementRef {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	ref := platform.ElementRef(fmt.Sprintf("e%d", a.seq))
	e := &element{
		Element: platform.Element{
			Ref: ref, App: s.App, Window: s.Window, Role: s.Role, Name: s.Name,
			States: s.States &^ platform.StateFocused, Caps: s.Caps,
			Bounds: s.Bounds, WindowBounds: s.WindowBounds,
			Sensitive: s.Sensitive || s.Role == platform.RolePassword,
		},
		text:    []rune(s.Text),
		actions: slices.Clone(s.Actions),
	}
	a.elems[ref] = e
	a.order = append(a.order, ref)
	return ref
}

// Remove deletes an element, as when its window closes: later calls on its
// ref return ErrNotFound. Refs are never reused.
func (a *Accessibility) Remove(ref platform.ElementRef) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.elems, ref)
	a.order = slices.DeleteFunc(a.order, func(r platform.ElementRef) bool { return r == ref })
	if a.focused == ref {
		a.focused = ""
	}
}

// SetUnsaved sets whether the focused window has unsaved changes, for
// platform.UnsavedChanges. Until it is called the fake cannot tell.
func (a *Accessibility) SetUnsaved(v bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dirty = &v
}

func (a *Accessibility) unsaved() (unsaved, known bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dirty == nil {
		return false, false
	}
	return *a.dirty, true
}

// SetFocus moves focus to ref as the user would, and sends an EventFocus.
func (a *Accessibility) SetFocus(ref platform.ElementRef) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setFocusLocked(ref)
}

func (a *Accessibility) setFocusLocked(ref platform.ElementRef) {
	e := a.elems[ref]
	if e == nil {
		return
	}
	a.focused = ref
	a.emit(platform.AccessibilityEvent{Kind: platform.EventFocus, Element: a.view(e), App: e.App})
}

// ActivateWindow makes window the active one, as the user switching windows
// would, and sends an EventWindow. Actionable lists the active window's
// elements.
func (a *Accessibility) ActivateWindow(window, app string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.active = window
	a.emit(platform.AccessibilityEvent{Kind: platform.EventWindow, Window: window, App: app})
}

// SetText replaces an element's text as the user typing would: the caret goes
// to the end, the selection is cleared and the change enters the undo stack.
func (a *Accessibility) SetText(ref platform.ElementRef, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.elems[ref]; e != nil {
		e.push()
		e.text = []rune(text)
		e.caret, e.sel = len(e.text), nil
	}
}

// Undo is the app's own undo (what Ctrl+Z does): it restores the text, caret
// and selection from before the last change that entered the undo stack. It
// reports whether there was one.
func (a *Accessibility) Undo(ref platform.ElementRef) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.elems[ref]
	if e == nil || len(e.undo) == 0 {
		return false
	}
	s := e.undo[len(e.undo)-1]
	e.undo = e.undo[:len(e.undo)-1]
	e.text, e.caret, e.sel = s.text, s.caret, s.sel
	return true
}

// TextOf, CaretOf and SelectionOf read an element's state without going
// through the interface, so a test can check sensitive elements too.
func (a *Accessibility) TextOf(ref platform.ElementRef) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.elems[ref]; e != nil {
		return string(e.text)
	}
	return ""
}

// CaretOf returns the caret offset.
func (a *Accessibility) CaretOf(ref platform.ElementRef) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.elems[ref]; e != nil {
		return e.caret
	}
	return 0
}

// SelectionOf returns the selection and whether there is one.
func (a *Accessibility) SelectionOf(ref platform.ElementRef) (platform.TextRange, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.elems[ref]; e != nil && e.sel != nil {
		return *e.sel, true
	}
	return platform.TextRange{}, false
}

// Calls returns every operation the interface received, in order, such as
// "Do e3 click" or "SetSelection e1 [3,8)". Failed and refused calls are
// recorded too.
func (a *Accessibility) Calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (e *element) push() {
	e.undo = append(e.undo, snapshot{slices.Clone(e.text), e.caret, cloneRange(e.sel)})
}

func cloneRange(r *platform.TextRange) *platform.TextRange {
	if r == nil {
		return nil
	}
	c := *r
	return &c
}

// view is the Element a caller sees: focus state computed, name blanked when
// sensitive. The caller holds a.mu.
func (a *Accessibility) view(e *element) platform.Element {
	v := e.Element
	if a.focused == e.Ref {
		v.States |= platform.StateFocused
	}
	if v.Sensitive {
		v.Name = ""
	}
	return v
}

func (a *Accessibility) emit(ev platform.AccessibilityEvent) {
	if ev.At.IsZero() {
		if a.Now != nil {
			ev.At = a.Now()
		} else {
			ev.At = time.Now()
		}
	}
	for _, s := range a.subs {
		if s.closed {
			continue
		}
		select {
		case s.ch <- ev:
		default: // a full buffer drops the event, as a slow consumer would lose it
		}
	}
}

// begin records the call and checks ctx and Err. The caller holds a.mu.
func (a *Accessibility) begin(ctx context.Context, op string, ref platform.ElementRef, extra string) error {
	s := op
	if ref != "" {
		s += " " + string(ref)
	}
	if extra != "" {
		s += " " + extra
	}
	a.calls = append(a.calls, s)
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.Err
}

// get is begin plus the element checks: it exists, is not sensitive, and has
// the capabilities. The caller holds a.mu.
func (a *Accessibility) get(ctx context.Context, op string, ref platform.ElementRef, need platform.Capability, extra string) (*element, error) {
	if err := a.begin(ctx, op, ref, extra); err != nil {
		return nil, err
	}
	e := a.elems[ref]
	if e == nil {
		return nil, fmt.Errorf("%w: element %s", platform.ErrNotFound, ref)
	}
	if e.Sensitive {
		return nil, fmt.Errorf("%w: %s", platform.ErrSensitive, ref)
	}
	if !e.Caps.Has(need) {
		return nil, fmt.Errorf("%w: element %s lacks capability for %s", platform.ErrUnsupported, ref, op)
	}
	return e, nil
}

func checkRange(r platform.TextRange, n int) error {
	if r.Start < 0 || r.End < r.Start || r.End > n {
		return fmt.Errorf("%w: [%d,%d) in text of %d runes", platform.ErrRange, r.Start, r.End, n)
	}
	return nil
}

// Focused implements platform.Accessibility.
func (a *Accessibility) Focused(ctx context.Context) (platform.Element, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.begin(ctx, "Focused", "", ""); err != nil {
		return platform.Element{}, err
	}
	e := a.elems[a.focused]
	if e == nil {
		return platform.Element{}, fmt.Errorf("%w: nothing is focused", platform.ErrNotFound)
	}
	return a.view(e), nil
}

// Element implements platform.Accessibility.
func (a *Accessibility) Element(ctx context.Context, ref platform.ElementRef) (platform.Element, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.begin(ctx, "Element", ref, ""); err != nil {
		return platform.Element{}, err
	}
	e := a.elems[ref]
	if e == nil {
		return platform.Element{}, fmt.Errorf("%w: element %s", platform.ErrNotFound, ref)
	}
	return a.view(e), nil
}

// Actionable implements platform.Accessibility. It returns the elements of
// the active window whose role is actionable and that are showing, enabled
// and not sensitive.
func (a *Accessibility) Actionable(ctx context.Context, q platform.ActionableQuery) (platform.ActionableResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.begin(ctx, "Actionable", "", ""); err != nil {
		return platform.ActionableResult{}, err
	}
	if q.Max <= 0 {
		q.Max = platform.DefaultActionableMax
	}
	if q.Timeout <= 0 {
		q.Timeout = platform.DefaultActionableTimeout
	}
	var res platform.ActionableResult
	var spent time.Duration
	for _, ref := range a.order {
		e := a.elems[ref]
		if e.Window != a.active || e.Sensitive || !e.Role.IsActionable() ||
			!e.States.Has(platform.StateShowing|platform.StateEnabled) {
			continue
		}
		if len(res.Elements) >= q.Max || spent+a.Cost > q.Timeout {
			res.Truncated = true
			break
		}
		spent += a.Cost
		res.Elements = append(res.Elements, a.view(e))
	}
	return res, nil
}

// Subscribe implements platform.Accessibility.
func (a *Accessibility) Subscribe(ctx context.Context) (<-chan platform.AccessibilityEvent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.begin(ctx, "Subscribe", "", ""); err != nil {
		return nil, err
	}
	s := &a11ySub{ch: make(chan platform.AccessibilityEvent, 64)}
	a.subs = append(a.subs, s)
	go func() {
		<-ctx.Done()
		a.mu.Lock()
		defer a.mu.Unlock()
		s.closed = true
		close(s.ch)
		a.subs = slices.DeleteFunc(a.subs, func(x *a11ySub) bool { return x == s })
	}()
	return s.ch, nil
}

// TextLen implements platform.Accessibility.
func (a *Accessibility) TextLen(ctx context.Context, ref platform.ElementRef) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "TextLen", ref, platform.CapText, "")
	if err != nil {
		return 0, err
	}
	return len(e.text), nil
}

// ReadText implements platform.Accessibility.
func (a *Accessibility) ReadText(ctx context.Context, ref platform.ElementRef, r platform.TextRange) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "ReadText", ref, platform.CapText, rangeStr(r))
	if err != nil {
		return "", err
	}
	if err := checkRange(r, len(e.text)); err != nil {
		return "", err
	}
	return string(e.text[r.Start:r.End]), nil
}

// TextAt implements platform.Accessibility.
func (a *Accessibility) TextAt(ctx context.Context, ref platform.ElementRef, offset int, g platform.Granularity) (string, platform.TextRange, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "TextAt", ref, platform.CapText, fmt.Sprintf("%d g%d", offset, g))
	if err != nil {
		return "", platform.TextRange{}, err
	}
	if len(e.text) == 0 && offset == 0 {
		return "", platform.TextRange{}, nil
	}
	if offset < 0 || offset >= len(e.text) {
		return "", platform.TextRange{}, fmt.Errorf("%w: offset %d in text of %d runes", platform.ErrRange, offset, len(e.text))
	}
	for _, r := range segments(e.text, g) {
		if offset >= r.Start && offset < r.End {
			return string(e.text[r.Start:r.End]), r, nil
		}
	}
	return "", platform.TextRange{}, fmt.Errorf("%w: offset %d", platform.ErrRange, offset)
}

// Caret implements platform.Accessibility.
func (a *Accessibility) Caret(ctx context.Context, ref platform.ElementRef) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "Caret", ref, platform.CapText, "")
	if err != nil {
		return 0, err
	}
	return e.caret, nil
}

// SetCaret implements platform.Accessibility.
func (a *Accessibility) SetCaret(ctx context.Context, ref platform.ElementRef, offset int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "SetCaret", ref, platform.CapText, fmt.Sprint(offset))
	if err != nil {
		return err
	}
	if err := checkRange(platform.TextRange{Start: offset, End: offset}, len(e.text)); err != nil {
		return err
	}
	e.caret, e.sel = offset, nil
	return nil
}

// Selection implements platform.Accessibility.
func (a *Accessibility) Selection(ctx context.Context, ref platform.ElementRef) (platform.TextRange, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "Selection", ref, platform.CapText, "")
	if err != nil {
		return platform.TextRange{}, false, err
	}
	if e.sel == nil {
		return platform.TextRange{}, false, nil
	}
	return *e.sel, true, nil
}

// SetSelection implements platform.Accessibility.
func (a *Accessibility) SetSelection(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "SetSelection", ref, platform.CapText, rangeStr(r))
	if err != nil {
		return err
	}
	if err := checkRange(r, len(e.text)); err != nil {
		return err
	}
	e.caret = r.End
	if r.Empty() {
		e.sel = nil
	} else {
		e.sel = &r
	}
	return nil
}

// ScrollTextIntoView implements platform.Accessibility.
func (a *Accessibility) ScrollTextIntoView(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "ScrollTextIntoView", ref, platform.CapText, rangeStr(r))
	if err != nil {
		return err
	}
	return checkRange(r, len(e.text))
}

// InsertText implements platform.Accessibility. The caret and selection move
// with the text: positions at or after offset shift right.
func (a *Accessibility) InsertText(ctx context.Context, ref platform.ElementRef, offset int, text string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "InsertText", ref, platform.CapEditableText, fmt.Sprintf("%d %q", offset, text))
	if err != nil {
		return err
	}
	if err := checkRange(platform.TextRange{Start: offset, End: offset}, len(e.text)); err != nil {
		return err
	}
	if !e.States.Has(platform.StateEditable) || e.States.Has(platform.StateReadOnly) {
		return fmt.Errorf("%w: element %s is read-only", platform.ErrUnsupported, ref)
	}
	if !a.NoUndo {
		e.push()
	}
	ins := []rune(text)
	e.text = slices.Concat(e.text[:offset], ins, e.text[offset:])
	shift := func(p int) int {
		if p >= offset {
			return p + len(ins)
		}
		return p
	}
	e.caret = shift(e.caret)
	if e.sel != nil {
		e.sel = &platform.TextRange{Start: shift(e.sel.Start), End: shift(e.sel.End)}
	}
	return nil
}

// DeleteText implements platform.Accessibility. Positions inside the deleted
// range collapse to its start.
func (a *Accessibility) DeleteText(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "DeleteText", ref, platform.CapEditableText, rangeStr(r))
	if err != nil {
		return err
	}
	if err := checkRange(r, len(e.text)); err != nil {
		return err
	}
	if !e.States.Has(platform.StateEditable) || e.States.Has(platform.StateReadOnly) {
		return fmt.Errorf("%w: element %s is read-only", platform.ErrUnsupported, ref)
	}
	if !a.NoUndo {
		e.push()
	}
	e.text = slices.Concat(e.text[:r.Start], e.text[r.End:])
	shift := func(p int) int {
		switch {
		case p >= r.End:
			return p - r.Len()
		case p > r.Start:
			return r.Start
		}
		return p
	}
	e.caret = shift(e.caret)
	if e.sel != nil {
		s := platform.TextRange{Start: shift(e.sel.Start), End: shift(e.sel.End)}
		if s.Empty() {
			e.sel = nil
		} else {
			e.sel = &s
		}
	}
	return nil
}

// Actions implements platform.Accessibility.
func (a *Accessibility) Actions(ctx context.Context, ref platform.ElementRef) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "Actions", ref, platform.CapAction, "")
	if err != nil {
		return nil, err
	}
	return slices.Clone(e.actions), nil
}

// Do implements platform.Accessibility. It only records the call: what the
// action does to the app is up to the test.
func (a *Accessibility) Do(ctx context.Context, ref platform.ElementRef, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, err := a.get(ctx, "Do", ref, platform.CapAction, action)
	if err != nil {
		return err
	}
	if !slices.Contains(e.actions, action) {
		return fmt.Errorf("%w: element %s has no action %q", platform.ErrNotFound, ref, action)
	}
	return nil
}

// Focus implements platform.Accessibility and moves the fake's focus.
func (a *Accessibility) Focus(ctx context.Context, ref platform.ElementRef) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.get(ctx, "Focus", ref, platform.CapComponent, ""); err != nil {
		return err
	}
	a.setFocusLocked(ref)
	return nil
}

// ScrollTo implements platform.Accessibility.
func (a *Accessibility) ScrollTo(ctx context.Context, ref platform.ElementRef) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.get(ctx, "ScrollTo", ref, platform.CapComponent, "")
	return err
}

// Click implements platform.PointerClick (through Platform).
func (a *Accessibility) Click(ctx context.Context, ref platform.ElementRef) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.get(ctx, "Click", ref, platform.CapComponent, ""); err != nil {
		return err
	}
	if a.NoPointer {
		return fmt.Errorf("%w: no pointer device", platform.ErrUnsupported)
	}
	return nil
}

func rangeStr(r platform.TextRange) string { return fmt.Sprintf("[%d,%d)", r.Start, r.End) }

// segments splits text into the units of granularity g, covering all of it.
func segments(text []rune, g platform.Granularity) []platform.TextRange {
	n := len(text)
	var out []platform.TextRange
	start := 0
	cut := func(end int) {
		if end > start {
			out = append(out, platform.TextRange{Start: start, End: end})
			start = end
		}
	}
	switch g {
	case platform.GranChar:
		for i := 1; i <= n; i++ {
			cut(i)
		}
	case platform.GranWord:
		isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' }
		for i := 1; i <= n; i++ {
			if i == n || isWord(text[i]) != isWord(text[i-1]) {
				cut(i)
			}
		}
	case platform.GranLine:
		for i := 0; i < n; i++ {
			if text[i] == '\n' {
				cut(i + 1)
			}
		}
		cut(n)
	case platform.GranParagraph:
		// A paragraph ends after a run of two or more newlines.
		for i := 0; i < n; i++ {
			if text[i] == '\n' && i+1 < n && text[i+1] == '\n' {
				j := i
				for j < n && text[j] == '\n' {
					j++
				}
				cut(j)
				i = j - 1
			}
		}
		cut(n)
	case platform.GranSentence:
		// A sentence ends after . ! or ? (and any closing quote) and the
		// spaces that follow.
		for i := 0; i < n; i++ {
			if text[i] != '.' && text[i] != '!' && text[i] != '?' {
				continue
			}
			j := i + 1
			for j < n && (text[j] == '"' || text[j] == '\'' || text[j] == ')') {
				j++
			}
			if j < n && !unicode.IsSpace(text[j]) {
				continue
			}
			for j < n && unicode.IsSpace(text[j]) {
				j++
			}
			cut(j)
			i = j - 1
		}
		cut(n)
	}
	return out
}
