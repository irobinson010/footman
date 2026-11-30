package handsfree

import (
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// The click-by-name grammar (ADR-0046 section 4, ADR-0063): "click Send",
// "press the Save button", "focus the search box", "click the second Reply",
// "open the File menu", "tick Remember me". It parses what was said into a
// ClickCommand; ClickEngine in click_engine.go does it. English only.

// ClickAction is what a ClickCommand does to the element.
type ClickAction string

// Click actions. The values are the `action` argument of the ui_click tool and
// the field the action log keeps.
const (
	ActClick  ClickAction = "click"
	ActFocus  ClickAction = "focus"
	ActOpen   ClickAction = "open"
	ActTick   ClickAction = "tick"
	ActUntick ClickAction = "untick"
)

const (
	// nthLast is Nth for "the last Reply".
	nthLast    = -1
	maxOrdinal = 20
)

// ClickCommand is a parsed "click by name" phrase.
type ClickCommand struct {
	Action ClickAction
	// Name is the spoken name with the role word taken off ("Save" for "the
	// Save button"). It is empty only with a role word and Nth ("click the
	// second button").
	Name string
	// Role is the spoken role word ("button", "menu", "box"), or "".
	Role string
	// Nth is 1-based among the matches in reading order, nthLast for "the
	// last Reply", or 0 when none was said.
	Nth int
}

// roleWords maps the role words that may end a spoken target to the portable
// roles they filter to. Longer phrases come first.
var roleWords = []struct {
	words string
	roles []platform.Role
}{
	{"menu item", []platform.Role{platform.RoleMenuItem}},
	{"check box", []platform.Role{platform.RoleCheckBox}},
	{"checkbox", []platform.Role{platform.RoleCheckBox}},
	{"tick box", []platform.Role{platform.RoleCheckBox}},
	{"radio button", []platform.Role{platform.RoleRadio}},
	{"radio", []platform.Role{platform.RoleRadio}},
	{"combo box", []platform.Role{platform.RoleComboBox}},
	{"drop down", []platform.Role{platform.RoleComboBox}},
	{"dropdown", []platform.Role{platform.RoleComboBox}},
	{"text box", []platform.Role{platform.RoleTextField, platform.RoleTextArea}},
	{"text field", []platform.Role{platform.RoleTextField, platform.RoleTextArea}},
	{"textbox", []platform.Role{platform.RoleTextField, platform.RoleTextArea}},
	{"list item", []platform.Role{platform.RoleListItem}},
	{"button", []platform.Role{platform.RoleButton}},
	{"link", []platform.Role{platform.RoleLink}},
	{"tab", []platform.Role{platform.RoleTab}},
	{"menu", []platform.Role{platform.RoleMenu, platform.RoleMenuItem}},
	{"item", []platform.Role{platform.RoleMenuItem, platform.RoleListItem}},
	{"box", []platform.Role{platform.RoleTextField, platform.RoleTextArea, platform.RoleComboBox}},
	{"field", []platform.Role{platform.RoleTextField, platform.RoleTextArea}},
	{"input", []platform.Role{platform.RoleTextField, platform.RoleTextArea}},
}

// splitRole takes a trailing role word off w, leaving at least one word.
func splitRole(w []string) (rest []string, role string, roles []platform.Role) {
	for _, rw := range roleWords {
		rwords := strings.Fields(rw.words)
		if len(w) > len(rwords) && slices.Equal(w[len(w)-len(rwords):], rwords) {
			return w[:len(w)-len(rwords)], rw.words, rw.roles
		}
	}
	return w, "", nil
}

// rolesOf returns the portable roles a spoken role word filters to.
func rolesOf(role string) []platform.Role {
	for _, rw := range roleWords {
		if rw.words == role {
			return rw.roles
		}
	}
	return nil
}

// clickVerbs are the verbs of a plain click. "choose", "open", "focus" and
// "check" need a role word, so they stay ordinary words elsewhere ("open
// Firefox", "check the weather").
var clickVerbs = map[string]bool{"click": true, "tap": true, "press": true}

// chatterWords mark a phrase that is ordinary talk ("press coverage of the
// election"), not the name of a control, when no role word was said.
var chatterWords = map[string]bool{"of": true, "is": true, "are": true, "was": true, "about": true, "to": true}

// notTargets are words that cannot name an element: "click the second one" is
// an answer to an open list, not a name.
var notTargets = map[string]bool{"one": true, "it": true, "that": true, "this": true, "them": true, "here": true}

// ParseClick reads a click-by-name phrase. The caller must try key chords
// (ParseCommand in keys.go) first: a chord wins when the whole rest of the
// phrase is keys ("press control T", "press tab"), and "press the Save
// button" is not keys, so it comes here (ADR-0063).
func ParseClick(text string) (ClickCommand, bool) {
	w := dictation.NormWords(text)
	for len(w) > 0 && w[0] == "please" {
		w = w[1:]
	}
	if len(w) < 2 {
		return ClickCommand{}, false
	}
	var cmd ClickCommand
	needRole := false
	loose := w[0] != "click" // "press coverage", "tap water": often not a click
	switch verb := w[0]; {
	case clickVerbs[verb]:
		cmd.Action = ActClick
	case verb == "choose":
		cmd.Action, needRole = ActClick, true
	case verb == "open":
		cmd.Action, needRole = ActOpen, true
	case verb == "focus":
		cmd.Action, needRole = ActFocus, true
	case verb == "tick":
		cmd.Action = ActTick
	case verb == "untick":
		cmd.Action = ActUntick
	case verb == "check":
		cmd.Action, needRole = ActTick, true
	case verb == "uncheck":
		cmd.Action, needRole = ActUntick, true
	default:
		return ClickCommand{}, false
	}
	w = w[1:]
	if len(w) > 1 && w[0] == "on" {
		w = w[1:]
	}
	for len(w) > 0 && (w[0] == "the" || w[0] == "a" || w[0] == "an" || w[0] == "my") {
		w = w[1:]
	}
	if len(w) > 1 && w[0] == "number" {
		return ClickCommand{}, false // "click number 7" belongs to the numbered overlay
	}
	var roles []platform.Role
	w, cmd.Role, roles = splitRole(w)
	if needRole && cmd.Role == "" {
		return ClickCommand{}, false
	}
	switch cmd.Action {
	case ActTick, ActUntick:
		if cmd.Role != "" && !slices.Contains(roles, platform.RoleCheckBox) {
			return ClickCommand{}, false
		}
	case ActOpen:
		if !slices.ContainsFunc(roles, func(r platform.Role) bool {
			return r == platform.RoleMenu || r == platform.RoleMenuItem || r == platform.RoleTab || r == platform.RoleComboBox
		}) {
			return ClickCommand{}, false // "open the link" is for the AI; "open Firefox" is an app
		}
	}
	// "the second Reply", "the last Send button", "the second button".
	if len(w) > 0 {
		if n, ok := ordinalWord(w[0]); ok && (len(w) > 1 || cmd.Role != "") {
			cmd.Nth, w = n, w[1:]
		}
	}
	if len(w) == 0 && cmd.Nth == 0 {
		return ClickCommand{}, false
	}
	if len(w) == 1 && notTargets[w[0]] {
		return ClickCommand{}, false
	}
	if cmd.Action == ActClick && cmd.Role == "" && cmd.Nth == 0 && loose &&
		(len(w) > 3 || slices.ContainsFunc(w, func(x string) bool { return chatterWords[x] })) {
		return ClickCommand{}, false
	}
	cmd.Name = strings.Join(w, " ")
	return cmd, true
}

func ordinalWord(s string) (int, bool) {
	if s == "last" {
		return nthLast, true
	}
	n, ok := textedit.ParseOrdinal(s)
	if !ok || n < 1 || n > maxOrdinal {
		return 0, false
	}
	return n, true
}

// Risk is how much a click can cause, from its label (ADR-0046 section 9.7).
type Risk int

// Risks.
const (
	RiskNone Risk = iota
	// RiskOutward: the click sends something out of the machine (send,
	// submit, post, publish, pay, buy, order, share).
	RiskOutward
	// RiskDestructive: the click loses something (delete, remove, erase,
	// empty trash, uninstall, format, discard, reset).
	RiskDestructive
)

// RiskyLabels are the words and phrases that make a click ask first
// (handsfree.risky_labels). A nil list means the default; an empty non-nil
// list turns a class off. Matching is on whole words of the label, in any
// case, so "Send later" and "Delete all" are risky and "Resend" and "Sender"
// are not.
type RiskyLabels struct {
	Outward     []string
	Destructive []string
}

// DefaultRiskyLabels is the built-in list. It is deliberately short: every
// label here asks before a deterministic click. ADR-0063 says why.
var DefaultRiskyLabels = RiskyLabels{
	Outward:     []string{"send", "submit", "post", "publish", "pay", "buy", "order", "purchase", "checkout", "share"},
	Destructive: []string{"delete", "remove", "erase", "empty trash", "uninstall", "format", "discard", "reset"},
}

// Classify says how risky clicking an element with this label is.
// Destructive wins over Outward.
func (r RiskyLabels) Classify(label string) Risk {
	out, destr := r.Outward, r.Destructive
	if out == nil {
		out = DefaultRiskyLabels.Outward
	}
	if destr == nil {
		destr = DefaultRiskyLabels.Destructive
	}
	words := dictation.NormWords(label)
	switch {
	case len(words) == 0:
		return RiskNone
	case containsPhrase(words, destr):
		return RiskDestructive
	case containsPhrase(words, out):
		return RiskOutward
	}
	return RiskNone
}

func containsPhrase(words, phrases []string) bool {
	for _, p := range phrases {
		pw := dictation.NormWords(p)
		if len(pw) == 0 {
			continue
		}
		for i := 0; i+len(pw) <= len(words); i++ {
			if slices.Equal(words[i:i+len(pw)], pw) {
				return true
			}
		}
	}
	return false
}
