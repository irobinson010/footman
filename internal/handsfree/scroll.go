package handsfree

import (
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
)

// Spoken scrolling and page movement (ADR-0066, ADR-0046 section 5): "scroll
// down", "scroll up a bit", "scroll to the top", "page down", "next field",
// "keep scrolling". This file is the grammar; scroll_engine.go runs a command.

// ScrollDir is where a scroll command goes.
type ScrollDir int

// The directions.
const (
	ScrollDown ScrollDir = iota + 1
	ScrollUp
	ScrollTop
	ScrollBottom
	ScrollPageDown
	ScrollPageUp
	ScrollNextField
	ScrollPrevField
)

// ScrollAmount is how far a relative scroll goes.
type ScrollAmount int

// The amounts: "a bit", the default, "a lot".
const (
	AmountNormal ScrollAmount = iota
	AmountLittle
	AmountLot
)

// ScrollCommand is one parsed scroll command.
type ScrollCommand struct {
	Dir    ScrollDir
	Amount ScrollAmount
	// Keep says to go on until "stop" ("keep scrolling"). Only ScrollDown
	// and ScrollUp keep going.
	Keep bool
}

// Keepable reports whether the command can be repeated until "stop".
func (c ScrollCommand) Keepable() bool { return c.Dir == ScrollDown || c.Dir == ScrollUp }

// scrollWords are the only words a scroll phrase may hold, so "scroll through
// the news and tell me" is left to the AI.
var scrollWords = map[string]bool{
	"scroll": true, "to": true, "a": true, "the": true, "this": true, "that": true, "it": true,
	"bit": true, "little": true, "slightly": true, "touch": true, "tiny": true, "lot": true, "far": true,
	"long": true, "way": true, "all": true, "very": true, "just": true, "more": true, "again": true,
	"of": true, "page": true, "screen": true, "window": true, "list": true, "view": true, "pane": true,
	"document": true, "one": true, "back": true, "down": true, "up": true, "further": true, "farther": true,
	"top": true, "bottom": true, "end": true, "beginning": true, "start": true,
	"full": true,
}

func hasWord(w []string, x string) bool { return slices.Contains(w, x) }

// trimPlease drops "please" at either end.
func trimPlease(w []string) []string {
	for len(w) > 0 && w[0] == "please" {
		w = w[1:]
	}
	for len(w) > 0 && w[len(w)-1] == "please" {
		w = w[:len(w)-1]
	}
	return w
}

// ParseScroll reads a scroll command. It returns false for anything that is
// not wholly a scroll phrase, so it falls through to the next rule or the AI.
func ParseScroll(text string) (ScrollCommand, bool) {
	w := trimPlease(dictation.NormWords(text))
	if len(w) == 0 {
		return ScrollCommand{}, false
	}
	if c, ok := parseFixedScroll(w); ok {
		return c, true
	}
	if c, ok := parseKeepScroll(w); ok {
		return c, true
	}
	// "go down a page", "move up a page"
	if len(w) > 1 && (w[0] == "go" || w[0] == "move") && (w[1] == "down" || w[1] == "up") {
		w = append([]string{"scroll"}, w[1:]...)
	}
	if w[0] != "scroll" {
		return ScrollCommand{}, false
	}
	for _, x := range w {
		if !scrollWords[x] {
			return ScrollCommand{}, false
		}
	}
	down, up := hasWord(w, "down"), hasWord(w, "up")
	top := hasWord(w, "top") || hasWord(w, "beginning") || hasWord(w, "start")
	bottom := hasWord(w, "bottom") || hasWord(w, "end")
	if (down && up) || (top && bottom) {
		return ScrollCommand{}, false
	}
	switch {
	case top:
		return ScrollCommand{Dir: ScrollTop}, true
	case bottom:
		return ScrollCommand{Dir: ScrollBottom}, true
	case !down && !up:
		return ScrollCommand{}, false
	}
	// "all the way down" is the end, as long as it says so.
	if hasWord(w, "all") && hasWord(w, "way") {
		if down {
			return ScrollCommand{Dir: ScrollBottom}, true
		}
		return ScrollCommand{Dir: ScrollTop}, true
	}
	c := ScrollCommand{Dir: ScrollDown}
	if up {
		c.Dir = ScrollUp
	}
	// A whole page: "a page", "one page", "a screen", "a full page".
	for i, x := range w {
		if (x == "page" || x == "screen") && i > 0 && slices.Contains([]string{"a", "one", "full"}, w[i-1]) {
			c.Dir += ScrollPageDown - ScrollDown
			return c, true
		}
	}
	switch {
	case hasWord(w, "bit") || hasWord(w, "little") || hasWord(w, "slightly") || hasWord(w, "touch") || hasWord(w, "tiny"):
		c.Amount = AmountLittle
	case hasWord(w, "lot") || hasWord(w, "far") || hasWord(w, "long") || hasWord(w, "farther") || hasWord(w, "further"):
		c.Amount = AmountLot
	}
	return c, true
}

// parseFixedScroll reads the phrases that are not "scroll ...": page down,
// next field.
func parseFixedScroll(w []string) (ScrollCommand, bool) {
	if len(w) > 1 && (w[0] == "go" || w[0] == "move" || w[0] == "jump" || w[0] == "tab") {
		w = w[1:]
		if len(w) > 1 && w[0] == "to" {
			w = w[1:]
		}
	}
	if len(w) > 1 && w[0] == "the" {
		w = w[1:]
	}
	switch strings.Join(w, " ") {
	case "page down", "pagedown":
		return ScrollCommand{Dir: ScrollPageDown}, true
	case "page up", "pageup":
		return ScrollCommand{Dir: ScrollPageUp}, true
	case "next field", "next input", "next box":
		return ScrollCommand{Dir: ScrollNextField}, true
	case "previous field", "previous input", "previous box":
		return ScrollCommand{Dir: ScrollPrevField}, true
	}
	return ScrollCommand{}, false
}

// parseKeepScroll reads "keep scrolling [down|up]", "start scrolling down",
// "continue scrolling", "scroll continuously".
func parseKeepScroll(w []string) (ScrollCommand, bool) {
	switch w[0] {
	case "keep", "continue", "start", "begin":
		w = w[1:]
		if len(w) == 0 || (w[0] != "scrolling" && w[0] != "autoscroll") {
			return ScrollCommand{}, false
		}
		w = w[1:]
	case "scroll":
		// Only the adverbs: "scroll down" is a plain scroll.
		if len(w) != 2 || (w[1] != "continuously" && w[1] != "smoothly" && w[1] != "automatically") {
			return ScrollCommand{}, false
		}
		w = nil
	case "autoscroll":
		w = w[1:]
	default:
		return ScrollCommand{}, false
	}
	c := ScrollCommand{Dir: ScrollDown, Keep: true}
	switch strings.Join(w, " ") {
	case "", "down", "slowly", "down slowly":
	case "up", "back up", "up slowly":
		c.Dir = ScrollUp
	default:
		return ScrollCommand{}, false
	}
	return c, true
}

// ParseScrollStop reports whether text ends a keep-scrolling run. bare is true
// for the words that mean something else when nothing scrolls ("stop" is
// pause for the media rule): the caller takes them only while a run is open.
func ParseScrollStop(text string) (bare, ok bool) {
	w := trimPlease(dictation.NormWords(text))
	switch strings.Join(w, " ") {
	case "stop scrolling", "stop the scrolling", "halt scrolling", "stop scroll":
		return false, true
	case "stop", "stop it", "stop that", "enough", "that's enough", "thats enough", "that will do", "hold it", "whoa":
		return true, true
	}
	return false, false
}
