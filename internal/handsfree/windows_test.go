package handsfree_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
)

func TestParseWindow(t *testing.T) {
	type c = handsfree.WindowCommand
	cases := []struct {
		in   string
		want c
	}{
		{"switch to Brave", c{Op: handsfree.WinSwitch, Query: "brave", Launch: true}},
		{"Switch to the Brave window.", c{Op: handsfree.WinSwitch, Query: "brave", Launch: true}},
		{"go to Konsole", c{Op: handsfree.WinSwitch, Query: "konsole"}},
		{"go to Teams", c{Op: handsfree.WinSwitch, Query: "teams"}},
		{"switch to my terminal", c{Op: handsfree.WinSwitch, Query: "terminal", Launch: true}},
		{"switch to the window with budget", c{Op: handsfree.WinSwitch, Query: "budget", ByTitle: true}},
		{"next window", c{Op: handsfree.WinNext}},
		{"Previous window please", c{Op: handsfree.WinPrevious}},
		{"minimize this", c{Op: handsfree.WinMinimize}},
		{"minimize", c{Op: handsfree.WinMinimize}},
		{"maximise the window", c{Op: handsfree.WinMaximize}},
		{"maximize", c{Op: handsfree.WinMaximize}},
		{"full screen", c{Op: handsfree.WinFullScreen}},
		{"make this full screen", c{Op: handsfree.WinFullScreen}},
		{"exit full screen", c{Op: handsfree.WinRestore}},
		{"close this window", c{Op: handsfree.WinClose}},
		{"close the window", c{Op: handsfree.WinClose}},
		{"show windows", c{Op: handsfree.WinList}},
		{"go to desktop 2", c{Op: handsfree.WinGoDesktop, Desktop: 2}},
		{"show desktop three", c{Op: handsfree.WinGoDesktop, Desktop: 3}},
		{"switch to workspace 1", c{Op: handsfree.WinGoDesktop, Desktop: 1}},
		{"go to desktop to", c{Op: handsfree.WinGoDesktop, Desktop: 2}},
		{"move this to desktop 2", c{Op: handsfree.WinMoveDesktop, Desktop: 2}},
		{"move this window to desktop four", c{Op: handsfree.WinMoveDesktop, Desktop: 4}},
		{"send it to desktop 3", c{Op: handsfree.WinMoveDesktop, Desktop: 3}},
	}
	for _, tc := range cases {
		got, ok := handsfree.ParseWindow(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseWindow(%q) = %+v, %v; want %+v", tc.in, got, ok, tc.want)
		}
	}
	// Not window commands: left to the other rules and the AI.
	for _, in := range []string{
		"go to the end of the paragraph", "go to sleep", "go to line 12", "switch to dark mode", "switch to tab 2",
		"go to the second one", "close this tab", "close the door", "close", "minimize the noise", "show desktop",
		"move this to the left", "go to a good restaurant now please really", "go to", "switch to", "go to it",
		"what's the weather", "open Brave", "bring up the video site", "show me the news", "press alt tab",
	} {
		if c, ok := handsfree.ParseWindow(in); ok {
			t.Errorf("ParseWindow(%q) matched: %+v", in, c)
		}
	}
}

func win(id, app, title string) platform.Window {
	return platform.Window{ID: id, App: app, Title: title}
}

func ids(m handsfree.WindowMatch) string {
	var s []string
	for _, w := range m.Windows {
		s = append(s, w.ID)
	}
	return strings.Join(s, ",")
}

func TestMatchWindows(t *testing.T) {
	ws := []platform.Window{
		win("1", "org.kde.konsole", "~ : bash"),
		win("2", "brave-browser", "Inbox - Mail"),
		win("3", "brave-browser", "Private window - Brave"),
		win("4", "org.kde.kate", "budget notes - Kate"),
		win("5", "teams-for-linux", "Chat | Teams"),
		win("6", "org.kde.dolphin", "Documents - Dolphin"),
	}
	cases := []struct {
		query   string
		byTitle bool
		want    string
		title   bool
	}{
		{"brave", false, "2,3", false},
		{"Konsole", false, "1", false},
		{"teams", false, "5", false},
		{"kate", false, "4", false},
		{"terminal", false, "1", false},     // alias
		{"files", false, "6", false},        // alias
		{"budget", false, "4", true},        // title when no app matches
		{"brave private", false, "3", true}, // words spread over app and title
		{"private", true, "3", true},
		{"brave", true, "3", true},    // only the title is searched with byTitle
		{"konsol", false, "1", false}, // fuzzy
		{"teems", false, "5", false},  // fuzzy
	}
	for _, c := range cases {
		m := handsfree.MatchWindows(c.query, c.byTitle, ws)
		if got := ids(m); got != c.want || (c.want != "" && m.Title != c.title) {
			t.Errorf("MatchWindows(%q, %v) = %s (title %v); want %s (title %v)", c.query, c.byTitle, got, m.Title, c.want, c.title)
		}
	}
	if m := handsfree.MatchWindows("zebra", false, ws); len(m.Windows) != 0 {
		t.Errorf("zebra matched %v", m.Windows)
	}
	if m := handsfree.MatchWindows("", false, ws); len(m.Windows) != 0 {
		t.Errorf("empty query matched")
	}
}

func TestAppLabel(t *testing.T) {
	for in, want := range map[string]string{
		"org.kde.konsole": "konsole", "brave-browser": "brave browser", "firefox": "firefox",
		"org.kde.konsole.desktop": "konsole", "teams-for-linux": "teams for linux", "": "an app",
	} {
		if got := handsfree.AppLabel(in); got != want {
			t.Errorf("AppLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

type winRig struct {
	t   *testing.T
	w   *fake.Windows
	l   *fake.Launcher
	e   *handsfree.WindowEngine
	env handsfree.WindowEnv
	now time.Time
}

func newWinRig(t *testing.T, active string, ws ...platform.Window) *winRig {
	t.Helper()
	r := &winRig{t: t, w: &fake.Windows{}, l: &fake.Launcher{}, e: handsfree.NewWindowEngine(), now: time.Unix(1000, 0)}
	r.w.Set(ws, active)
	r.env = handsfree.WindowEnv{Windows: r.w, Control: r.w, Launcher: r.l, Now: func() time.Time { return r.now }}
	return r
}

func (r *winRig) do(in string) handsfree.WindowReply {
	r.t.Helper()
	cmd, ok := handsfree.ParseWindow(in)
	if !ok {
		r.t.Fatalf("%q did not parse", in)
	}
	rep, err := r.e.Do(context.Background(), r.env, cmd)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

func (r *winRig) answer(in string) (handsfree.WindowReply, bool) {
	r.t.Helper()
	rp, ok := handsfree.ParseReply(in)
	if !ok {
		r.t.Fatalf("%q is not a reply", in)
	}
	rep, ok, err := r.e.Answer(context.Background(), r.env, rp)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep, ok
}

func (r *winRig) active() string {
	a, _ := r.w.Active(context.Background())
	return a.ID
}

func TestSwitchFocusesOneMatch(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.konsole", "a"), win("2", "brave-browser", "b"))
	rep := r.do("switch to Brave")
	if rep.Refused || r.active() != "2" || !strings.Contains(rep.Say, "brave") {
		t.Errorf("rep = %+v, active %s", rep, r.active())
	}
	if len(r.l.Opened()) != 0 {
		t.Error("launched an app that has a window")
	}
}

func TestSwitchLaunchesWhenNoWindow(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.konsole", "a"))
	rep := r.do("switch to Brave")
	if o := r.l.Opened(); len(o) != 1 || o[0].Kind != "app" || o[0].Target != "brave" {
		t.Errorf("opened %+v", o)
	}
	if rep.Refused {
		t.Errorf("rep = %+v", rep)
	}
	// "go to" never starts an app.
	r = newWinRig(t, "1", win("1", "org.kde.konsole", "a"))
	rep = r.do("go to Brave")
	if len(r.l.Opened()) != 0 || !rep.Refused {
		t.Errorf("go to launched or did not refuse: %+v %+v", rep, r.l.Opened())
	}
	// An app that is not installed.
	r = newWinRig(t, "1", win("1", "org.kde.konsole", "a"))
	r.l.Err = platform.ErrNotFound
	if rep := r.do("switch to Brave"); !rep.Refused || !strings.Contains(rep.Say, "couldn't find") {
		t.Errorf("rep = %+v", rep)
	}
}

func TestSwitchSkipsTheActiveWindow(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.konsole", "a"), win("2", "org.kde.konsole", "b"))
	r.do("switch to Konsole")
	if r.active() != "2" {
		t.Errorf("active = %s, want the other Konsole", r.active())
	}
}

func TestSwitchAsksWhichAndAnswers(t *testing.T) {
	r := newWinRig(t, "9",
		win("9", "org.kde.konsole", "x"),
		win("1", "brave-browser", "Inbox - Mail"), win("2", "brave-browser", "Private window"), win("3", "brave-browser", "Docs"))
	rep := r.do("switch to Brave")
	if !rep.Asks || rep.Matches != 3 || !strings.Contains(rep.Say, "Inbox") || !strings.Contains(rep.Say, "Which one?") {
		t.Fatalf("rep = %+v", rep)
	}
	// What is logged and given to the AI has no title.
	if !rep.Private() || strings.Contains(rep.SafeText(), "Inbox") || strings.Contains(rep.SafeText(), "Private") {
		t.Errorf("safe text leaks titles: %q", rep.SafeText())
	}
	c := r.e.ContextAt(r.now.Add(time.Second))
	if c == nil || c.Name() != "candidates" || !c.Accepts("the second one") || !c.Accepts("cancel") || c.Accepts("yes") || c.Accepts("open the pod bay doors") {
		t.Fatalf("context = %v", c)
	}
	if rep, ok := r.answer("the second one"); !ok || rep.Refused || r.active() != "2" {
		t.Errorf("answer = %+v %v, active %s", rep, ok, r.active())
	}
	if r.e.ContextAt(r.now) != nil {
		t.Error("the list is still open after an answer")
	}
	// "the last one", an out-of-range answer, and cancel.
	r.w.Set([]platform.Window{win("1", "brave-browser", "a"), win("2", "brave-browser", "b"), win("9", "org.kde.konsole", "k")}, "9")
	r.do("switch to Brave")
	if rep, ok := r.answer("the fifth one"); !ok || !rep.Refused || r.e.ContextAt(r.now) == nil {
		t.Errorf("fifth = %+v %v", rep, ok)
	}
	if _, ok := r.answer("the last one"); !ok || r.active() != "2" {
		t.Errorf("last: active %s", r.active())
	}
	r.w.Set([]platform.Window{win("1", "brave-browser", "a"), win("2", "brave-browser", "b"), win("9", "org.kde.konsole", "k")}, "9")
	r.do("switch to Brave")
	if rep, ok := r.answer("cancel"); !ok || r.active() != "9" || rep.Refused {
		t.Errorf("cancel = %+v, active %s", rep, r.active())
	}
}

func TestPendingExpires(t *testing.T) {
	r := newWinRig(t, "9", win("9", "org.kde.konsole", "k"), win("1", "brave-browser", "a"), win("2", "brave-browser", "b"))
	r.do("switch to Brave")
	r.now = r.now.Add(handsfree.DefaultPendingTTL + time.Second)
	if _, ok := r.answer("the first one"); ok {
		t.Error("answered an expired list")
	}
	r.do("switch to Brave")
	r.e.Reset()
	if _, ok := r.answer("the first one"); ok {
		t.Error("answered a reset list")
	}
}

func TestCloseAsksFirst(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.kate", "notes"), win("2", "org.kde.dolphin", "docs"))
	rep := r.do("close this window")
	if !rep.Asks || len(r.w.Ops()) != 0 {
		t.Fatalf("rep = %+v, ops %+v", rep, r.w.Ops())
	}
	if c := r.e.ContextAt(r.now); c == nil || c.Name() != "confirm" || !c.Accepts("yes") || c.Accepts("the second one") {
		t.Fatalf("context = %v", c)
	}
	if _, ok := r.answer("no"); !ok || len(r.w.Ops()) != 0 {
		t.Errorf("a no closed the window: %+v", r.w.Ops())
	}
	r.do("close this window")
	_ = r.w.Focus(context.Background(), "2") // focus moves before the yes: the window asked about is closed
	if _, ok := r.answer("yes"); !ok {
		t.Fatal("yes not taken")
	}
	if ops := r.w.Ops(); len(ops) != 1 || ops[0].Op != "close" || ops[0].ID != "1" {
		t.Errorf("ops = %+v", ops)
	}
}

func TestCloseKnownStateAppDoesNotAsk(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.dolphin", "docs"))
	rep := r.do("close this window")
	if rep.Asks || len(r.w.Ops()) != 1 || r.w.Ops()[0].Op != "close" {
		t.Errorf("rep = %+v ops %+v", rep, r.w.Ops())
	}
	r = newWinRig(t, "1", win("1", "myapp", "t"))
	r.e.SetKeepsState(handsfree.KeepsStateList([]string{"myapp.desktop"}))
	if rep := r.do("close this window"); rep.Asks {
		t.Errorf("configured app asked: %+v", rep)
	}
}

func TestStateAndDesktops(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.kate", "a"), win("2", "org.kde.konsole", "b"))
	for in, want := range map[string]string{
		"minimize this": "minimize", "maximize": "maximize", "full screen": "fullscreen", "restore": "restore",
		"next window": "cycle-next", "previous window": "cycle-prev",
		"go to desktop 2": "goto-desktop", "move this to desktop 3": "move-desktop",
	} {
		if rep := r.do(in); rep.Refused {
			t.Errorf("%q refused: %+v", in, rep)
		}
		ops := r.w.Ops()
		if got := ops[len(ops)-1].Op; got != want {
			t.Errorf("%q did %q, want %q", in, got, want)
		}
	}
	if r.w.DesktopOf("2") != 3 && r.w.DesktopOf("1") != 3 && r.w.DesktopOf(r.active()) != 3 {
		t.Error("window not moved to desktop 3")
	}
	rep := r.do("go to desktop 9")
	if !rep.Refused || !strings.Contains(rep.Say, "only 4") {
		t.Errorf("rep = %+v", rep)
	}
	r.w.SetDesktops(2)
	if rep := r.do("move this to desktop 3"); !rep.Refused || !strings.Contains(rep.Say, "only 2") {
		t.Errorf("rep = %+v", rep)
	}
}

func TestListNamesAppsNotTitles(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.kate", "secret plan"), win("2", "brave-browser", "bank"), win("3", "brave-browser", "news"))
	rep := r.do("show windows")
	if rep.Private() || strings.Contains(rep.Say, "secret") || !strings.Contains(rep.Say, "3 windows") || !strings.Contains(rep.Say, "kate") {
		t.Errorf("rep = %+v", rep)
	}
	r = newWinRig(t, "")
	if rep := r.do("show windows"); !strings.Contains(rep.Say, "No windows") {
		t.Errorf("rep = %+v", rep)
	}
}

func TestNoControlOrUnsupported(t *testing.T) {
	r := newWinRig(t, "1", win("1", "org.kde.kate", "a"))
	r.env.Control = nil
	for _, in := range []string{"minimize", "next window", "go to desktop 2", "close this window"} {
		if rep := r.do(in); !rep.Refused {
			t.Errorf("%q did not refuse without WindowControl", in)
		}
	}
	r = newWinRig(t, "1", win("1", "org.kde.kate", "a"))
	r.w.ControlErr = platform.ErrUnsupported
	if rep := r.do("minimize"); !rep.Refused {
		t.Errorf("rep = %+v", rep)
	}
	r.w.ControlErr = errors.New("boom")
	if _, err := r.e.Do(context.Background(), r.env, handsfree.WindowCommand{Op: handsfree.WinMinimize}); err == nil {
		t.Error("a desktop failure was swallowed")
	}
	// A single window: nothing to switch to.
	r = newWinRig(t, "1", win("1", "org.kde.kate", "a"))
	if rep := r.do("next window"); !rep.Refused {
		t.Errorf("rep = %+v", rep)
	}
}
