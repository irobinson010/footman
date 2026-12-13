package handsfree

import (
	"slices"
	"strings"
)

// ChordClass is what a key chord can cause, beyond pressing a key (ADR-0046
// section 5). The permission gate weighs the AI's ui_press by it.
type ChordClass int

// The chord classes, from harmless to most risky.
const (
	// ChordPlain is any chord with no special effect.
	ChordPlain ChordClass = iota
	// ChordRun opens a run dialog (Super+R, Alt+F2), which starts any program.
	ChordRun
	// ChordClose closes a window, tab or app (Alt+F4, Ctrl+W, Ctrl+Q).
	ChordClose
	// ChordSend sends what is being written (Ctrl+Enter, Ctrl+Shift+Enter,
	// Alt+S).
	ChordSend
)

// ClassifyChord classifies combo (as in Step.Combo) by the chord alone. A
// plain Enter is ChordPlain here: whether it sends depends on the focused
// field, see ComposeConfig.
func ClassifyChord(combo string) ChordClass {
	mods, key := splitCombo(combo)
	have := map[string]bool{}
	for _, m := range mods {
		have[m] = true
	}
	only := func(want ...string) bool { // exactly these modifiers
		return len(have) == len(want) && !slices.ContainsFunc(want, func(m string) bool { return !have[m] })
	}
	switch strings.ToUpper(key) {
	case "ENTER":
		// Any chord with Ctrl sends, whatever else is held (Ctrl+Alt+Enter).
		if have["Ctrl"] {
			return ChordSend
		}
	case "S":
		if only("Alt") {
			return ChordSend
		}
	case "F4":
		if only("Alt") || only("Ctrl") { // Ctrl+F4 closes a document tab
			return ChordClose
		}
	case "W":
		if only("Ctrl") || only("Ctrl", "Shift") {
			return ChordClose
		}
	case "Q":
		if only("Ctrl") || only("Ctrl", "Shift") {
			return ChordClose
		}
	case "R":
		if only("Super") {
			return ChordRun
		}
	case "F2", "SPACE": // Alt+F2, and Alt+Space (KRunner)
		if only("Alt") {
			return ChordRun
		}
	case "T":
		if only("Ctrl", "Alt") { // opens a terminal
			return ChordRun
		}
	}
	return ChordPlain
}

// Classify is the highest class of any chord in s: send, then close, then
// run, then plain.
func (s Sequence) Classify() ChordClass {
	out := ChordPlain
	for _, st := range s {
		if c := ClassifyChord(st.Combo); c > out {
			out = c
		}
	}
	return out
}

// ComposeConfig says which apps and windows have a compose field, where a
// plain Enter sends (a chat or mail message).
type ComposeConfig struct {
	// Apps are lower-case fragments of an app identifier or window name that
	// mark a chat or mail client. Nil means DefaultComposeApps; an empty,
	// non-nil list means none.
	Apps []string
}

// DefaultComposeApps are the chat and mail clients where Enter in the message
// field sends. A web mail or chat page is in a browser, so its window name
// (the page title) is matched too.
var DefaultComposeApps = []string{
	"thunderbird", "evolution", "geary", "kmail", "slack", "discord", "telegram", "signal",
	"element", "whatsapp", "teams", "gmail", "outlook", "messenger",
}

// Compose reports whether a plain Enter in a field of role in the app and
// window sends a message: the field takes text, and the app or window is a
// known chat or mail client.
func (c ComposeConfig) Compose(app, window, role string) bool {
	switch strings.ToLower(role) {
	case "textfield", "textarea":
	default:
		return false
	}
	apps := c.Apps
	if apps == nil {
		apps = DefaultComposeApps
	}
	app, window = strings.ToLower(app), strings.ToLower(window)
	return slices.ContainsFunc(apps, func(a string) bool {
		a = strings.ToLower(strings.TrimSpace(a))
		return a != "" && (strings.Contains(app, a) || strings.Contains(window, a))
	})
}

// MovesFocus reports whether a chord before the last step may move focus to
// another window or field (Alt+Tab, a Super chord, Tab), so that a later Enter
// lands somewhere the focus check made at the start did not see.
func (s Sequence) MovesFocus() bool {
	for i, st := range s {
		if i == len(s)-1 {
			break
		}
		mods, key := splitCombo(st.Combo)
		if key == "Tab" || slices.Contains(mods, "Alt") || slices.Contains(mods, "Super") {
			return true
		}
	}
	return false
}

// HasPlainEnter reports whether any chord is Enter with no modifier.
func (s Sequence) HasPlainEnter() bool {
	for _, st := range s {
		if st.Combo == "Enter" {
			return true
		}
	}
	return false
}
