package textedit

import (
	"strings"
	"unicode"
)

// Token is one word of a text: lowercased, with punctuation, smart quotes,
// internal apostrophes and thousands commas removed. Start and End are the
// token's rune range in the source text. A hyphen or any other punctuation
// separates tokens, so "well-known" and "well known" are the same two tokens.
type Token struct {
	Text       string
	Start, End int

	src []int // source rune offset of each rune of Text
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}

func isApostrophe(r rune) bool { return r == '\'' || r == '’' || r == 'ʼ' || r == '‘' }

// Tokenize splits s into tokens. Emoji and other symbols are one token each.
func Tokenize(s string) []Token { return tokenize([]rune(s)) }

func tokenize(rs []rune) []Token {
	var toks []Token
	n := len(rs)
	for i := 0; i < n; {
		r := rs[i]
		if !isWordRune(r) {
			if r != Embedded && (unicode.Is(unicode.So, r) || r >= 0x1F000 && r <= 0x1FAFF) {
				// An emoji with its skin tone, variation selector and ZWJ
				// joins is one token.
				t := Token{Start: i}
				j := i
				for {
					t.Text += string(unicode.ToLower(rs[j]))
					t.src = append(t.src, j)
					j++
					for j < n && (rs[j] == 0xFE0F || rs[j] >= 0x1F3FB && rs[j] <= 0x1F3FF) {
						t.Text += string(unicode.ToLower(rs[j]))
						t.src = append(t.src, j)
						j++
					}
					if j+1 < n && rs[j] == 0x200D && (unicode.Is(unicode.So, rs[j+1]) || rs[j+1] >= 0x1F000) {
						t.Text += string(unicode.ToLower(rs[j]))
						t.src = append(t.src, j)
						j++
						continue
					}
					break
				}
				t.End = j
				toks = append(toks, t)
				i = j
				continue
			}
			i++
			continue
		}
		t := Token{Start: i}
		var text []rune
	scan:
		for i < n {
			c := rs[i]
			switch {
			case isWordRune(c):
				text = append(text, unicode.ToLower(c))
				t.src = append(t.src, i)
			case isApostrophe(c) && i+1 < n && len(text) > 0 && unicode.IsLetter(rs[i+1]) && unicode.IsLetter(rs[i-1]):
				// inside a word: dropped, "don't" is "dont"
			case (c == ',' || c == '.') && i+1 < n && unicode.IsDigit(rs[i-1]) && unicode.IsDigit(rs[i+1]):
				// inside a number: "1,000" is "1000", "3.14" stays
				if c == '.' {
					text = append(text, '.')
					t.src = append(t.src, i)
				}
			default:
				break scan
			}
			i++
		}
		t.Text, t.End = string(text), i
		toks = append(toks, t)
	}
	return toks
}

// Normalized is text reduced to lowercase tokens joined by single spaces,
// with a map back to the source.
type Normalized struct {
	Text string
	// Orig[i] is the source rune offset of the i'th rune of Text. A joining
	// space maps to the start of the gap it stands for.
	Orig  []int
	runes []rune
}

// Normalize returns the normalized form of s and the map back to s's rune
// offsets.
func Normalize(s string) Normalized {
	return normalizeRunes([]rune(s))
}

func normalizeRunes(rs []rune) Normalized {
	var n Normalized
	prevEnd := 0
	for i, t := range tokenize(rs) {
		if i > 0 {
			n.runes = append(n.runes, ' ')
			n.Orig = append(n.Orig, prevEnd)
		}
		for j, c := range []rune(t.Text) {
			n.runes = append(n.runes, c)
			n.Orig = append(n.Orig, t.src[j])
		}
		prevEnd = t.End
	}
	n.Text = string(n.runes)
	return n
}

// Source maps the normalized rune range [a, b) back to the source range it
// covers. It returns false for an empty or out-of-range input.
func (n Normalized) Source(a, b int) (start, end int, ok bool) {
	if a < 0 || b > len(n.Orig) || a >= b {
		return 0, 0, false
	}
	return n.Orig[a], n.Orig[b-1] + 1, true
}

// foldTable maps common precomposed Latin letters to their base letter, so a
// word with and without accents is the same word to the speech-tolerant tier.
// Combining marks are dropped separately.
var foldTable = func() map[rune]rune {
	m := map[rune]rune{'ß': 's', 'æ': 'a', 'œ': 'o', 'ø': 'o', 'đ': 'd', 'ł': 'l'}
	for base, set := range map[rune]string{
		'a': "àáâãäåāăą", 'c': "çćĉċč", 'd': "ď", 'e': "èéêëēĕėęě", 'g': "ĝğġģ",
		'h': "ĥ", 'i': "ìíîïĩīĭįı", 'j': "ĵ", 'k': "ķ", 'l': "ĺļľ", 'n': "ñńņň",
		'o': "òóôõöōŏő", 'r': "ŕŗř", 's': "śŝşš", 't': "ţť", 'u': "ùúûüũūŭůűų",
		'w': "ŵ", 'y': "ýÿŷ", 'z': "źżž",
	} {
		for _, r := range set {
			m[r] = base
		}
	}
	return m
}()

// fold lowercases s, drops combining marks and maps accented Latin letters to
// their base letters.
func fold(s string) string {
	var sb strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if b, ok := foldTable[r]; ok {
			r = b
		}
		sb.WriteRune(r)
	}
	return sb.String()
}
