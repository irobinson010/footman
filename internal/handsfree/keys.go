// Package handsfree holds the pure logic of the hands-free layer
// (ADR-0046): what a spoken command means, with no desktop, audio or AI in
// it.
package handsfree

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/textedit"
)

// Limits on one spoken press, so a misheard number cannot hammer a key.
const (
	// MaxRepeat is the most times one chord may be repeated ("press down
	// fifty times").
	MaxRepeat = 50
	// MaxSteps is the most chords in one "then" sequence.
	MaxSteps = 10
	// MaxPresses is the most key presses in one command, counting repeats.
	MaxPresses = 100
)

// ErrNotPress means the text does not start with "press" or "hit", so it is
// not a key command at all.
var ErrNotPress = errors.New("not a press command")

// Step is one chord, pressed Count times.
type Step struct {
	// Combo is the chord as platform.InputKeys.Key takes it: modifiers
	// first in the order Ctrl, Shift, Alt, Super, then the key, joined by
	// "+", such as "Ctrl+Shift+T" or "PageDown".
	Combo string
	// Count is how many times to press it (at least 1).
	Count int
}

// Sequence is the chords of one command, pressed in order.
type Sequence []Step

// Combos returns the chords with repeats expanded, in the order to press.
func (s Sequence) Combos() []string {
	var out []string
	for _, st := range s {
		for range st.Count {
			out = append(out, st.Combo)
		}
	}
	return out
}

// Presses is how many key presses the sequence makes.
func (s Sequence) Presses() int {
	n := 0
	for _, st := range s {
		n += st.Count
	}
	return n
}

// HasEnter reports whether any chord presses the Enter key.
func (s Sequence) HasEnter() bool {
	for _, st := range s {
		if _, key := splitCombo(st.Combo); key == "Enter" {
			return true
		}
	}
	return false
}

// Spoken is the sequence in words, for the reply: "Control Shift T, then
// Escape".
func (s Sequence) Spoken() string {
	parts := make([]string, len(s))
	for i, st := range s {
		parts[i] = spokenCombo(st.Combo)
		switch st.Count {
		case 1:
		case 2:
			parts[i] += " twice"
		default:
			parts[i] += fmt.Sprintf(" %d times", st.Count)
		}
	}
	return strings.Join(parts, ", then ")
}

// ParseError says why the words after "press" are not a key command.
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &ParseError{Msg: fmt.Sprintf(format, a...)} }

// pressVerbs start a key command. Only these: an ordinary question must never
// be taken for one.
var pressVerbs = map[string]bool{"press": true, "hit": true}

// ParseCommand reads a whole spoken command such as "press control shift T
// then escape". It returns ErrNotPress when the text does not start with
// "press" or "hit" (after "please"), and a *ParseError when it does but the
// rest is not keys ("press the Save button").
func ParseCommand(text string) (Sequence, error) {
	w := words(text)
	for len(w) > 0 && w[0] == "please" {
		w = w[1:]
	}
	if len(w) < 2 || !pressVerbs[w[0]] {
		return nil, ErrNotPress
	}
	return ParseWords(w[1:])
}

// Parse reads the words after "press", as spoken or as speech-to-text wrote
// them.
func Parse(keys string) (Sequence, error) {
	return ParseWords(words(keys))
}

// words splits text into lower-case words, treating "-" and "+" as spaces
// ("alt-tab", "control+t").
func words(text string) []string {
	return dictation.NormWords(strings.NewReplacer("-", " ", "+", " ").Replace(text))
}

// ParseWords is Parse for words already normalized (lower case, no
// punctuation).
func ParseWords(w []string) (Sequence, error) {
	var seq Sequence
	for _, seg := range splitSteps(w) {
		st, err := parseStep(seg)
		if err != nil {
			return nil, err
		}
		seq = append(seq, st)
	}
	switch {
	case len(seq) == 0:
		return nil, fail("press what?")
	case len(seq) > MaxSteps:
		return nil, fail("that is more than %d keys in one go", MaxSteps)
	case seq.Presses() > MaxPresses:
		return nil, fail("that is more than %d key presses in one go", MaxPresses)
	}
	return seq, nil
}

// separators split a sequence into chords.
var separators = [][]string{{"and", "then"}, {"after", "that"}, {"followed", "by"}, {"then"}, {"and"}}

// splitSteps cuts words into one slice per chord, dropping empty ones.
func splitSteps(w []string) [][]string {
	var out [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
			cur = nil
		}
	}
outer:
	for i := 0; i < len(w); {
		for _, sep := range separators {
			if dictation.HasPrefixWords(w[i:], sep) {
				if len(sep) == 1 && sep[0] == "and" && onlyModifiers(cur) {
					i++ // "control and shift T": the "and" joins modifiers
					continue outer
				}
				flush()
				i += len(sep)
				continue outer
			}
		}
		cur = append(cur, w[i])
		i++
	}
	flush()
	return out
}

func onlyModifiers(w []string) bool {
	for _, x := range w {
		if _, ok := modifiers[x]; !ok {
			return false
		}
	}
	return len(w) > 0
}

// modifiers maps what people say for a modifier to its canonical name.
var modifiers = map[string]string{
	"control": "Ctrl", "ctrl": "Ctrl", "ctl": "Ctrl",
	"shift": "Shift",
	"alt":   "Alt", "alternate": "Alt", "option": "Alt",
	"super": "Super", "windows": "Super", "window": "Super", "win": "Super", "meta": "Super", "command": "Super", "cmd": "Super", "logo": "Super",
}

// modOrder is the order modifiers are written in.
var modOrder = []string{"Ctrl", "Shift", "Alt", "Super"}

// glue words are dropped inside a chord: "the", "key", and the "plus" of
// "control plus T".
var glue = map[string]bool{"the": true, "key": true, "keys": true, "plus": true}

// repeatWords are counts said as one word.
var repeatWords = map[string]int{"once": 1, "twice": 2, "thrice": 3}

// parseStep reads one chord: modifiers, a key, and an optional repeat.
func parseStep(w []string) (Step, error) {
	var words []string
	for _, x := range w {
		if !glue[x] {
			words = append(words, x)
		}
	}
	count := 1
	if n := len(words); n > 0 {
		last := words[n-1]
		switch {
		case repeatWords[last] > 0:
			count, words = repeatWords[last], words[:n-1]
		case last == "times" || last == "time":
			c, used := trailingNumber(words[:n-1])
			if used == 0 {
				return Step{}, fail("I did not catch how many times")
			}
			count, words = c, words[:n-1-used]
		}
	}
	if count < 1 {
		return Step{}, fail("I can't press a key zero times")
	}
	if count > MaxRepeat {
		return Step{}, fail("I won't press a key more than %d times", MaxRepeat)
	}
	mods := map[string]bool{}
	for len(words) > 0 {
		m, ok := modifiers[words[0]]
		if !ok {
			break
		}
		mods[m] = true
		words = words[1:]
	}
	if len(words) == 0 {
		if len(mods) > 0 {
			return Step{}, fail("press %s with which key?", strings.ToLower(joinMods(mods)))
		}
		return Step{}, fail("press what?")
	}
	key, ok := resolveKey(words)
	if !ok {
		return Step{}, fail("I don't know the key %q", strings.Join(words, " "))
	}
	parts := make([]string, 0, len(mods)+1)
	for _, m := range modOrder {
		if mods[m] {
			parts = append(parts, m)
		}
	}
	return Step{Combo: strings.Join(append(parts, key), "+"), Count: count}, nil
}

func joinMods(mods map[string]bool) string {
	var out []string
	for _, m := range modOrder {
		if mods[m] {
			out = append(out, m)
		}
	}
	return strings.Join(out, " ")
}

// trailingNumber reads the longest number, in digits or words, at the end of
// w, and returns it and how many words it used.
func trailingNumber(w []string) (n, used int) {
	for k := min(len(w), 3); k >= 1; k-- {
		if v, ok := textedit.ParseNumber(strings.Join(w[len(w)-k:], " ")); ok {
			return v, k
		}
	}
	return 0, 0
}

// keyNames maps spoken key names (several words joined by a space) to
// platform.InputKeys names.
var keyNames = map[string]string{
	"enter": "Enter", "return": "Enter", "carriage return": "Enter",
	"escape": "Escape", "esc": "Escape", "escape key": "Escape",
	"tab":   "Tab",
	"space": "Space", "spacebar": "Space", "space bar": "Space",
	"backspace": "Backspace", "back space": "Backspace",
	"delete": "Delete", "del": "Delete",
	"home": "Home", "end": "End",
	"page up": "PageUp", "pageup": "PageUp", "page down": "PageDown", "pagedown": "PageDown",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"up arrow": "Up", "down arrow": "Down", "left arrow": "Left", "right arrow": "Right",
	"arrow up": "Up", "arrow down": "Down", "arrow left": "Left", "arrow right": "Right",
	"minus": "Minus", "dash": "Minus", "hyphen": "Minus",
	"equals": "Equal", "equal": "Equal", "equal sign": "Equal",
	"comma": "Comma", "period": "Period", "dot": "Period", "full stop": "Period",
	"slash": "Slash", "forward slash": "Slash",
	"backslash": "Backslash", "back slash": "Backslash",
	"semicolon": "Semicolon", "semi colon": "Semicolon",
	"apostrophe": "Apostrophe", "quote": "Apostrophe",
	"grave": "Grave", "backtick": "Grave", "back tick": "Grave",
	"open bracket": "BracketLeft", "left bracket": "BracketLeft",
	"close bracket": "BracketRight", "right bracket": "BracketRight",
}

// letterSounds are how speech-to-text writes a spoken letter.
var letterSounds = map[string]string{
	"ay": "a", "bee": "b", "be": "b", "see": "c", "sea": "c", "dee": "d", "gee": "g", "aitch": "h",
	"eye": "i", "jay": "j", "kay": "k", "el": "l", "em": "m", "en": "n", "pea": "p", "pee": "p",
	"queue": "q", "cue": "q", "are": "r", "ess": "s", "tee": "t", "tea": "t", "you": "u", "vee": "v",
	"double you": "w", "ex": "x", "why": "y", "zee": "z", "zed": "z",
}

// digitWords are spoken digits.
var digitWords = map[string]string{
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4",
	"five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
}

// resolveKey names the key spoken as w (the words left after the modifiers).
func resolveKey(w []string) (string, bool) {
	s := strings.Join(w, " ")
	if k, ok := keyNames[s]; ok {
		return k, true
	}
	// Function keys: "f5", "f five", "function five", "eff 5".
	if len(w) == 1 {
		if rest, ok := strings.CutPrefix(w[0], "f"); ok && rest != "" {
			if n, err := strconv.Atoi(rest); err == nil {
				return fkey(n)
			}
		}
	}
	if len(w) == 2 && (w[0] == "f" || w[0] == "eff" || w[0] == "ef" || w[0] == "function") {
		if n, ok := textedit.ParseNumber(w[1]); ok {
			return fkey(n)
		}
		return "", false
	}
	if len(w) == 1 || s == "double you" {
		if l, ok := letterSounds[s]; ok {
			return strings.ToUpper(l), true
		}
	}
	if len(w) != 1 {
		return "", false
	}
	if r := []rune(w[0]); len(r) == 1 {
		switch {
		case r[0] >= 'a' && r[0] <= 'z':
			return strings.ToUpper(w[0]), true
		case r[0] >= '0' && r[0] <= '9':
			return w[0], true
		}
	}
	if d, ok := digitWords[w[0]]; ok {
		return d, true
	}
	return "", false
}

func fkey(n int) (string, bool) {
	if n < 1 || n > 12 {
		return "", false
	}
	return "F" + strconv.Itoa(n), true
}

// splitCombo cuts "Ctrl+Shift+T" into its modifiers and key.
func splitCombo(combo string) (mods []string, key string) {
	parts := strings.Split(combo, "+")
	return parts[:len(parts)-1], parts[len(parts)-1]
}

var spokenKeys = map[string]string{
	"PageUp": "page up", "PageDown": "page down", "BracketLeft": "open bracket", "BracketRight": "close bracket",
}

func spokenCombo(combo string) string {
	mods, key := splitCombo(combo)
	parts := make([]string, 0, len(mods)+1)
	for _, m := range mods {
		if m == "Ctrl" {
			m = "Control"
		}
		parts = append(parts, m)
	}
	if k, ok := spokenKeys[key]; ok {
		key = k
	}
	return strings.Join(append(parts, key), " ")
}
