package textedit

import (
	"fmt"
	"sort"

	"github.com/irobinson010/footman/internal/platform"
)

// Embedded is the object replacement character that accessibility toolkits
// put in text where a non-text child (an image, a table) sits.
const Embedded = '￼'

// DefaultMaxRunes is the default size cap of a Buffer (ADR-0046: 1 MiB).
const DefaultMaxRunes = 1 << 20

// BufferOpts configures NewBuffer.
type BufferOpts struct {
	// MaxRunes caps the buffer; 0 means DefaultMaxRunes. Text past the cap is
	// dropped and Buffer.Truncated is set.
	MaxRunes int
}

// Span is a part of a buffer range inside one element: Range is relative to
// that element's own text, which is what the per-element accessibility calls
// take.
type Span struct {
	Element int
	Range   platform.TextRange
}

type elemSpan struct {
	index, start, end int // buffer offsets; the separator rune sits at end
}

// Buffer joins the text of several text-bearing elements (paragraphs, text
// nodes) into one string, separated by one "\n" each, with a map from buffer
// offsets back to (element, offset). Finding crosses element boundaries; an
// edit maps back through Spans.
type Buffer struct {
	runes []rune
	elems []elemSpan
	// Truncated is true when the size cap cut the text off.
	Truncated bool

	text      string
	haveSents bool
	sents     []platform.TextRange
	havePara  bool
	paras     []platform.TextRange
	toks      []Token
	haveToks  bool
}

// NewBuffer builds a buffer from element texts in document order. Element
// indexes in Locate and Spans are positions in elems.
func NewBuffer(elems []string, opts BufferOpts) *Buffer {
	limit := opts.MaxRunes
	if limit <= 0 {
		limit = DefaultMaxRunes
	}
	b := &Buffer{}
	for i, e := range elems {
		if i > 0 {
			if len(b.runes) >= limit {
				b.Truncated = true
				break
			}
			b.runes = append(b.runes, '\n')
		}
		start := len(b.runes)
		rs := []rune(e)
		if room := limit - start; len(rs) > room {
			rs = rs[:room]
			b.Truncated = true
		}
		b.runes = append(b.runes, rs...)
		b.elems = append(b.elems, elemSpan{index: i, start: start, end: len(b.runes)})
		if b.Truncated {
			break
		}
	}
	return b
}

// FromString is a buffer of one element.
func FromString(s string) *Buffer { return NewBuffer([]string{s}, BufferOpts{}) }

// Len is the length of the buffer in runes.
func (b *Buffer) Len() int { return len(b.runes) }

// Text is the whole buffer.
func (b *Buffer) Text() string {
	if b.text == "" && len(b.runes) > 0 {
		b.text = string(b.runes)
	}
	return b.text
}

// Valid reports whether r lies inside the buffer.
func (b *Buffer) Valid(r platform.TextRange) bool {
	return r.Start >= 0 && r.End >= r.Start && r.End <= len(b.runes)
}

// Slice returns the text in r, or false when r is out of range.
func (b *Buffer) Slice(r platform.TextRange) (string, bool) {
	if !b.Valid(r) {
		return "", false
	}
	return string(b.runes[r.Start:r.End]), true
}

// Locate maps a buffer offset to an element and the offset inside it. An
// offset on the separator after an element belongs to the end of that element;
// the first offset of the next element belongs to the next. It returns false
// outside the buffer.
func (b *Buffer) Locate(off int) (elem, rel int, ok bool) {
	if off < 0 || off > len(b.runes) || len(b.elems) == 0 {
		return 0, 0, false
	}
	i := sort.Search(len(b.elems), func(i int) bool { return b.elems[i].end >= off })
	if i == len(b.elems) {
		return 0, 0, false
	}
	e := b.elems[i]
	return e.index, off - e.start, true
}

// Spans splits the buffer range r into per-element ranges, skipping the
// separators. An empty range yields one empty span at its element.
func (b *Buffer) Spans(r platform.TextRange) ([]Span, error) {
	if !b.Valid(r) {
		return nil, fmt.Errorf("textedit: range %d-%d: %w", r.Start, r.End, platform.ErrRange)
	}
	if r.Start == r.End {
		e, rel, ok := b.Locate(r.Start)
		if !ok {
			return nil, fmt.Errorf("textedit: offset %d: %w", r.Start, platform.ErrRange)
		}
		return []Span{{e, platform.TextRange{Start: rel, End: rel}}}, nil
	}
	var out []Span
	for _, e := range b.elems {
		s, t := max(r.Start, e.start), min(r.End, e.end)
		if s < t {
			out = append(out, Span{e.index, platform.TextRange{Start: s - e.start, End: t - e.start}})
		}
	}
	return out, nil
}

// HasEmbedded reports whether r contains an Embedded placeholder.
func (b *Buffer) HasEmbedded(r platform.TextRange) bool {
	if !b.Valid(r) {
		return false
	}
	for _, c := range b.runes[r.Start:r.End] {
		if c == Embedded {
			return true
		}
	}
	return false
}

// separatorAt reports whether offset o is the separator between two elements.
func (b *Buffer) separatorAt(o int) bool {
	for i := 0; i+1 < len(b.elems); i++ {
		if b.elems[i].end == o {
			return true
		}
	}
	return false
}

func (b *Buffer) tokens() []Token {
	if !b.haveToks {
		b.toks, b.haveToks = tokenize(b.runes), true
	}
	return b.toks
}
