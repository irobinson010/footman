package textedit

import (
	"strconv"
	"strings"
)

// Number words, so that "twenty one" and "21", "second" and "2nd" are equal to
// the speech-tolerant tier. Cardinals and ordinals are handled up to the
// billions.

var units = map[string]int64{
	"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12,
	"thirteen": 13, "fourteen": 14, "fifteen": 15, "sixteen": 16,
	"seventeen": 17, "eighteen": 18, "nineteen": 19,
}

var tens = map[string]int64{
	"twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60,
	"seventy": 70, "eighty": 80, "ninety": 90,
}

var scales = map[string]int64{
	"hundred": 100, "thousand": 1000, "million": 1000000, "billion": 1000000000,
}

// ordinal words map to their cardinal form (and the kind of word it is).
var ordinalWords = map[string]string{
	"first": "one", "second": "two", "third": "three", "fourth": "four",
	"fifth": "five", "sixth": "six", "seventh": "seven", "eighth": "eight",
	"ninth": "nine", "tenth": "ten", "eleventh": "eleven", "twelfth": "twelve",
	"thirteenth": "thirteen", "fourteenth": "fourteen", "fifteenth": "fifteen",
	"sixteenth": "sixteen", "seventeenth": "seventeen", "eighteenth": "eighteen",
	"nineteenth": "nineteen", "twentieth": "twenty", "thirtieth": "thirty",
	"fortieth": "forty", "fiftieth": "fifty", "sixtieth": "sixty",
	"seventieth": "seventy", "eightieth": "eighty", "ninetieth": "ninety",
	"hundredth": "hundred", "thousandth": "thousand", "millionth": "million",
	"billionth": "billion",
}

const maxNumber = 999_999_999_999

// ordSuffix is the English ordinal suffix of n.
func ordSuffix(n int64) string {
	if m := n % 100; m >= 11 && m <= 13 {
		return "th"
	}
	switch n % 10 {
	case 1:
		return "st"
	case 2:
		return "nd"
	case 3:
		return "rd"
	}
	return "th"
}

// mergeNumbers replaces each run of number words in toks by one token whose
// text is the digits ("twenty one" is "21", "twenty first" is "21st"). The
// merged token spans the source range of the words. Digit tokens are left
// alone, so "2nd" already has the canonical form.
func mergeNumbers(toks []Token) []Token {
	out := make([]Token, 0, len(toks))
	for i := 0; i < len(toks); {
		val, ord, n := parseNumberRun(toks[i:])
		if n == 0 {
			out = append(out, toks[i])
			i++
			continue
		}
		text := strconv.FormatInt(val, 10)
		if ord {
			text += ordSuffix(val)
		}
		out = append(out, Token{Text: text, Start: toks[i].Start, End: toks[i+n-1].End})
		i += n
	}
	return out
}

// parseNumberRun parses the longest number-word phrase at the start of toks.
// It returns the value, whether it ended in an ordinal word, and the number of
// tokens used (0 when toks does not start with a number word).
func parseNumberRun(toks []Token) (val int64, ordinal bool, used int) {
	var total, cur int64
	prevScale := false
	for j, t := range toks {
		w := t.Text
		isOrd := false
		if c, ok := ordinalWords[w]; ok {
			w, isOrd = c, true
		}
		if w == "and" && j > 0 && prevScale && j+1 < len(toks) && isNumberWord(toks[j+1].Text) {
			// part of the number only if the next word is; used is set there
			prevScale = false
			continue
		}
		if u, ok := units[w]; ok {
			if l := cur % 100; (l != 0 && (l < 20 || l%10 != 0)) || (u == 0 && j > 0) {
				break
			}
			cur += u
		} else if tv, ok := tens[w]; ok {
			if cur%100 != 0 {
				break
			}
			cur += tv
		} else if s, ok := scales[w]; ok {
			if s == 100 {
				switch {
				case cur == 0 && total == 0:
					cur = 100
				case cur > 0 && cur < 100:
					cur *= 100
				default:
					return finish(total+cur, ordinal, used)
				}
			} else {
				if cur == 0 && total == 0 {
					cur = 1
				}
				if cur == 0 {
					break
				}
				total += cur * s
				cur = 0
			}
			prevScale = true
			if total+cur > maxNumber {
				return finish(0, false, 0)
			}
			used = j + 1
			ordinal = isOrd
			if isOrd {
				return finish(total+cur, true, used)
			}
			continue
		} else {
			break
		}
		prevScale = false
		used = j + 1
		ordinal = isOrd
		if isOrd {
			return finish(total+cur, true, used)
		}
	}
	return finish(total+cur, ordinal, used)
}

func finish(v int64, ord bool, used int) (int64, bool, int) {
	if used == 0 {
		return 0, false, 0
	}
	return v, ord, used
}

func isNumberWord(w string) bool {
	if _, ok := ordinalWords[w]; ok {
		return true
	}
	if _, ok := units[w]; ok {
		return true
	}
	if _, ok := tens[w]; ok {
		return true
	}
	_, ok := scales[w]
	return ok
}

// ParseNumber reads a cardinal given as digits or words ("21", "twenty one").
func ParseNumber(s string) (int, bool) {
	t := mergeNumbers(Tokenize(s))
	if len(t) != 1 {
		return 0, false
	}
	n, err := strconv.Atoi(t[0].Text)
	return n, err == nil
}

// ParseOrdinal reads an ordinal given as words or digits ("second", "2nd",
// "twenty first", "21st") and returns its position, 1-based. It is what "the
// second one" needs.
func ParseOrdinal(s string) (int, bool) {
	t := mergeNumbers(Tokenize(s))
	if len(t) != 1 {
		return 0, false
	}
	w := t[0].Text
	for _, suf := range []string{"st", "nd", "rd", "th"} {
		if d, ok := strings.CutSuffix(w, suf); ok && d != "" {
			n, err := strconv.Atoi(d)
			if err != nil || n < 1 || w[len(w)-2:] != ordSuffix(int64(n)) {
				return 0, false
			}
			return n, true
		}
	}
	return 0, false
}
