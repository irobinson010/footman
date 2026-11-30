package textedit

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// DefaultLargeEdit is the number of characters above which an edit is
// Destructive (handsfree.large_edit_chars, ADR-0046 section 3).
const DefaultLargeEdit = 200

// ErrEmptyTarget is returned when an operation that needs a target gets an
// empty one (deleting nothing, replacing nothing).
var ErrEmptyTarget = errors.New("textedit: empty target")

// Op is what the user asked for.
type Op int

const (
	// OpReplace replaces Target with Text.
	OpReplace Op = iota + 1
	// OpDelete deletes Target.
	OpDelete
	// OpInsertAfter inserts Text after Target.
	OpInsertAfter
	// OpInsertBefore inserts Text before Target.
	OpInsertBefore
	// OpMoveTo moves the caret to the end of Target, or its start when
	// Intent.AtStart is set. Nothing is selected or changed.
	OpMoveTo
	// OpSelect selects Target.
	OpSelect
)

func (o Op) String() string {
	switch o {
	case OpReplace:
		return "replace"
	case OpDelete:
		return "delete"
	case OpInsertAfter:
		return "insert-after"
	case OpInsertBefore:
		return "insert-before"
	case OpMoveTo:
		return "move-to"
	case OpSelect:
		return "select"
	}
	return fmt.Sprintf("Op(%d)", int(o))
}

// Intent is a parsed spoken edit. Target is resolved by the caller from Find
// or Segment (the grammar decides which; textedit does not parse speech).
type Intent struct {
	Op     Op
	Target platform.TextRange
	// Text is the replacement or inserted text, already formatted.
	Text string
	// AtStart makes OpMoveTo land at the start of Target.
	AtStart bool
}

// PlanOpts configures Plan.
type PlanOpts struct {
	// LargeEdit is the character count above which an edit is Destructive;
	// 0 means DefaultLargeEdit.
	LargeEdit int
	// NoTidy turns off the white-space tidying of deletions and the spacing
	// of insertions; the plan then changes exactly Target and Text.
	NoTidy bool
}

// Edit replaces Range of the buffer with Text. Spans is Range split per
// element, for the direct EditableText path.
type Edit struct {
	Range platform.TextRange
	Text  string
	Spans []Span
}

// EditPlan is what to do to the text. The default edit path (ADR-0046 section
// 3) selects Select and then types the Edits' Text over it; the direct path
// applies Edits through the per-element spans.
type EditPlan struct {
	Op Op
	// Select is the range to select first. For an insertion it is empty (a
	// caret position); for OpMoveTo it is the empty range at the new caret.
	Select platform.TextRange
	// Edits are the changes, in document order; empty for OpSelect and
	// OpMoveTo. A plan has at most one today.
	Edits []Edit
	// Removed and Inserted count runes.
	Removed, Inserted int
	// Destructive is set when the edit removes more than the large-edit
	// limit, removes all the content, or removes an embedded object. The
	// caller asks before applying (ADR-0046 section 9).
	Destructive bool
	// Reason says why Destructive is set, for the confirmation prompt.
	Reason string
}

// Plan turns an Intent into an EditPlan against buf. Offsets outside the
// buffer give an error wrapping platform.ErrRange.
//
// Unless NoTidy is set: deleting a word between two spaces also removes one
// of them (and one before it when only punctuation or the end follows), and an
// inserted text gets a space between it and a neighboring word when both would
// otherwise run together. Replacements are exact.
func Plan(buf *Buffer, in Intent, opts PlanOpts) (EditPlan, error) {
	t := in.Target
	if !buf.Valid(t) {
		return EditPlan{}, fmt.Errorf("textedit: target %d-%d: %w", t.Start, t.End, platform.ErrRange)
	}
	large := opts.LargeEdit
	if large <= 0 {
		large = DefaultLargeEdit
	}
	p := EditPlan{Op: in.Op}
	var rng platform.TextRange
	text := in.Text
	switch in.Op {
	case OpSelect:
		p.Select = t
		return p, nil
	case OpMoveTo:
		at := t.End
		if in.AtStart {
			at = t.Start
		}
		p.Select = platform.TextRange{Start: at, End: at}
		return p, nil
	case OpReplace:
		if t.Start == t.End && text == "" {
			return p, ErrEmptyTarget
		}
		rng = t
	case OpDelete:
		if t.Start == t.End {
			return p, ErrEmptyTarget
		}
		rng, text = t, ""
		if !opts.NoTidy {
			rng = tidyDelete(buf, t)
		}
	case OpInsertAfter, OpInsertBefore:
		at := t.End
		if in.Op == OpInsertBefore {
			at = t.Start
		}
		rng = platform.TextRange{Start: at, End: at}
		if !opts.NoTidy {
			text = spaceInsert(buf, at, text)
		}
	default:
		return p, fmt.Errorf("textedit: unknown op %d", int(in.Op))
	}
	spans, err := buf.Spans(rng)
	if err != nil {
		return p, err
	}
	p.Select = rng
	p.Edits = []Edit{{Range: rng, Text: text, Spans: spans}}
	p.Removed, p.Inserted = rng.End-rng.Start, len([]rune(text))
	switch {
	case p.Removed > large:
		p.Destructive, p.Reason = true, fmt.Sprintf("it removes %d characters", p.Removed)
	case p.Removed > 0 && buf.HasEmbedded(rng):
		p.Destructive, p.Reason = true, "it removes an embedded object"
	case p.Removed > 0 && !buf.Truncated && removesAll(buf, rng):
		p.Destructive, p.Reason = true, "it removes all the text"
	}
	return p, nil
}

// removesAll reports whether everything outside r is white space.
func removesAll(buf *Buffer, r platform.TextRange) bool {
	for i, c := range buf.runes {
		if (i < r.Start || i >= r.End) && !unicode.IsSpace(c) {
			return false
		}
	}
	return true
}

func tidyDelete(buf *Buffer, t platform.TextRange) platform.TextRange {
	rs := buf.runes
	space := func(i int) bool { return i >= 0 && i < len(rs) && (rs[i] == ' ' || rs[i] == '\t') }
	switch {
	case space(t.Start-1) && space(t.End):
		t.End++
	case space(t.Start-1) && (t.End == len(rs) || strings.ContainsRune(".,;:!?)]}\n\r", rs[t.End])):
		t.Start--
	}
	return t
}

// wordStart and wordEnd say whether a rune can begin or end a run of words, so
// "quick" after "the" needs a space and "." after "dog" does not.
func wordStart(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || isOpener(r) }
func wordEnd(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune(".,;:!?)]}\"'”’»", r)
}

func spaceInsert(buf *Buffer, at int, text string) string {
	tr := []rune(text)
	if len(tr) == 0 {
		return text
	}
	rs := buf.runes
	if at > 0 && wordEnd(rs[at-1]) && wordStart(tr[0]) {
		text = " " + text
	}
	if at < len(rs) && wordStart(rs[at]) && wordEnd(tr[len(tr)-1]) {
		text += " "
	}
	return text
}

// Apply returns text with the plan's edits applied, for tests and for fake
// backends. Offsets are runes; it returns an error wrapping
// platform.ErrRange if an edit lies outside text.
func Apply(text string, p EditPlan) (string, error) {
	rs := []rune(text)
	for i := len(p.Edits) - 1; i >= 0; i-- {
		e := p.Edits[i]
		if e.Range.Start < 0 || e.Range.End < e.Range.Start || e.Range.End > len(rs) {
			return "", fmt.Errorf("textedit: edit %d-%d: %w", e.Range.Start, e.Range.End, platform.ErrRange)
		}
		out := append([]rune{}, rs[:e.Range.Start]...)
		out = append(out, []rune(e.Text)...)
		rs = append(out, rs[e.Range.End:]...)
	}
	return string(rs), nil
}
