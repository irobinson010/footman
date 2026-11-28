package platform

import "unicode/utf8"

// Offset helpers for backends. Accessibility offsets are runes (code points);
// UI Automation and macOS count UTF-16 units, and a Go string is UTF-8. A
// backend that must convert reads the text once and uses these.
//
// Every function returns false when the offset is out of range, or (for
// UTF16ToRune) falls inside a surrogate pair. Callers turn false into
// ErrRange.

// RuneToByte converts a rune offset in s to a byte offset. n may equal the
// rune count of s (the end).
func RuneToByte(s string, n int) (int, bool) {
	if n < 0 {
		return 0, false
	}
	b := 0
	for i := 0; i < n; i++ {
		if b >= len(s) {
			return 0, false
		}
		_, w := utf8.DecodeRuneInString(s[b:])
		b += w
	}
	return b, true
}

// ByteToRune converts a byte offset in s, which must be on a rune boundary,
// to a rune offset.
func ByteToRune(s string, b int) (int, bool) {
	if b < 0 || b > len(s) || (b < len(s) && !utf8.RuneStart(s[b])) {
		return 0, false
	}
	return utf8.RuneCountInString(s[:b]), true
}

// RuneToUTF16 converts a rune offset in s to a UTF-16 unit offset: a rune
// above U+FFFF counts as two units.
func RuneToUTF16(s string, n int) (int, bool) {
	if n < 0 {
		return 0, false
	}
	units, i := 0, 0
	for _, r := range s {
		if i == n {
			return units, true
		}
		units++
		if r > 0xFFFF {
			units++
		}
		i++
	}
	if i == n {
		return units, true
	}
	return 0, false
}

// UTF16ToRune converts a UTF-16 unit offset in s to a rune offset. It returns
// false for an offset inside a surrogate pair.
func UTF16ToRune(s string, units int) (int, bool) {
	if units < 0 {
		return 0, false
	}
	u, i := 0, 0
	for _, r := range s {
		if u == units {
			return i, true
		}
		if u > units {
			break
		}
		u++
		if r > 0xFFFF {
			u++
		}
		i++
	}
	if u == units {
		return i, true
	}
	return 0, false
}

// SliceRunes returns the text of s in the rune range r.
func SliceRunes(s string, r TextRange) (string, bool) {
	if r.Start < 0 || r.End < r.Start {
		return "", false
	}
	a, ok := RuneToByte(s, r.Start)
	if !ok {
		return "", false
	}
	b, ok := RuneToByte(s[a:], r.End-r.Start)
	if !ok {
		return "", false
	}
	return s[a : a+b], true
}
