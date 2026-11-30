package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

type winRig struct {
	*rig
	w *pfake.Windows
}

func newWinRig(t *testing.T, active string, ws ...platform.Window) *winRig {
	t.Helper()
	r := &winRig{rig: newRig(t, nil)}
	r.w = r.plat.Windows().(*pfake.Windows)
	r.w.Set(ws, active)
	return r
}

func (r *winRig) say(s string) string {
	r.t.Helper()
	n := len(spoken(r.tts))
	r.submit(core.TriggerWake, "Footman, "+s)
	return strings.Join(spoken(r.tts)[n:], " ")
}

func (r *winRig) follow(s string) string {
	r.t.Helper()
	n := len(spoken(r.tts))
	r.submit(core.TriggerFollowUp, s)
	return strings.Join(spoken(r.tts)[n:], " ")
}

func (r *winRig) active() string {
	a, _ := r.w.Active(context.Background())
	return a.ID
}

func (r *winRig) noAI() {
	r.t.Helper()
	if n := len(r.ai.Requests()); n != 0 {
		r.t.Errorf("the AI was asked %d times", n)
	}
}

func w(id, app, title string) platform.Window { return platform.Window{ID: id, App: app, Title: title} }

func TestWindowsSwitchByVoice(t *testing.T) {
	r := newWinRig(t, "1", w("1", "org.kde.konsole", "~"), w("2", "brave-browser", "Inbox"), w("3", "teams-for-linux", "Chat"))
	if got := r.say("switch to Brave"); !strings.Contains(got, "Switching to brave") || r.active() != "2" {
		t.Errorf("got %q, active %s", got, r.active())
	}
	r.say("go to Teams")
	if r.active() != "3" {
		t.Errorf("active = %s", r.active())
	}
	r.say("next window")
	r.say("previous window")
	if ops := r.w.Ops(); len(ops) != 2 || ops[0].Op != "cycle-next" || ops[1].Op != "cycle-prev" {
		t.Errorf("ops = %+v", ops)
	}
	r.say("go to desktop two")
	r.say("move this to desktop 3")
	ops := r.w.Ops()
	if n := len(ops); ops[n-2].Op != "goto-desktop" || ops[n-2].N != 2 || ops[n-1].Op != "move-desktop" || ops[n-1].N != 3 {
		t.Errorf("ops = %+v", ops)
	}
	r.noAI()
}

func TestWindowsSwitchLaunchesOrAsks(t *testing.T) {
	r := newWinRig(t, "1", w("1", "org.kde.konsole", "~"), w("2", "brave-browser", "Inbox"), w("3", "brave-browser", "Docs"))
	if got := r.say("switch to Firefox"); !strings.Contains(got, "Opening firefox") {
		t.Errorf("got %q", got)
	}
	if o := r.plat.Launcher().(*pfake.Launcher).Opened(); len(o) != 1 || o[0].Target != "firefox" {
		t.Errorf("opened %+v", o)
	}
	if got := r.say("switch to Brave"); !strings.Contains(got, "2 windows match") || !strings.Contains(got, "Which one?") {
		t.Errorf("got %q", got)
	}
	if c := r.p.WindowsContext(); c == nil || c.Name() != "candidates" || !c.Accepts("the second one") {
		t.Errorf("context = %v", c)
	}
	r.follow("the second one")
	if r.active() != "3" {
		t.Errorf("active = %s", r.active())
	}
	if r.p.WindowsContext() != nil {
		t.Error("context still open")
	}
	r.noAI()
}

func TestWindowsCloseAsks(t *testing.T) {
	r := newWinRig(t, "1", w("1", "org.kde.kate", "notes"))
	if got := r.say("close this window"); !strings.Contains(got, "Close kate?") {
		t.Errorf("got %q", got)
	}
	if len(r.w.Ops()) != 0 {
		t.Fatal("closed before the yes")
	}
	r.follow("yes")
	if ops := r.w.Ops(); len(ops) != 1 || ops[0].Op != "close" {
		t.Errorf("ops = %+v", ops)
	}
	// A known-state app closes at once.
	r = newWinRig(t, "1", w("1", "org.kde.dolphin", "docs"))
	r.say("close this window")
	if ops := r.w.Ops(); len(ops) != 1 {
		t.Errorf("ops = %+v", ops)
	}
	// "yes" with nothing open is not stolen by the window rules.
	r = newWinRig(t, "1", w("1", "org.kde.kate", "notes"))
	r.ai.Queue(lfake.Reply{Text: "Yes what?"})
	r.follow("yes")
	if len(r.w.Ops()) != 0 {
		t.Error("a stray yes did something")
	}
}

func TestWindowsConfiguredKeepsState(t *testing.T) {
	r := newWinRig(t, "1", w("1", "org.kde.kate", "notes"))
	r.p.SetWindows(core.WindowsConfig{KeepsState: []string{"org.kde.kate"}})
	r.say("close this window")
	if len(r.w.Ops()) != 1 {
		t.Errorf("ops = %+v", r.w.Ops())
	}
}

// The titles are read to the owner but never reach the log or events; the AI
// tools return only counts.
func TestWindowsTitlesStayPrivate(t *testing.T) {
	r := newWinRig(t, "9", w("9", "org.kde.konsole", "k"), w("1", "brave-browser", "Payroll 2026"), w("2", "brave-browser", "Docs"))
	done := bus.Subscribe(r.bus, core.FastPathDone, 8)
	got := r.say("switch to Brave")
	if !strings.Contains(got, "Payroll") {
		t.Fatalf("the owner should hear the titles: %q", got)
	}
	select {
	case ev := <-done.C():
		if strings.Contains(ev.Data.Reply, "Payroll") || ev.Data.Reply == "" {
			t.Errorf("the event reply is %q", ev.Data.Reply)
		}
	case <-time.After(time.Second):
		t.Fatal("no fast-path event")
	}
}

func TestWindowToolsDriveAndHideTitles(t *testing.T) {
	r := newWinRig(t, "9", w("9", "org.kde.konsole", "k"), w("1", "brave-browser", "Payroll 2026"), w("2", "brave-browser", "Docs"))
	r.ai.Queue(
		lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "t1", Name: core.WindowSwitchTool, Args: json.RawMessage(`{"app":"brave"}`)}}},
		lfake.Reply{Text: "Asked."},
	)
	r.submit(core.TriggerWake, "Footman, bring up the work browser")
	names := map[string]bool{}
	for _, d := range r.ai.Requests()[0].Tools {
		names[d.Name] = true
	}
	for _, want := range []string{core.WindowSwitchTool, core.WindowControlTool, core.WindowListTool} {
		if !names[want] {
			t.Errorf("tool %s is not offered", want)
		}
	}
	for _, req := range r.ai.Requests() {
		for _, m := range req.Messages {
			if strings.Contains(m.Text, "Payroll") {
				t.Errorf("a window title reached the AI: %q", m.Text)
			}
		}
	}
	if r.p.WindowsContext() == nil {
		t.Error("the tool did not open the candidate list")
	}
}

func TestWindowsNotStolen(t *testing.T) {
	r := newWinRig(t, "1", w("1", "org.kde.konsole", "~"))
	r.ai.Queue(lfake.Reply{Text: "Sleep well."})
	r.say("go to sleep")
	if len(r.ai.Requests()) != 1 || len(r.w.Ops()) != 0 {
		t.Errorf("go to sleep reached the windows: %d AI requests, ops %+v", len(r.ai.Requests()), r.w.Ops())
	}
}
