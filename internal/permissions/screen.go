package permissions

import (
	"strings"
	"unicode"
)

// Limits on screen text that goes to the AI (ADR-0046 section 9.4). Every
// tool that returns screen content must use the helpers below, so the limits
// hold in one place.
const (
	// ScreenContext is how many characters of context a match carries on
	// each side.
	ScreenContext = 80
	// ScreenMaxMatches is the most matches one result lists.
	ScreenMaxMatches = 20
	// ScreenMaxChars is the most characters one result holds.
	ScreenMaxChars = 4000
	// ScreenMaxElements is the most elements (role and name) one result
	// lists.
	ScreenMaxElements = 60
)

// ScreenSnippet returns the match text[start:end] (rune offsets) with at most
// ScreenContext characters of context on each side, on one line and run
// through the secret redaction of the action log (ADR-0038). A word the
// context cuts in half is dropped rather than shown in part, so a secret
// that straddles the edge is never half revealed. Offsets out of range are
// clamped.
func ScreenSnippet(text string, start, end int) string {
	r := []rune(text)
	start = max(0, min(start, len(r)))
	end = max(start, min(end, len(r)))
	lo, hi := max(0, start-ScreenContext), min(len(r), end+ScreenContext)
	// Trim a word cut by the left edge, but never into the match.
	for lo < start && lo > 0 && !unicode.IsSpace(r[lo-1]) && !unicode.IsSpace(r[lo]) {
		lo++
	}
	for hi > end && hi < len(r) && !unicode.IsSpace(r[hi]) && !unicode.IsSpace(r[hi-1]) {
		hi--
	}
	out := Redact(strings.Join(strings.Fields(string(r[lo:hi])), " "))
	if lo > 0 {
		out = "…" + out
	}
	if hi < len(r) {
		out += "…"
	}
	return out
}

// ScreenText redacts s and caps it at ScreenMaxChars characters, for screen
// text that goes to the AI whole (a result's total). It cuts at a word
// boundary where it can.
func ScreenText(s string) string {
	r := []rune(Redact(s))
	if len(r) <= ScreenMaxChars {
		return string(r)
	}
	cut := ScreenMaxChars
	for i := cut; i > cut-40 && i > 0; i-- {
		if unicode.IsSpace(r[i]) {
			cut = i
			break
		}
	}
	return strings.TrimRightFunc(string(r[:cut]), unicode.IsSpace) + "…"
}

// CapMatches keeps the first ScreenMaxMatches matches. The second result is
// how many were dropped, so the tool can say "and 7 more".
func CapMatches[T any](matches []T) ([]T, int) { return capList(matches, ScreenMaxMatches) }

// CapElements keeps the first ScreenMaxElements elements, and says how many
// were dropped.
func CapElements[T any](elements []T) ([]T, int) { return capList(elements, ScreenMaxElements) }

func capList[T any](l []T, n int) ([]T, int) {
	if len(l) <= n {
		return l, 0
	}
	return l[:n], len(l) - n
}

// terminalApps are apps whose content is never returned to the AI through
// the hands-free layer (ADR-0046 section 9.4), matched on the squashed app
// name or id.
var terminalApps = []string{
	"konsole", "gnometerminal", "xterm", "alacritty", "kitty", "wezterm",
	"terminator", "tilix", "xfce4terminal", "yakuake", "ghostty", "foot",
	"urxvt", "rxvt", "lxterminal", "terminology", "cooltermretro", "guake",
	"iterm", "terminalapp", "windowsterminal", "qterminal",
}

// IsTerminal reports whether the app or role is a terminal, whose content is
// never returned to the AI whatever `screen` says. An accessibility
// "terminal" role counts too.
func IsTerminal(app, role string) bool {
	if squash(role) == "terminal" {
		return true
	}
	a := squash(app)
	if a == "" {
		return false
	}
	for _, t := range terminalApps {
		// "foot" is short: match only the whole name, not "footman".
		if t == "foot" {
			if a == t {
				return true
			}
			continue
		}
		if strings.Contains(a, t) {
			return true
		}
	}
	return false
}
