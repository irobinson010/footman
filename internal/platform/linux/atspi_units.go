//go:build linux

package linux

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/platform"
)

// What unit AT-SPI offsets are in.
//
// The Text interface says "characters", and GTK (ATK counts UTF-8
// characters) and Chromium (it converts its internal UTF-16 to code points
// for ATK) follow it. Qt's AT-SPI bridge passes QAccessibleTextInterface
// offsets straight through, and those are QString indexes: UTF-16 units. The
// two differ only for text with characters above U+FFFF (emoji, some CJK),
// and a combining mark is its own code point and its own UTF-16 unit in both,
// so marks never cause a disagreement.
//
// The backend does not trust a table. For each application it works out the
// unit from the data: Text.CharacterCount against the text that GetText
// returns. If the text holds an astral character, the count equals either the
// rune count (code points) or the UTF-16 length, never both, and that settles
// it for the whole application. Until it has settled, a toolkit hint seeds the
// guess (Qt: UTF-16, the rest: code points). Text without astral characters
// converts as the identity whichever unit applies. The live check (#129)
// confirms the hints in Kate, Konsole and Brave.

type textUnit int

const (
	unitUnknown textUnit = iota
	unitRunes
	unitUTF16
)

func (u textUnit) String() string {
	switch u {
	case unitRunes:
		return "code points"
	case unitUTF16:
		return "UTF-16 units"
	}
	return "unknown"
}

// unitHint is the seed for a toolkit name (Application.ToolkitName).
func unitHint(toolkit string) textUnit {
	t := strings.ToLower(toolkit)
	switch {
	case strings.Contains(t, "qt"):
		return unitUTF16
	case t == "":
		return unitUnknown
	}
	return unitRunes
}

// utf16Len is the length of s in UTF-16 units.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// detectUnit works out the unit from the application's own count n (from
// CharacterCount) and the full text. It returns unitUnknown when the text has
// no astral characters (both units agree) or the numbers match neither.
func detectUnit(n int, text string) textUnit {
	r, u := utf8.RuneCountInString(text), utf16Len(text)
	if r == u {
		return unitUnknown
	}
	switch n {
	case r:
		return unitRunes
	case u:
		return unitUTF16
	}
	return unitUnknown
}

// unitCache remembers the settled unit per application (bus name).
type unitCache struct {
	mu sync.Mutex
	m  map[string]textUnit
}

func (c *unitCache) get(bus string) textUnit {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[bus]
}

func (c *unitCache) set(bus string, u textUnit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]textUnit{}
	}
	c.m[bus] = u
}

func (c *unitCache) forget(bus string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, bus)
}

// textView converts between rune offsets and an application's own offsets for
// one element's text, as it stood when read. text is "" with identity set
// when the unit is code points (no conversion needs the text).
type textView struct {
	identity bool
	n        int    // length in application units
	text     string // the full text, when not identity
}

// runes is the length in runes.
func (v textView) runes() int {
	if v.identity {
		return v.n
	}
	return utf8.RuneCountInString(v.text)
}

// toApp converts a rune offset to the application's unit; false when out of
// range.
func (v textView) toApp(off int) (int, bool) {
	if off < 0 {
		return 0, false
	}
	if v.identity {
		return off, off <= v.n
	}
	return platform.RuneToUTF16(v.text, off)
}

// fromApp converts an application offset to a rune offset; false when out of
// range or inside a surrogate pair.
func (v textView) fromApp(off int) (int, bool) {
	if off < 0 {
		return 0, false
	}
	if v.identity {
		return off, off <= v.n
	}
	return platform.UTF16ToRune(v.text, off)
}

// appLen converts a rune length of text to the application's unit, for the
// "length" argument of InsertText.
func (v textView) appLen(s string) int {
	if v.identity {
		return utf8.RuneCountInString(s)
	}
	return utf16Len(s)
}

func (v textView) rangeToApp(r platform.TextRange) (int, int, error) {
	if r.Start < 0 || r.End < r.Start {
		return 0, 0, fmt.Errorf("range %d-%d: %w", r.Start, r.End, platform.ErrRange)
	}
	s, ok1 := v.toApp(r.Start)
	e, ok2 := v.toApp(r.End)
	if !ok1 || !ok2 {
		return 0, 0, fmt.Errorf("range %d-%d of %d runes: %w", r.Start, r.End, v.runes(), platform.ErrRange)
	}
	return s, e, nil
}
