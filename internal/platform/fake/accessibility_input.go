package fake

import (
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/platform"
)

// LinkInput makes the fake Input act on the focused element of the tree, the
// way typing and keys do in a real app: Type and Paste replace the selection
// (or insert at the caret) and enter the app's undo stack, "Delete" and
// "BackSpace" remove the selection, and "Ctrl+Z" is the app's undo. Without
// it Input only records, as before. It lets a test follow "replace brown with
// red" from the select-then-type edit path to the text.
func (p *Platform) LinkInput() {
	p.input.mu.Lock()
	p.input.target = p.A11y
	p.input.mu.Unlock()
}

// typeAtFocus puts text where a keyboard would: over the selection of the
// focused editable element, else at its caret. It reports whether there was
// such an element.
func (a *Accessibility) typeAtFocus(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.elems[a.focused]
	if e == nil || e.Sensitive || !e.States.Has(platform.StateEditable) || e.States.Has(platform.StateReadOnly) {
		return false
	}
	e.push()
	at, end := e.caret, e.caret
	if e.sel != nil {
		at, end = e.sel.Start, e.sel.End
	}
	ins := []rune(text)
	e.text = slices.Concat(e.text[:at], ins, e.text[end:])
	e.caret, e.sel = at+len(ins), nil
	return true
}

// keyAtFocus applies a key to the focused element: Delete and BackSpace
// remove the selection, Ctrl+Z undoes.
func (a *Accessibility) keyAtFocus(combo string) {
	switch strings.ToLower(combo) {
	case "ctrl+z":
		a.mu.Lock()
		ref := a.focused
		a.mu.Unlock()
		a.Undo(ref)
	case "delete", "backspace":
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.elems[a.focused]
		if e != nil && !e.Sensitive && e.sel != nil && e.States.Has(platform.StateEditable) {
			e.push()
			s := *e.sel
			e.text = slices.Concat(e.text[:s.Start], e.text[s.End:])
			e.caret, e.sel = s.Start, nil
		}
	}
}
