package textedit

import "strings"

// PhoneticKey returns the classic (Lawrence Philips, 1990) Metaphone key of a
// word: a short consonant skeleton in which words that sound alike share a
// key ("write" and "right" are both RT, "there" and "their" both 0R, with 0
// for the "th" sound). It is the second tier's homophone test. Metaphone was
// chosen over Double Metaphone because the second tier only needs "sounds
// alike", the table is small, and the alternate keys of Double Metaphone add
// false matches that a mutating command can ill afford. Only the letters a-z
// are considered (the caller folds accents); a word with none returns "".
func PhoneticKey(word string) string {
	var w []byte
	for _, r := range fold(word) {
		if r >= 'a' && r <= 'z' {
			w = append(w, byte(r)-'a'+'A')
		}
	}
	if len(w) == 0 {
		return ""
	}
	at := func(i int) byte {
		if i < 0 || i >= len(w) {
			return 0
		}
		return w[i]
	}
	vowel := func(c byte) bool { return c != 0 && strings.IndexByte("AEIOU", c) >= 0 }
	var out []byte
	i := 0
	switch {
	case strings.HasPrefix(string(w), "AE"), strings.HasPrefix(string(w), "GN"),
		strings.HasPrefix(string(w), "KN"), strings.HasPrefix(string(w), "PN"),
		strings.HasPrefix(string(w), "WR"):
		i = 1
	case w[0] == 'X':
		out = append(out, 'S')
		i = 1
	case strings.HasPrefix(string(w), "WH"):
		out = append(out, 'W')
		i = 2
	}
	for ; i < len(w); i++ {
		c := w[i]
		if c == at(i-1) && c != 'C' {
			continue
		}
		next, next2 := at(i+1), at(i+2)
		switch c {
		case 'A', 'E', 'I', 'O', 'U':
			if i == 0 {
				out = append(out, c)
			}
		case 'B':
			if !(at(i-1) == 'M' && i == len(w)-1) {
				out = append(out, 'B')
			}
		case 'C':
			switch {
			case next == 'I' && next2 == 'A':
				out = append(out, 'X')
			case next == 'H':
				if at(i-1) == 'S' {
					out = append(out, 'K')
				} else {
					out = append(out, 'X')
				}
				i++
			case next == 'I' || next == 'E' || next == 'Y':
				if at(i-1) != 'S' {
					out = append(out, 'S')
				}
			default:
				out = append(out, 'K')
			}
		case 'D':
			if next == 'G' && (next2 == 'E' || next2 == 'Y' || next2 == 'I') {
				out = append(out, 'J')
				i++
			} else {
				out = append(out, 'T')
			}
		case 'G':
			switch {
			case next == 'H' && !vowel(next2):
				// "ght", "gh" at the end: silent
				i++
			case next == 'N' && (i+2 == len(w) || (next2 == 'E' && at(i+3) == 'D' && i+4 == len(w))):
				// silent
			case (next == 'I' || next == 'E' || next == 'Y') && at(i-1) != 'G':
				out = append(out, 'J')
			default:
				out = append(out, 'K')
			}
		case 'H':
			if vowel(next) && !strings.ContainsRune("CGPST", rune(at(i-1))) {
				out = append(out, 'H')
			}
		case 'K':
			if at(i-1) != 'C' {
				out = append(out, 'K')
			}
		case 'P':
			if next == 'H' {
				out = append(out, 'F')
				i++
			} else {
				out = append(out, 'P')
			}
		case 'Q':
			out = append(out, 'K')
		case 'S':
			switch {
			case next == 'H':
				out = append(out, 'X')
				i++
			case next == 'I' && (next2 == 'O' || next2 == 'A'):
				out = append(out, 'X')
			default:
				out = append(out, 'S')
			}
		case 'T':
			switch {
			case next == 'I' && (next2 == 'O' || next2 == 'A'):
				out = append(out, 'X')
			case next == 'H':
				out = append(out, '0')
				i++
			case next == 'C' && next2 == 'H':
				// "tch": the T is silent
			default:
				out = append(out, 'T')
			}
		case 'V':
			out = append(out, 'F')
		case 'W', 'Y':
			if vowel(next) {
				out = append(out, c)
			}
		case 'X':
			out = append(out, 'K', 'S')
		case 'Z':
			out = append(out, 'S')
		default: // F J L M N R
			out = append(out, c)
		}
	}
	return string(out)
}
