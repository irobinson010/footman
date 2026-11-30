package handsfree

import (
	"slices"
	"sort"
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// The numbered overlay (ADR-0046 section 4, ADR-0068): the grammar of "show
// numbers", "click 7" and "hide numbers", and the platform-neutral layout
// that picks the elements and places the badges. NumbersEngine in
// numbers_engine.go runs it. English only.

// DefaultMaxNumbers is handsfree.max_numbers: the most badges drawn.
const DefaultMaxNumbers = 99

// Badge geometry, in the pixels of Element.Bounds. The overlay draws digits
// in a fixed bitmap font to fit these.
const (
	BadgeHeight = 16
	badgeDigitW = 12
	badgePad    = 6
)

// BadgeWidth is the width of the badge for number n.
func BadgeWidth(n int) int { return badgeDigitW*len(itoa(n)) + badgePad }

func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Numbered is an element and the number it was given.
type Numbered struct {
	N  int
	El platform.Element
}

// Layout is a numbering: the elements chosen, in reading order, and where
// each badge goes.
type Layout struct {
	Items  []Numbered
	Badges []platform.Badge
	// Dropped counts the elements left unnumbered: no bounds, hidden behind
	// an identical one, or over the limit.
	Dropped int
}

// LayoutNumbers numbers up to max of els and places a badge for each. els
// must be in reading order, which is how platform.Accessibility.Actionable
// returns them; the numbers follow it. When there are more than max, those
// nearest the focus rectangle are kept (reading order is then restored), or
// the first max when there is no focus. An element with no bounds cannot be
// shown, and one with exactly the bounds of an earlier element (a button and
// its label) is the same target, so both are left out. Each badge sits at the
// element's top-left corner, or at another corner, or moved down, when that
// would cover another badge.
func LayoutNumbers(els []platform.Element, focus platform.Rect, max int) Layout {
	if max <= 0 {
		max = DefaultMaxNumbers
	}
	var lay Layout
	seen := map[platform.Rect]bool{}
	var cand []platform.Element
	for _, el := range els {
		if el.Bounds.Empty() || seen[el.Bounds] {
			lay.Dropped++
			continue
		}
		seen[el.Bounds] = true
		cand = append(cand, el)
	}
	if len(cand) > max {
		cand = nearest(cand, focus, max)
		lay.Dropped = len(els) - len(cand)
	}
	var placed []platform.Rect
	for i, el := range cand {
		n := i + 1
		box := placeBadge(el.Bounds, n, placed)
		placed = append(placed, box)
		lay.Items = append(lay.Items, Numbered{N: n, El: el})
		lay.Badges = append(lay.Badges, platform.Badge{N: n, Box: box})
	}
	return lay
}

// nearest keeps the max elements whose centres are nearest the focus centre,
// in their original order. With no focus it keeps the first max.
func nearest(els []platform.Element, focus platform.Rect, max int) []platform.Element {
	if focus.Empty() {
		return els[:max]
	}
	idx := make([]int, len(els))
	for i := range idx {
		idx[i] = i
	}
	fx, fy := centre(focus)
	dist := func(r platform.Rect) int {
		x, y := centre(r)
		return (x-fx)*(x-fx) + (y-fy)*(y-fy)
	}
	sort.SliceStable(idx, func(a, b int) bool { return dist(els[idx[a]].Bounds) < dist(els[idx[b]].Bounds) })
	keep := idx[:max]
	slices.Sort(keep)
	out := make([]platform.Element, 0, max)
	for _, i := range keep {
		out = append(out, els[i])
	}
	return out
}

func centre(r platform.Rect) (int, int) { return r.X + r.W/2, r.Y + r.H/2 }

func overlaps(a, b platform.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

// placeBadge picks the badge rectangle for number n on an element: the
// top-left corner, else the top-right, bottom-left, bottom-right and centre,
// else moved down in steps until it is clear; if everything is taken, the
// top-left corner anyway.
func placeBadge(b platform.Rect, n int, placed []platform.Rect) platform.Rect {
	w, h := BadgeWidth(n), BadgeHeight
	at := func(x, y int) platform.Rect { return platform.Rect{X: x, Y: y, W: w, H: h} }
	free := func(r platform.Rect) bool {
		for _, p := range placed {
			if overlaps(r, p) {
				return false
			}
		}
		return true
	}
	right := max(b.X, b.X+b.W-w)
	bottom := max(b.Y, b.Y+b.H-h)
	tries := []platform.Rect{
		at(b.X, b.Y), at(right, b.Y), at(b.X, bottom), at(right, bottom),
		at(max(b.X, b.X+(b.W-w)/2), max(b.Y, b.Y+(b.H-h)/2)),
	}
	for _, r := range tries {
		if free(r) {
			return r
		}
	}
	for step := 1; step <= 6; step++ {
		if r := at(b.X, b.Y+step*h); free(r) {
			return r
		}
	}
	return tries[0]
}

// NumbersKind is what a spoken numbers command does.
type NumbersKind int

// The numbers commands.
const (
	NumbersShow NumbersKind = iota + 1
	NumbersHide
	// NumbersClick clicks badge N.
	NumbersClick
)

// NumbersCommand is a parsed "show numbers", "hide numbers" or "click 7".
type NumbersCommand struct {
	Kind NumbersKind
	N    int
}

var showNumbersPhrases = []string{
	"show numbers", "show the numbers", "show me numbers", "show me the numbers", "show number labels",
	"display numbers", "display the numbers", "numbers on", "turn on numbers", "turn on the numbers",
	"show numbers please", "give me numbers", "number the screen", "number everything",
}

var hideNumbersPhrases = []string{
	"hide numbers", "hide the numbers", "numbers off", "turn off numbers", "turn off the numbers",
	"remove numbers", "remove the numbers", "clear numbers", "clear the numbers", "close numbers",
	"hide number labels", "no numbers", "hide numbers please",
}

var numbersClickVerbs = map[string]bool{"click": true, "press": true, "tap": true, "select": true, "choose": true, "pick": true}

// ParseNumbers reads a numbers command. "show numbers" and "hide numbers"
// always parse; "click 7", "click number seven" and "press 12" always do too,
// but only the caller knows whether numbers are showing (open), when a bare
// "7", "number seven", "cancel" and "no" count as well.
func ParseNumbers(text string, open bool) (NumbersCommand, bool) {
	w := dictation.NormWords(text)
	for len(w) > 0 && w[0] == "please" {
		w = w[1:]
	}
	if len(w) == 0 {
		return NumbersCommand{}, false
	}
	j := strings.Join(w, " ")
	switch {
	case slices.Contains(showNumbersPhrases, j):
		return NumbersCommand{Kind: NumbersShow}, true
	case slices.Contains(hideNumbersPhrases, j):
		return NumbersCommand{Kind: NumbersHide}, true
	}
	if numbersClickVerbs[w[0]] && len(w) > 1 {
		rest := w[1:]
		if rest[0] == "on" || rest[0] == "the" {
			rest = rest[1:]
		}
		if len(rest) > 1 && rest[0] == "number" {
			rest = rest[1:]
		}
		if n, ok := badgeNumber(rest); ok {
			return NumbersCommand{Kind: NumbersClick, N: n}, true
		}
		return NumbersCommand{}, false
	}
	if !open {
		return NumbersCommand{}, false
	}
	if j == "hide" || j == "hide them" || j == "hide it" {
		return NumbersCommand{Kind: NumbersHide}, true
	}
	rest := w
	if len(rest) > 1 && rest[0] == "number" {
		rest = rest[1:]
	}
	if n, ok := badgeNumber(rest); ok {
		return NumbersCommand{Kind: NumbersClick, N: n}, true
	}
	if r, ok := ParseReply(text); ok && (r.Kind == ReplyCancel || r.Kind == ReplyNo) {
		return NumbersCommand{Kind: NumbersHide}, true
	}
	return NumbersCommand{}, false
}

// badgeNumber reads a cardinal from 1 to 999, as digits or words.
func badgeNumber(w []string) (int, bool) {
	if len(w) == 0 || len(w) > 3 {
		return 0, false
	}
	n, ok := textedit.ParseNumber(strings.Join(w, " "))
	if !ok || n < 1 || n > 999 {
		return 0, false
	}
	return n, true
}
