package handsfree

import (
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// Spoken window and app control (ADR-0064, ADR-0046 section 5): "switch to
// Brave", "next window", "minimize this", "move this to desktop 2". This file
// is the grammar and the matching of a spoken name to windows; windows_engine.go
// runs a command.

// WindowOp is what a spoken window command does.
type WindowOp int

// Window operations.
const (
	WinSwitch WindowOp = iota + 1
	WinNext
	WinPrevious
	WinMinimize
	WinMaximize
	WinRestore
	WinFullScreen
	WinClose
	WinList
	WinGoDesktop
	WinMoveDesktop
)

// WindowCommand is one parsed window command.
type WindowCommand struct {
	Op WindowOp
	// Query is the spoken app name or title words, for WinSwitch.
	Query string
	// ByTitle says the words are about the title ("the window with ...").
	ByTitle bool
	// Launch says to start the app when no window matches ("switch to
	// Brave"), which "go to Brave" does not.
	Launch bool
	// Desktop is the desktop number, 1-based, for WinGoDesktop and
	// WinMoveDesktop.
	Desktop int
}

// thisWindow are the ways to say "the window I am in".
var thisWindow = map[string]bool{
	"": true, "this": true, "it": true, "that": true, "window": true, "this window": true, "the window": true,
	"that window": true, "the active window": true, "the current window": true, "current window": true,
	"this app": true, "this application": true, "the app": true,
}

var windowPhrases = map[string]WindowOp{
	"next window": WinNext, "next app": WinNext, "next application": WinNext, "switch window": WinNext,
	"switch windows": WinNext, "switch to the next window": WinNext, "switch to next window": WinNext,
	"go to the next window": WinNext, "next window please": WinNext,
	"previous window": WinPrevious, "previous app": WinPrevious, "previous application": WinPrevious,
	"last window": WinPrevious, "switch to the previous window": WinPrevious, "switch to previous window": WinPrevious,
	"go to the previous window": WinPrevious, "go back to the last window": WinPrevious, "switch back": WinPrevious,
	"show windows": WinList, "show my windows": WinList, "list windows": WinList, "list my windows": WinList,
	"show all windows": WinList, "what windows are open": WinList, "which windows are open": WinList,
	"what windows do i have open": WinList, "show open windows": WinList, "list open windows": WinList,
	"restore": WinRestore, "unmaximize": WinRestore, "unmaximise": WinRestore, "restore window": WinRestore,
	"restore this": WinRestore, "restore this window": WinRestore, "exit full screen": WinRestore,
	"leave full screen": WinRestore, "exit fullscreen": WinRestore, "leave fullscreen": WinRestore,
	"full screen": WinFullScreen, "fullscreen": WinFullScreen, "go full screen": WinFullScreen,
	"go fullscreen": WinFullScreen, "make this full screen": WinFullScreen, "make it full screen": WinFullScreen,
	"make this fullscreen": WinFullScreen, "make it fullscreen": WinFullScreen, "make the window full screen": WinFullScreen,
}

// notAWindow are first words of "go to ..." and "switch to ..." that are about
// something else (a place in a document, a tab, a desktop), so they are left
// to the other rules and the AI.
var notAWindow = map[string]bool{
	"it": true, "that": true, "this": true, "them": true, "those": true, "these": true, "tab": true, "tabs": true,
	"line": true, "page": true, "paragraph": true, "sentence": true, "word": true, "end": true, "start": true,
	"beginning": true, "top": true, "bottom": true, "home": true, "sleep": true, "bed": true, "work": true,
	"next": true, "previous": true, "last": true, "first": true, "second": true, "third": true, "fourth": true,
	"fifth": true, "sixth": true, "seventh": true, "eighth": true, "ninth": true, "tenth": true,
	"desktop": true, "workspace": true, "number": true, "mute": true, "silent": true, "dark": true, "light": true,
	"document": true, "file": true, "folder": true, "site": true, "website": true, "link": true, "back": true,
	"a": true, "an": true,
}

var deskWords = []string{"desktop", "workspace"}

// ParseWindow reads a spoken window command. Only phrases that cannot be about
// anything else are matched, so "go to the end" and "switch to dark mode"
// fall through to the other rules and the AI.
func ParseWindow(text string) (WindowCommand, bool) {
	ws := tokWords(tokenize(text))
	for len(ws) > 0 && ws[0] == "please" {
		ws = ws[1:]
	}
	for len(ws) > 0 && ws[len(ws)-1] == "please" {
		ws = ws[:len(ws)-1]
	}
	if len(ws) == 0 {
		return WindowCommand{}, false
	}
	j := strings.Join(ws, " ")
	if op, ok := windowPhrases[j]; ok {
		return WindowCommand{Op: op}, true
	}
	switch ws[0] {
	case "minimize", "minimise":
		return verbOnThis(WinMinimize, ws[1:])
	case "maximize", "maximise":
		return verbOnThis(WinMaximize, ws[1:])
	case "close":
		if len(ws) == 1 {
			return WindowCommand{}, false // a bare "close" is too loose
		}
		return verbOnThis(WinClose, ws[1:])
	}
	if c, ok := parseDesktop(ws); ok {
		return c, true
	}
	return parseSwitch(ws)
}

func verbOnThis(op WindowOp, rest []string) (WindowCommand, bool) {
	if !thisWindow[strings.Join(rest, " ")] {
		return WindowCommand{}, false
	}
	return WindowCommand{Op: op}, true
}

// deskNumber reads the number after "desktop". Speech recognition often hears
// "to" or "for" there, which can only mean two or four.
func deskNumber(w string) (int, bool) {
	switch w {
	case "to", "too":
		return 2, true
	case "for":
		return 4, true
	}
	n, ok := textedit.ParseNumber(w)
	return n, ok && n > 0
}

// parseDesktop reads "go to desktop 2", "show desktop three", "switch to
// workspace 1" and "move this to desktop 2".
func parseDesktop(ws []string) (WindowCommand, bool) {
	i := slices.IndexFunc(ws, func(w string) bool { return slices.Contains(deskWords, w) })
	if i < 1 || i != len(ws)-2 {
		return WindowCommand{}, false
	}
	n, ok := deskNumber(ws[i+1])
	if !ok {
		return WindowCommand{}, false
	}
	pre := strings.Join(ws[:i], " ")
	switch pre {
	case "go to", "switch to", "show", "show me", "take me to", "go to the", "switch to the", "move to", "jump to":
		return WindowCommand{Op: WinGoDesktop, Desktop: n}, true
	}
	for _, verb := range []string{"move", "send", "put"} {
		rest, ok := strings.CutPrefix(pre, verb+" ")
		if !ok {
			continue
		}
		what, ok := strings.CutSuffix(rest, " to")
		if ok {
			what, _ = strings.CutSuffix(what, " over")
		}
		if ok && thisWindow[what] && what != "" {
			return WindowCommand{Op: WinMoveDesktop, Desktop: n}, true
		}
	}
	return WindowCommand{}, false
}

// parseSwitch reads "switch to Brave", "go to Konsole" and
// "switch to the window with budget".
func parseSwitch(ws []string) (WindowCommand, bool) {
	var rest []string
	launch := true
	switch {
	case has(ws, 0, "switch") && has(ws, 1, "to"):
		rest = ws[2:]
	case has(ws, 0, "switch") && has(ws, 1, "over") && has(ws, 2, "to"):
		rest = ws[3:]
	case has(ws, 0, "go") && has(ws, 1, "to"):
		rest, launch = ws[2:], false
	default:
		return WindowCommand{}, false
	}
	byTitle := false
	if has(rest, 0, "the") {
		rest = rest[1:]
	}
	if has(rest, 0, "window") && has(rest, 1, "with", "called", "named", "titled") {
		rest, byTitle = rest[2:], true
	}
	if has(rest, 0, "my") {
		rest = rest[1:]
	}
	if !byTitle {
		for len(rest) > 1 && slices.Contains([]string{"window", "app", "application", "program"}, rest[len(rest)-1]) {
			rest = rest[:len(rest)-1]
		}
	}
	if len(rest) == 0 || (!byTitle && (len(rest) > 4 || notAWindow[rest[0]])) || len(rest) > 10 {
		return WindowCommand{}, false
	}
	if byTitle {
		launch = false
	}
	return WindowCommand{Op: WinSwitch, Query: strings.Join(rest, " "), ByTitle: byTitle, Launch: launch}, true
}

// appAliases are spoken names that are not part of the app's identifier.
var appAliases = map[string]string{
	"files": "dolphin", "file manager": "dolphin", "terminal": "konsole", "console": "konsole",
	"text editor": "kate", "editor": "kate", "code": "code", "vs code": "code", "visual studio code": "code",
	"pdf viewer": "okular", "calculator": "kcalc", "settings": "systemsettings", "system settings": "systemsettings",
}

// appWords splits an application identifier ("org.kde.konsole",
// "brave-browser") into words a spoken name can match.
func appWords(app string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(app), func(r rune) bool {
		return r == '.' || r == '-' || r == '_' || r == ' '
	}), " ")
}

// AppLabel is a short name to say for an application identifier: its last
// part, such as "konsole" for "org.kde.konsole" and "brave browser" for
// "brave-browser".
func AppLabel(app string) string {
	app = strings.TrimSuffix(app, ".desktop")
	if i := strings.LastIndex(app, "."); i >= 0 && i < len(app)-1 && strings.Count(app, ".") >= 2 {
		app = app[i+1:]
	}
	if l := appWords(app); l != "" {
		return l
	}
	return "an app"
}

// WindowMatch is the windows a spoken name matched.
type WindowMatch struct {
	// Windows are the matching windows, in the order of the list.
	Windows []platform.Window
	// Tier is the strictness of the match (textedit tiers); 0 with no match.
	Tier textedit.Tier
	// Title says the match was on the title, not the application.
	Title bool
}

// MatchWindows finds the windows a spoken name means. It looks at the
// application identifier first ("Brave" is brave-browser, "Konsole" is
// org.kde.konsole), then at the title, then at the words spread over both
// ("brave private"), each time with textedit's exact, speech and fuzzy tiers,
// stricter tiers first. With byTitle only the title is searched. Titles are
// screen content: they are matched here and never logged.
func MatchWindows(query string, byTitle bool, ws []platform.Window) WindowMatch {
	q := strings.TrimSpace(query)
	if q == "" {
		return WindowMatch{}
	}
	queries := []string{q}
	if a, ok := appAliases[strings.ToLower(q)]; ok && !byTitle {
		queries = append(queries, a)
	}
	type stage struct {
		title bool
		hit   func(w platform.Window, q string, lim textedit.Tier) textedit.Tier
	}
	find := func(text, q string, lim textedit.Tier) textedit.Tier {
		return textedit.Find(textedit.FromString(text), q, textedit.Opts{MaxTier: lim, Limit: 1}).Tier
	}
	stages := []stage{
		{false, func(w platform.Window, q string, m textedit.Tier) textedit.Tier { return find(appWords(w.App), q, m) }},
		{true, func(w platform.Window, q string, m textedit.Tier) textedit.Tier { return find(w.Title, q, m) }},
		{true, func(w platform.Window, q string, m textedit.Tier) textedit.Tier {
			return allWords(appWords(w.App)+" "+w.Title, q, m)
		}},
	}
	if byTitle {
		stages = stages[1:2]
	}
	for _, lim := range []textedit.Tier{textedit.TierSpeech, textedit.TierFuzzy} {
		for _, st := range stages {
			var out []platform.Window
			best := textedit.Tier(0)
			for _, w := range ws {
				t := textedit.Tier(0)
				for _, qq := range queries {
					if x := st.hit(w, qq, lim); x != 0 && (t == 0 || x < t) {
						t = x
					}
				}
				if t == 0 {
					continue
				}
				if best == 0 || t < best {
					best, out = t, nil
				}
				if t == best {
					out = append(out, w)
				}
			}
			if len(out) > 0 {
				return WindowMatch{Windows: out, Tier: best, Title: st.title}
			}
		}
	}
	return WindowMatch{}
}

// allWords is the strictest tier at which every word of q is in text.
func allWords(text, q string, lim textedit.Tier) textedit.Tier {
	words := strings.Fields(q)
	if len(words) < 2 {
		return 0
	}
	buf := textedit.FromString(text)
	worst := textedit.Tier(0)
	for _, w := range words {
		t := textedit.Find(buf, w, textedit.Opts{MaxTier: lim, Limit: 1}).Tier
		if t == 0 {
			return 0
		}
		worst = max(worst, t)
	}
	return worst
}
