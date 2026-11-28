package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// editorApp scripts an editor window with a text field, a password field, a
// secret-named field, a terminal and a button.
func editorApp(a *fakeBus) (app, entry, pw, secret, term Ref) {
	app = a.add(":1.10", "/root", &fakeNode{name: "kate", roleID: 75, roleName: "application"})
	frame := a.add(":1.10", "/frame", &fakeNode{name: "Secret Plans - Kate", roleID: 23, roleName: "frame", states: []string{"active", "showing"}})
	entry = a.add(":1.10", "/entry", &fakeNode{name: "Document body", roleID: 61, roleName: "text", states: []string{"editable", "focusable", "focused", "multi-line"},
		ifaces: []string{"Text", "EditableText", "Component"}, text: "hello world, this is private text that goes on for quite a while so that it passes the eighty character sample limit"})
	pw = a.add(":1.10", "/pw", &fakeNode{name: "Login", roleID: 40, roleName: "password text", states: []string{"editable"},
		ifaces: []string{"Text", "EditableText"}, text: "hunter2"})
	secret = a.add(":1.10", "/secret", &fakeNode{name: "API key", roleID: 61, roleName: "text", ifaces: []string{"Text"}, text: "sk-live-123"})
	term = a.add(":1.10", "/term", &fakeNode{name: "Shell", roleID: 60, roleName: "terminal", ifaces: []string{"Text"}, text: "$ echo token"})
	btn := a.add(":1.10", "/btn", &fakeNode{name: "Save", roleID: 43, roleName: "push button", ifaces: []string{"Action", "Component"}, actions: []string{"click"}})
	a.nodes[app].kids = []Ref{frame}
	a.nodes[frame].kids = []Ref{entry, pw, secret, term, btn}
	a.apps = append(a.apps, app)
	a.pids[":1.10"] = 4242
	return
}

func proc(pid int) ProcDetails {
	if pid == 4242 {
		return ProcDetails{Comm: "kate"}
	}
	return ProcDetails{}
}

func runProbe(t *testing.T, s, a *fakeBus, o Options) (*Report, string) {
	t.Helper()
	rep, err := Run(context.Background(), testDeps(s, a, proc), o)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := writeJSON(&buf, rep); err != nil {
		t.Fatal(err)
	}
	return rep, buf.String()
}

func findNode(n *Node, role string) *Node {
	if n.Role == role {
		return n
	}
	for _, c := range n.Children {
		if f := findNode(c, role); f != nil {
			return f
		}
	}
	return nil
}

func TestDefaultOutputHasNoTextOrNames(t *testing.T) {
	s, a := okSession(), newFakeBus()
	_, entry, pw, secret, term := editorApp(a)
	rep, js := runProbe(t, s, a, testOptions())

	for _, leak := range []string{"hello world", "private text", "hunter2", "sk-live-123", "echo token", "Secret Plans", "Document body", "Login", "Save"} {
		if strings.Contains(js, leak) {
			t.Errorf("JSON leaks %q:\n%s", leak, js)
		}
	}
	if len(a.texts) != 0 {
		t.Errorf("GetText called without --include-text on %v", a.texts)
	}
	for _, r := range a.sizes {
		if r == pw || r == secret {
			t.Errorf("text length read on sensitive element %v", r)
		}
	}
	if !refIn(a.sizes, entry) || !refIn(a.sizes, term) {
		t.Errorf("expected text length reads on the normal field and terminal, got %v", a.sizes)
	}
	app := rep.Apps[0]
	if app.Name != "kate" || app.Process != "kate" || app.PID != 4242 || app.Toolkit != "fake-toolkit" {
		t.Errorf("app = %+v", app)
	}
	e := findNode(app.Tree, "text")
	if e == nil || e.TextLen == nil || *e.TextLen == 0 || e.NameLen != len("Document body") {
		t.Fatalf("entry = %+v", e)
	}
	if !hasIface(e.Interfaces, "EditableText") || !hasState(e.States, "editable") {
		t.Errorf("entry interfaces/states = %v %v", e.Interfaces, e.States)
	}
	p := findNode(app.Tree, "password text")
	if p == nil || !p.Sensitive || p.TextLen != nil || p.NameLen != len("Login") {
		t.Errorf("password node = %+v", p)
	}
	b := findNode(app.Tree, "push button")
	if b == nil || len(b.Actions) != 1 || b.Actions[0] != "click" {
		t.Errorf("button = %+v", b)
	}
}

func TestIncludeTextAndNamesSampleButNeverSensitive(t *testing.T) {
	s, a := okSession(), newFakeBus()
	_, entry, _, _, _ := editorApp(a)
	o := testOptions()
	o.IncludeText = true
	o.Walk.IncludeText = true
	o.Walk.IncludeNames = true
	rep, js := runProbe(t, s, a, o)

	for _, leak := range []string{"hunter2", "sk-live-123", "echo token", "Login"} {
		if strings.Contains(js, leak) {
			t.Errorf("JSON leaks %q", leak)
		}
	}
	if len(a.texts) != 1 || a.texts[0] != entry {
		t.Fatalf("GetText calls = %v, want only the normal field", a.texts)
	}
	e := findNode(rep.Apps[0].Tree, "text")
	if want := "hello world, this is private text that goes on for quite a while so that it passes"; !strings.HasPrefix(e.Text, want[:60]) || len([]rune(strings.TrimSuffix(e.Text, "..."))) != 80 {
		t.Errorf("text sample = %q (%d runes)", e.Text, len([]rune(e.Text)))
	}
	if e.Name != "Document body" {
		t.Errorf("name = %q", e.Name)
	}
	// The summary never carries names or text, even in this mode.
	var sum bytes.Buffer
	writeSummary(&sum, rep)
	for _, leak := range []string{"hello world", "Document body", "Secret Plans", "hunter2"} {
		if strings.Contains(sum.String(), leak) {
			t.Errorf("summary leaks %q", leak)
		}
	}
}

func TestSecretNameDetection(t *testing.T) {
	for name, want := range map[string]bool{
		"Password": true, "Enter your PIN": true, "API key": true, "api_key": true, "Card number": true,
		"Security code": true, "CVV": true, "Token": true,
		"Pinterest": false, "Spinning": false, "Document body": false, "Save": false, "": false,
	} {
		if got := isSensitive(61, "text", name); got != want {
			t.Errorf("isSensitive(%q) = %v, want %v", name, got, want)
		}
	}
	if !isSensitive(rolePasswordText, "whatever", "") {
		t.Error("password role must be sensitive")
	}
}

func TestEveryCallIsReadOnly(t *testing.T) {
	s, a := okSession(), newFakeBus()
	editorApp(a)
	o := testOptions()
	o.IncludeText = true
	o.Walk.IncludeText, o.Walk.Extents, o.Focused = true, true, true
	runProbe(t, s, a, o)

	banned := []string{"DoAction", "SetTextContents", "InsertText", "DeleteText", "PasteText", "CutText", "CopyText",
		"GrabFocus", "ScrollTo", "SetCaretOffset", "SetSelection", "AddSelection", "Set", "Select", "Register", "Deregister"}
	for _, l := range append(append([]string{}, s.log...), a.log...) {
		for _, b := range banned {
			if strings.HasSuffix(l, "."+b) {
				t.Errorf("probe issued %s", l)
			}
		}
	}
}

func TestGuardRefusesEverythingOffTheAllowList(t *testing.T) {
	inner := newFakeBus()
	g := newReadOnly(inner, false)
	ctx := context.Background()
	r := Ref{":1.1", "/x"}
	for _, c := range []struct{ iface, method string }{
		{ifaceAction, "DoAction"}, {"org.a11y.atspi.EditableText", "SetTextContents"},
		{"org.a11y.atspi.EditableText", "InsertText"}, {ifaceComponent, "GrabFocus"},
		{ifaceText, "SetCaretOffset"}, {ifaceText, "SetSelection"}, {ifaceText, "GetText"},
		{ifaceProps, "Set"}, {ifaceProps, "GetAll"}, {"org.a11y.atspi.Registry", "RegisterEvent"},
		{ifaceDBus, "AddMatch"}, {ifaceDBus, "RequestName"},
	} {
		if _, err := g.Call(ctx, r, c.iface, c.method); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s.%s: err = %v, want ErrNotAllowed", c.iface, c.method, err)
		}
	}
	if _, err := g.Prop(ctx, r, ifaceText, "CaretOffset"); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("CaretOffset property allowed: %v", err)
	}
	if len(inner.log) != 0 {
		t.Errorf("refused calls reached the bus: %v", inner.log)
	}
	// GetText opens only with text sampling.
	if _, err := newReadOnly(inner, true).Call(ctx, r, ifaceText, "GetText", int32(0), int32(0)); errors.Is(err, ErrNotAllowed) {
		t.Error("GetText should be allowed with text sampling")
	}
}

func TestDepthAndNodeBounds(t *testing.T) {
	s, a := okSession(), newFakeBus()
	app := a.add(":1.2", "/root", &fakeNode{name: "wide", roleName: "application"})
	a.apps = []Ref{app}
	// A chain 10 deep, then a wide level.
	prev := app
	for i := 0; i < 10; i++ {
		n := a.add(":1.2", fmt.Sprintf("/chain%d", i), &fakeNode{roleName: "panel"})
		a.nodes[prev].kids = []Ref{n}
		prev = n
	}
	o := testOptions()
	o.Walk.MaxDepth = 3
	rep, _ := runProbe(t, s, a, o)
	if got := rep.Apps[0].Nodes; got != 4 {
		t.Errorf("depth 3 visited %d nodes, want 4 (root plus three levels)", got)
	}
	deepest := rep.Apps[0].Tree
	for len(deepest.Children) > 0 {
		deepest = deepest.Children[0]
	}
	if deepest.ChildCount != 1 || len(deepest.Children) != 0 {
		t.Errorf("node at the depth limit: child_count=%d children=%d, want the count only", deepest.ChildCount, len(deepest.Children))
	}

	// Max nodes.
	w := newFakeBus()
	root := w.add(":1.3", "/root", &fakeNode{roleName: "application"})
	for i := 0; i < 50; i++ {
		w.nodes[root].kids = append(w.nodes[root].kids, w.add(":1.3", fmt.Sprintf("/k%d", i), &fakeNode{roleName: "label"}))
	}
	w.apps = []Ref{root}
	o = testOptions()
	o.Walk.MaxNodes = 10
	rep, _ = runProbe(t, s, w, o)
	if a := rep.Apps[0]; a.Nodes != 10 || a.Truncated != "max-nodes" {
		t.Errorf("nodes=%d truncated=%q", a.Nodes, a.Truncated)
	}
}

func TestTimeBudgetAndHungCalls(t *testing.T) {
	s, a := okSession(), newFakeBus()
	app := a.add(":1.4", "/root", &fakeNode{roleName: "application"})
	slow := a.add(":1.4", "/slow", &fakeNode{roleName: "frame", delay: time.Hour})
	a.nodes[app].kids = []Ref{slow}
	a.apps = []Ref{app}
	o := testOptions()
	o.Walk.CallTimeout = 20 * time.Millisecond
	o.Walk.Budget = 100 * time.Millisecond
	start := time.Now()
	rep, _ := runProbe(t, s, a, o)
	if time.Since(start) > 5*time.Second {
		t.Fatal("a hung element was not cut off by the call timeout")
	}
	if len(rep.Apps[0].Tree.Children) != 1 || len(rep.Apps[0].Tree.Children[0].Errors) == 0 {
		t.Error("the hung element should carry errors")
	}
}

func TestDenyListAppIsNotWalked(t *testing.T) {
	s, a := okSession(), newFakeBus()
	app := a.add(":1.5", "/root", &fakeNode{name: "KeePassXC", roleName: "application"})
	a.apps = []Ref{app}
	rep, _ := runProbe(t, s, a, testOptions())
	if rep.Apps[0].Skipped == "" || rep.Apps[0].Tree != nil {
		t.Errorf("app = %+v", rep.Apps[0])
	}
	if anyHas(a.log, "GetChildren") && len(a.log) > 12 {
		// Only the app listing and the app's own properties may be read.
		t.Errorf("deny-listed app was probed: %v", a.log)
	}
}

func TestAppFilterAndListOnly(t *testing.T) {
	s, a := okSession(), newFakeBus()
	editorApp(a)
	other := a.add(":1.20", "/root", &fakeNode{name: "brave", roleName: "application"})
	a.apps = append(a.apps, other)
	o := testOptions()
	o.App = "KAT"
	rep, _ := runProbe(t, s, a, o)
	if len(rep.Apps) != 1 || rep.Apps[0].Name != "kate" || rep.Apps[0].Tree == nil {
		t.Errorf("apps = %+v", rep.Apps)
	}
	o = testOptions()
	o.ListOnly = true
	rep, _ = runProbe(t, s, a, o)
	if len(rep.Apps) != 2 || rep.Apps[0].Tree != nil || rep.Apps[1].Tree != nil {
		t.Errorf("list-only apps = %+v", rep.Apps)
	}
	o = testOptions()
	o.App = "nothing"
	rep, _ = runProbe(t, s, a, o)
	if len(rep.Errors) == 0 {
		t.Error("an unmatched --app should be reported")
	}
}

func TestStatusAndEnablementHints(t *testing.T) {
	s, a := okSession(), newFakeBus()
	s.props[ifaceStatus+".IsEnabled"] = false
	rep, _ := runProbe(t, s, a, testOptions())
	h := strings.Join(rep.Hints, "\n")
	for _, want := range []string{"IsEnabled is FALSE", enableCmd, "ScreenReaderEnabled is FALSE", "--force-renderer-accessibility", "brave://accessibility", "teams-for-linux"} {
		if !strings.Contains(h, want) {
			t.Errorf("hints lack %q", want)
		}
	}
	if rep.Status.IsEnabled == nil || *rep.Status.IsEnabled {
		t.Errorf("status = %+v", rep.Status)
	}

	// No accessibility bus at all: nothing is dialled.
	s2 := newFakeBus()
	dialled := false
	d := testDeps(s2, a, proc)
	d.Dial = func(string) (Caller, func(), error) { dialled = true; return a, func() {}, nil }
	rep, err := Run(context.Background(), d, testOptions())
	if err != nil || dialled || rep.Status.BusAddressFound || !strings.Contains(strings.Join(rep.Hints, "\n"), "at-spi") {
		t.Errorf("err=%v dialled=%v status=%+v", err, dialled, rep.Status)
	}
}

func TestChromiumNotes(t *testing.T) {
	build := func(withDoc bool, flags []string) *Report {
		s, a := okSession(), newFakeBus()
		app := a.add(":1.30", "/root", &fakeNode{name: "brave", roleName: "application"})
		win := a.add(":1.30", "/win", &fakeNode{roleName: "frame"})
		a.nodes[app].kids = []Ref{win}
		if withDoc {
			doc := a.add(":1.30", "/doc", &fakeNode{roleName: "document web"})
			a.nodes[win].kids = []Ref{doc}
		}
		a.apps = []Ref{app}
		a.pids[":1.30"] = 7
		d := testDeps(s, a, func(int) ProcDetails { return ProcDetails{Comm: "brave", Flags: flags} })
		rep, err := Run(context.Background(), d, testOptions())
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	off := build(false, nil)
	if n := strings.Join(off.Apps[0].Verdict, " "); !strings.Contains(n, "NOT exposed") {
		t.Errorf("notes without a document: %q", n)
	}
	if !strings.Contains(strings.Join(off.Hints, "\n"), "brave: Chromium-based and --force-renderer-accessibility is NOT") {
		t.Error("missing flag hint")
	}
	on := build(true, []string{"--force-renderer-accessibility"})
	if n := strings.Join(on.Apps[0].Verdict, " "); !strings.Contains(n, "web content is exposed") {
		t.Errorf("notes with a document: %q", n)
	}
	if !strings.Contains(strings.Join(on.Hints, "\n"), "brave: --force-renderer-accessibility is on its command line") {
		t.Error("flag present hint missing")
	}
}

func TestFocusedExtentsAndSummary(t *testing.T) {
	s, a := okSession(), newFakeBus()
	editorApp(a)
	o := testOptions()
	o.Focused, o.Walk.Extents = true, true
	rep, _ := runProbe(t, s, a, o)
	f := rep.Apps[0].Focused
	if len(f) != 1 || strings.Join(f[0].Path, ">") != "application>frame>text" || f[0].Node.TextLen == nil {
		t.Errorf("focused = %+v", f)
	}
	b := findNode(rep.Apps[0].Tree, "push button")
	if b.Extents == nil || b.Extents.Window == nil || b.Extents.Screen != nil || b.Extents.Err == "" {
		t.Errorf("extents = %+v", b.Extents)
	}
	var sum bytes.Buffer
	writeSummary(&sum, rep)
	for _, want := range []string{"IsEnabled: true", "roles:", "interfaces:", "password-like (skipped, never read): 3", "GetExtents:", "focused: application > frame > text", "Enablement hints:"} {
		if !strings.Contains(sum.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, sum.String())
		}
	}
}

func TestDecodeStatesAndHelpers(t *testing.T) {
	got := decodeStates(stateWords([]string{"focused", "editable", "read-only"}))
	if strings.Join(got, ",") != "editable,focused,read-only" {
		t.Errorf("states = %v", got)
	}
	if shortInterface("org.a11y.atspi.Text") != "Text" {
		t.Error("shortInterface")
	}
	if truncRunes("héllo wörld", 5) != "héllo..." || truncRunes("abc", 5) != "abc" {
		t.Error("truncRunes")
	}
}

func TestProcWhitelists(t *testing.T) {
	flags := a11ySwitches([]string{"/usr/bin/brave", "--force-renderer-accessibility=complete", "https://mail.example/inbox", "--enable-features=Foo"})
	if len(flags) != 1 || flags[0] != "--force-renderer-accessibility=complete" {
		t.Errorf("flags = %v", flags)
	}
	env := a11yEnv([]string{"HOME=/home/x", "QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1", "API_TOKEN=abc", "GTK_A11Y=atspi"})
	if strings.Join(env, " ") != "QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1 GTK_A11Y=atspi" {
		t.Errorf("env = %v", env)
	}
}

func TestRunFlagsRejectBadInput(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--depth", "-1"}, &out, &errb); code != 2 {
		t.Errorf("code = %d", code)
	}
	if code := run([]string{"--nope"}, &out, &errb); code != 2 {
		t.Errorf("code = %d", code)
	}
}

func refIn(l []Ref, r Ref) bool {
	for _, x := range l {
		if x == r {
			return true
		}
	}
	return false
}
