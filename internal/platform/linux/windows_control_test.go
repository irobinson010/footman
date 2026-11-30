//go:build linux

package linux

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

func TestOpScripts(t *testing.T) {
	cases := []struct {
		op   platform.WindowOp
		want string
	}{
		{platform.WindowMinimize, "t.minimized = true"},
		{platform.WindowMaximize, "t.setMaximize(true, true)"},
		{platform.WindowRestore, "t.setMaximize(false, false)"},
		{platform.WindowFullScreen, "t.fullScreen = true"},
		{platform.WindowClose, "t.closeWindow()"},
	}
	for _, c := range cases {
		s, ok := opScript("", c.op)
		if !ok || !strings.Contains(s, c.want) {
			t.Errorf("%s: ok=%v script=%q", c.op, ok, s)
		}
		if !strings.Contains(s, `var want = ""`) || !strings.Contains(s, "workspace.activeWindow") {
			t.Errorf("%s: the active window is not the default target", c.op)
		}
	}
	if _, ok := opScript("", "kill"); ok {
		t.Error("an unknown operation produced a script")
	}
	// An ID is quoted as JSON, so it cannot break out of the string.
	s, _ := opScript(`{a"}; evil(); //`, platform.WindowClose)
	if !strings.Contains(s, `var want = "{a\"}; evil(); //"`) {
		t.Errorf("window ID not quoted: %q", s)
	}
	// Nothing in a control script reads a window title.
	for _, s := range []string{cycleScript(true), cycleScript(false), desktopsScript, gotoDesktopScript(2), moveDesktopScript("x", 3)} {
		if strings.Contains(s, "caption") {
			t.Errorf("script reads a title: %q", s)
		}
	}
}

func TestCycleScript(t *testing.T) {
	if s := cycleScript(true); !strings.Contains(s, "var n = 0;") {
		t.Errorf("next should take the least recently used window: %q", s)
	}
	if s := cycleScript(false); !strings.Contains(s, "var n = cand.length - 2;") {
		t.Errorf("previous should take the window under the top: %q", s)
	}
}

func TestDesktopScripts(t *testing.T) {
	if s := gotoDesktopScript(3); !strings.Contains(s, "var n = 3;") || !strings.Contains(s, "workspace.currentDesktop = workspace.desktops[n - 1]") {
		t.Errorf("goto: %q", s)
	}
	if s := moveDesktopScript("{id}", 2); !strings.Contains(s, "var n = 2;") || !strings.Contains(s, "t.desktops = [workspace.desktops[n - 1]]") {
		t.Errorf("move: %q", s)
	}
}

// scriptedKWin answers every script with a canned reply chosen by what the
// script does, without running any JavaScript.
type scriptedKWin struct {
	conn    *dbus.Conn
	mu      sync.Mutex
	script  string
	scripts []string
	reply   func(script string) (op string, out []rawWindow)
}

type skScripting struct{ f *scriptedKWin }
type skScript struct{ f *scriptedKWin }

func (s skScripting) LoadScript(path, name string) (int32, *dbus.Error) {
	b, err := readFile(path)
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	s.f.mu.Lock()
	s.f.script = b
	s.f.scripts = append(s.f.scripts, b)
	s.f.mu.Unlock()
	return 3, nil
}
func (s skScripting) UnloadScript(name string) (bool, *dbus.Error) { return true, nil }

func (s skScript) Run() *dbus.Error {
	f := s.f
	f.mu.Lock()
	script := f.script
	f.mu.Unlock()
	dest := reDest.FindStringSubmatch(script)[1]
	token := reToken.FindStringSubmatch(script)[1]
	op, out := f.reply(script)
	b, _ := json.Marshal(out)
	_ = f.conn.Object(dest, recvPath).Call(recvIface+".Report", dbus.FlagNoReplyExpected, token, op, string(b)).Err
	return nil
}

func TestWindowControl(t *testing.T) {
	addr := startBus(t)
	srv := serve(t, addr, "org.kde.KWin")
	f := &scriptedKWin{conn: srv}
	f.reply = func(script string) (string, []rawWindow) {
		switch {
		case strings.Contains(script, "workspace.desktops.length), cur"):
			return "ok", []rawWindow{{N: "4", Cur: "2"}}
		case strings.Contains(script, "t.maximizable"):
			return "refused", nil
		case strings.Contains(script, `var want = "{gone}"`):
			return "fail", nil
		case strings.Contains(script, "var n = 9;"):
			return "range", nil
		}
		return "ok", nil
	}
	if err := srv.ExportWithMap(skScripting{f}, map[string]string{"LoadScript": "loadScript", "UnloadScript": "unloadScript"}, "/Scripting", "org.kde.kwin.Scripting"); err != nil {
		t.Fatal(err)
	}
	if err := srv.ExportWithMap(skScript{f}, map[string]string{"Run": "run"}, "/Scripting/Script3", "org.kde.kwin.Script"); err != nil {
		t.Fatal(err)
	}
	wc, ok := newTestPlatform(t, addr, defaultRun).Windows().(platform.WindowControl)
	if !ok {
		t.Fatal("the Linux Windows does not implement platform.WindowControl")
	}
	ctx := context.Background()

	if err := wc.Do(ctx, "", platform.WindowMinimize); err != nil {
		t.Errorf("minimize: %v", err)
	}
	if err := wc.Do(ctx, "{gone}", platform.WindowClose); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("close of a gone window = %v", err)
	}
	if err := wc.Do(ctx, "", platform.WindowMaximize); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("maximize of a fixed-size window = %v", err)
	}
	if err := wc.Cycle(ctx, true); err != nil {
		t.Errorf("cycle: %v", err)
	}
	d, err := wc.Desktops(ctx)
	if err != nil || d != (platform.Desktops{Count: 4, Current: 2}) {
		t.Errorf("Desktops = %+v, %v", d, err)
	}
	if err := wc.GoToDesktop(ctx, 3); err != nil {
		t.Errorf("goto: %v", err)
	}
	if err := wc.GoToDesktop(ctx, 9); !errors.Is(err, platform.ErrRange) {
		t.Errorf("goto 9 = %v", err)
	}
	if err := wc.MoveToDesktop(ctx, "", 2); err != nil {
		t.Errorf("move: %v", err)
	}
}

func TestWindowControlNoKWin(t *testing.T) {
	addr := startBus(t)
	wc := newTestPlatform(t, addr, defaultRun).Windows().(platform.WindowControl)
	if err := wc.GoToDesktop(context.Background(), 2); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("err = %v", err)
	}
}
