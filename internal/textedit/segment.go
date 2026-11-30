package textedit

import (
	"sort"
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// Unit is a kind of text segment for "this sentence", "select the word".
type Unit int

const (
	Word Unit = iota + 1
	Line
	Sentence
	Paragraph
)

// Segment returns the unit of kind u that holds off, as a range. It returns
// false when off is outside the buffer or the buffer has no such unit.
//
//   - Line: the text between line breaks ("\n", "\r\n", "\r", U+2028, U+2029),
//     without the break. An offset at the end of a line is on that line.
//   - Paragraph: a run of non-blank lines. A blank line, or the boundary
//     between two buffer elements, ends a paragraph. An offset between two
//     paragraphs resolves to the earlier one.
//   - Sentence: see Sentences. The sentence holding the caret; a caret exactly
//     between two sentences (at the end of the first, or in the white space
//     before the second) resolves to the earlier one, and the first offset of
//     the second sentence is in the second.
//   - Word: the word holding off; at the end of a word, that word; in white
//     space or punctuation, the next word, or the last word if there is none.
func (b *Buffer) Segment(u Unit, off int) (platform.TextRange, bool) {
	if off < 0 || off > len(b.runes) {
		return platform.TextRange{}, false
	}
	switch u {
	case Line:
		return pickRange(b.Lines(), off)
	case Paragraph:
		return pickRange(b.Paragraphs(), off)
	case Sentence:
		return pickRange(b.Sentences(), off)
	case Word:
		return b.wordAt(off)
	}
	return platform.TextRange{}, false
}

// pickRange returns the last range starting at or before off (the first range
// when off precedes them all).
func pickRange(rs []platform.TextRange, off int) (platform.TextRange, bool) {
	if len(rs) == 0 {
		return platform.TextRange{}, false
	}
	i := sort.Search(len(rs), func(i int) bool { return rs[i].Start > off })
	return rs[max(i-1, 0)], true
}

func (b *Buffer) wordAt(off int) (platform.TextRange, bool) {
	toks := b.tokens()
	if len(toks) == 0 {
		return platform.TextRange{}, false
	}
	i := sort.Search(len(toks), func(i int) bool { return toks[i].End >= off })
	// toks[i] is the first token ending at or after off.
	if i == len(toks) {
		i = len(toks) - 1 // off is past the last word
	}
	t := toks[i]
	if off < t.Start || off > t.End {
		// off is in a gap before t: take t, the next word.
		return platform.TextRange{Start: t.Start, End: t.End}, true
	}
	if off == t.End && i+1 < len(toks) && toks[i+1].Start == off {
		t = toks[i+1] // touching words (symbols): the one that starts here
	}
	return platform.TextRange{Start: t.Start, End: t.End}, true
}

// Words returns the range of every word in document order.
func (b *Buffer) Words() []platform.TextRange {
	toks := b.tokens()
	out := make([]platform.TextRange, len(toks))
	for i, t := range toks {
		out[i] = platform.TextRange{Start: t.Start, End: t.End}
	}
	return out
}

func isLineBreak(r rune) bool { return r == '\n' || r == '\r' || r == ' ' || r == ' ' }

// Lines returns the range of every line, break excluded. A buffer always has
// at least one line, possibly empty.
func (b *Buffer) Lines() []platform.TextRange {
	var out []platform.TextRange
	rs := b.runes
	start := 0
	for i := 0; i < len(rs); i++ {
		if !isLineBreak(rs[i]) {
			continue
		}
		out = append(out, platform.TextRange{Start: start, End: i})
		if rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
			i++
		}
		start = i + 1
	}
	return append(out, platform.TextRange{Start: start, End: len(rs)})
}

func (b *Buffer) blank(r platform.TextRange) bool {
	for _, c := range b.runes[r.Start:r.End] {
		if !unicode.IsSpace(c) {
			return false
		}
	}
	return true
}

// Paragraphs returns the range of every paragraph in document order.
func (b *Buffer) Paragraphs() []platform.TextRange {
	if b.havePara {
		return b.paras
	}
	var out []platform.TextRange
	var cur *platform.TextRange
	prevEnd := -1
	for _, l := range b.Lines() {
		if b.blank(l) {
			cur = nil
			prevEnd = l.End
			continue
		}
		if cur != nil && b.separatorAt(prevEnd) {
			cur = nil
		}
		if cur == nil {
			out = append(out, platform.TextRange{Start: l.Start, End: l.End})
			cur = &out[len(out)-1]
		} else {
			cur.End = l.End
		}
		prevEnd = l.End
	}
	b.paras, b.havePara = out, true
	return out
}

// Sentences returns the range of every sentence in document order, without
// the white space between them.
//
// The rules are a pragmatic subset of Unicode sentence segmentation (UAX 29)
// plus an abbreviation list, applied inside each paragraph:
//
//   - A sentence ends at ".", "!", "?", "…" and their relatives (CJK, Arabic,
//     Devanagari), any closing quotes or brackets after them, and then white
//     space or the end of the paragraph. A terminator with no white space after
//     it never ends a sentence, which keeps decimals ("3.14"), URLs and
//     "e.g" intact. CJK terminators need no white space.
//   - "!" and "?" always end a sentence, except right after a closing quote
//     when a lower-case word follows ("Why?" she asked).
//   - A period followed by a lower-case letter does not.
//   - Titles and similar (Mr., Dr., Prof., St., vs., e.g., i.e., cf.) never
//     end one. Words like etc., a.m., p.m., Inc., No., Fig. and dotted
//     initialisms (U.S.) end one only when the next word is capitalized.
//   - A single capital letter and a period (an initial: "J. R. R. Tolkien")
//     does not end one.
//   - An ellipsis ("..." or "…") ends one only when the next word is
//     capitalized.
//
// A single line break inside a paragraph is white space, so hard-wrapped text
// is one sentence per full stop, not one per line.
func (b *Buffer) Sentences() []platform.TextRange {
	if b.haveSents {
		return b.sents
	}
	var out []platform.TextRange
	for _, p := range b.Paragraphs() {
		out = b.splitSentences(out, p)
	}
	b.sents, b.haveSents = out, true
	return out
}

func isTerminator(r rune) bool {
	return strings.ContainsRune(".!?…‥‼⁇⁈⁉。！？．؟۔।", r)
}

func isCJKTerminator(r rune) bool { return strings.ContainsRune("。！？．", r) }

func isCloser(r rune) bool { return strings.ContainsRune("\"'”’)]}»›」』）】", r) }

func isOpener(r rune) bool { return strings.ContainsRune("\"'“‘([{«‹「『（【¿¡", r) }

var alwaysAbbr = setOf("mr", "mrs", "ms", "mx", "dr", "prof", "sr", "jr", "st", "mt", "vs", "cf",
	"viz", "e.g", "i.e", "gen", "col", "sgt", "capt", "lt", "rev", "hon", "fr", "mme", "mlle", "messrs")

var softAbbr = setOf("etc", "a.m", "p.m", "inc", "ltd", "co", "corp", "no", "fig", "approx", "dept",
	"est", "ph.d", "u.s", "u.k", "jan", "feb", "mar", "apr", "jun", "jul", "aug", "sep", "sept", "oct", "nov", "dec")

func setOf(s ...string) map[string]bool {
	m := make(map[string]bool, len(s))
	for _, x := range s {
		m[x] = true
	}
	return m
}

func (b *Buffer) splitSentences(out []platform.TextRange, p platform.TextRange) []platform.TextRange {
	rs := b.runes
	skip := func(i int) int {
		for i < p.End && unicode.IsSpace(rs[i]) {
			i++
		}
		return i
	}
	start := skip(p.Start)
	for i := start; i < p.End; i++ {
		if !isTerminator(rs[i]) {
			continue
		}
		j := i
		for j < p.End && isTerminator(rs[j]) {
			j++
		}
		k := j
		for k < p.End && isCloser(rs[k]) {
			k++
		}
		brk := false
		switch {
		case k >= p.End:
			brk = true
		case unicode.IsSpace(rs[k]) || isCJKTerminator(rs[j-1]):
			m := skip(k)
			brk = m >= p.End || b.endsSentence(p, i, j, m, k > j)
		}
		if brk {
			out = append(out, platform.TextRange{Start: start, End: k})
			start = skip(k)
		}
		i = k - 1
	}
	if start < p.End {
		end := p.End
		for end > start && unicode.IsSpace(rs[end-1]) {
			end--
		}
		if end > start && (len(out) == 0 || out[len(out)-1].End <= start) {
			out = append(out, platform.TextRange{Start: start, End: end})
		}
	}
	return out
}

// endsSentence decides whether the terminator run rs[i:j], followed by white
// space and then the text starting at m, ends a sentence.
func (b *Buffer) endsSentence(p platform.TextRange, i, j, m int, closed bool) bool {
	rs := b.runes
	hard := false
	for _, r := range rs[i:j] {
		if r != '.' && r != '…' && r != '‥' {
			hard = true
		}
	}
	for m < p.End && isOpener(rs[m]) {
		m++
	}
	var next rune
	if m < p.End {
		next = rs[m]
	}
	if hard {
		// "Why?" she asked: a quoted question or exclamation followed by a
		// lower-case word is still the same sentence.
		return !(closed && unicode.IsLower(next))
	}
	upper := unicode.IsUpper(next) || unicode.IsTitle(next)
	if j-i >= 2 || rs[i] != '.' { // ellipsis
		return upper
	}
	if unicode.IsLower(next) {
		return false
	}
	// the word the period ends, with its inner dots ("e.g", "a.m")
	s := i
	for s > p.Start && (unicode.IsLetter(rs[s-1]) || rs[s-1] == '.') {
		s--
	}
	w := strings.ToLower(strings.TrimLeft(string(rs[s:i]), "."))
	if w == "" {
		return true
	}
	if alwaysAbbr[w] {
		return false
	}
	if utf8Len(w) == 1 && unicode.IsUpper(rs[i-1]) { // an initial
		return false
	}
	if softAbbr[w] || dottedInitialism(w) {
		return upper
	}
	return true
}

func utf8Len(s string) int { return len([]rune(s)) }

func dottedInitialism(w string) bool {
	if !strings.Contains(w, ".") {
		return false
	}
	for _, part := range strings.Split(w, ".") {
		if utf8Len(part) != 1 {
			return false
		}
	}
	return true
}
