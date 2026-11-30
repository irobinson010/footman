//go:build linux

package linux

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

func bg() context.Context { return context.Background() }

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

func recv(t *testing.T, ch <-chan platform.AccessibilityEvent) platform.AccessibilityEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	return platform.AccessibilityEvent{}
}

// ---- roles, states, capabilities ----

func TestMapRole(t *testing.T) {
	multi := a11yStates(bitset([]int{stMultiLine}))
	edit := a11yStates(bitset([]int{stEditable}))
	none := a11yStates(nil)
	cases := []struct {
		role uint32
		st   a11yStates
		want platform.Role
	}{
		{roleApplication, none, platform.RoleApp},
		{roleFrame, none, platform.RoleWindow},
		{roleDialog, none, platform.RoleDialog},
		{roleDocWeb, none, platform.RoleDocument},
		{rolePushButton, none, platform.RoleButton},
		{roleToggleButton, none, platform.RoleButton},
		{roleLink, none, platform.RoleLink},
		{rolePasswordText, none, platform.RolePassword},
		{roleTerminal, none, platform.RoleTerminal},
		{roleEntry, none, platform.RoleTextField},
		{roleEntry, multi, platform.RoleTextArea},
		{roleText, multi, platform.RoleTextArea},
		{roleText, edit, platform.RoleTextField},
		{roleText, none, platform.RoleText},
		{roleStatic, none, platform.RoleText},
		{rolePageTab, none, platform.RoleTab},
		{roleMenuItem, none, platform.RoleMenuItem},
		{roleRadioMenuItem, none, platform.RoleMenuItem},
		{roleListItem, none, platform.RoleListItem},
		{1000, none, platform.RoleOther},
	}
	for _, c := range cases {
		if got := mapRole(c.role, c.st); got != c.want {
			t.Errorf("mapRole(%d) = %s, want %s", c.role, got, c.want)
		}
	}
}

func TestStatesPortable(t *testing.T) {
	// Chromium sets both enabled and sensitive; some toolkits only one.
	for _, bits := range [][]int{{stEnabled}, {stSensitive}, {stEnabled, stSensitive}} {
		if !a11yStates(bitset(bits)).portable().Has(platform.StateEnabled) {
			t.Errorf("%v not enabled", bits)
		}
	}
	// read-only is bit 43, in the second word.
	st := a11yStates(bitset([]int{stReadOnly, stFocused, stShowing, stMultiLine}))
	got := st.portable()
	want := platform.StateReadOnly | platform.StateFocused | platform.StateShowing | platform.StateMultiLine
	if got != want {
		t.Errorf("portable = %b, want %b", got, want)
	}
}

func TestCapsFromInterfaces(t *testing.T) {
	got := capsFromInterfaces([]string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Text", "org.a11y.atspi.EditableText", "org.a11y.atspi.Action", "org.a11y.atspi.Component", "org.a11y.atspi.Value", "org.a11y.atspi.Selection", "org.a11y.atspi.Hypertext"})
	want := platform.CapText | platform.CapEditableText | platform.CapAction | platform.CapComponent | platform.CapValue | platform.CapSelection
	if got != want {
		t.Errorf("caps = %b, want %b", got, want)
	}
}

func TestChromiumLike(t *testing.T) {
	for _, n := range []string{"brave-browser", "Brave-browser", "com.brave.Browser", "Chromium", "google-chrome", "code", "teams-for-linux", "Electron"} {
		if !chromiumLike(n) {
			t.Errorf("%q not chromium-like", n)
		}
	}
	for _, n := range []string{"org.kde.konsole", "kate", "libreoffice-writer", "decoder", ""} {
		if chromiumLike(n) {
			t.Errorf("%q chromium-like", n)
		}
	}
}

// ---- signals ----

func TestParseSignal(t *testing.T) {
	s, ok := parseA11ySignal(":1.5", "/x", "org.a11y.atspi.Event.Object.StateChanged", []any{"focused", int32(1), int32(0)})
	if !ok || s.Kind != sigFocus || !s.Gained || s.Ref != (a11yRef{":1.5", "/x"}) {
		t.Fatalf("focus gained: %+v %v", s, ok)
	}
	s, ok = parseA11ySignal(":1.5", "/x", "org.a11y.atspi.Event.Object.StateChanged", []any{"focused", int32(0), int32(0)})
	if !ok || s.Gained {
		t.Fatalf("focus lost: %+v %v", s, ok)
	}
	if s, ok := parseA11ySignal(":1.5", "/w", "org.a11y.atspi.Event.Window.Activate", []any{"", int32(0), int32(0)}); !ok || s.Kind != sigWindowOpen {
		t.Fatalf("activate: %+v %v", s, ok)
	}
	// Nothing about text, caret, keys or other states is ever accepted.
	for _, c := range []struct {
		name string
		body []any
	}{
		{"org.a11y.atspi.Event.Object.TextChanged", []any{"insert", int32(0), int32(1)}},
		{"org.a11y.atspi.Event.Object.TextCaretMoved", []any{"", int32(3), int32(0)}},
		{"org.a11y.atspi.Event.Object.StateChanged", []any{"showing", int32(1), int32(0)}},
		{"org.a11y.atspi.Event.Keyboard.Key", []any{"a"}},
		{"org.a11y.atspi.Event.Window.Create", []any{"", int32(0), int32(0)}},
	} {
		if _, ok := parseA11ySignal(":1.5", "/x", c.name, c.body); ok {
			t.Errorf("%s accepted", c.name)
		}
	}
}

// ---- focus ----

func TestFocusedFromEvent(t *testing.T) {
	x := newFixture(t, nil)
	_, editor := x.kate()
	// The remembered element is used; no tree search happens.
	if _, err := x.a.Focused(bg()); err != nil { // first call has no event yet: searches
		t.Fatal(err)
	}
	other := x.f.add(a11yRef{":1.10", fakeRoot}, roleFrame, "Other", []int{stShowing})
	btn := x.f.add(other, rolePushButton, "OK", []int{stEnabled, stShowing, stFocused, stFocusable}, "Action")
	x.f.node(editor).states = []int{stEnabled, stShowing} // the editor lost focus
	x.f.emit(a11ySignal{Kind: sigFocus, Ref: btn, Gained: true})
	waitFor(t, func() bool {
		x.a.ev.mu.Lock()
		defer x.a.ev.mu.Unlock()
		return x.a.ev.last == btn
	})
	x.f.reset()
	el, err := x.a.Focused(bg())
	if err != nil {
		t.Fatal(err)
	}
	if el.Ref != elementRef(btn) || el.Role != platform.RoleButton || el.Name != "OK" || !el.States.Has(platform.StateFocused) {
		t.Fatalf("element = %+v", el)
	}
	if x.f.called("GetChildren") != 0 {
		t.Error("searched the tree although a focus event was remembered")
	}
}

func TestFocusedFallbackSearchesActiveApp(t *testing.T) {
	x := newFixture(t, nil)
	_, editor := x.kate()
	// A second app that also has a focused element must not be picked.
	root2 := x.f.addApp(":1.20", "dolphin", "Qt", 200, unitUTF16)
	fr2 := x.f.add(root2, roleFrame, "Dolphin", []int{stShowing, stActive})
	x.f.add(fr2, roleEntry, "Path", []int{stShowing, stFocused, stEnabled}, "Text")

	el, err := x.a.Focused(bg())
	if err != nil {
		t.Fatal(err)
	}
	if el.Ref != elementRef(editor) || el.Window != "w-kate" || el.Role != platform.RoleTextArea {
		t.Fatalf("element = %+v", el)
	}
	if !el.Caps.Has(platform.CapText | platform.CapEditableText | platform.CapComponent) {
		t.Errorf("caps = %b", el.Caps)
	}
	// Match by name when the pid is unknown (the old window lost focus).
	x.f.node(editor).states = []int{stShowing, stEnabled}
	x.setWindow(platform.Window{ID: "w2", App: "org.kde.dolphin"})
	el, err = x.a.Focused(bg())
	if err != nil || el.Name != "Path" {
		t.Fatalf("by name: %+v %v", el, err)
	}
}

func TestFocusedNothingFocused(t *testing.T) {
	x := newFixture(t, nil)
	_, editor := x.kate()
	x.f.node(editor).states = []int{stShowing}
	_, err := x.a.Focused(bg())
	wantErr(t, err, platform.ErrNotFound)
}

func TestFocusedSkipsHiddenSubtrees(t *testing.T) {
	x := newFixture(t, nil)
	frame, editor := x.kate()
	x.f.node(editor).states = []int{stEnabled, stShowing}
	hidden := x.f.add(frame, rolePanel, "Hidden", []int{stEnabled}) // not showing
	x.f.add(hidden, roleEntry, "Ghost", []int{stShowing, stFocused})
	x.f.reset()
	_, err := x.a.Focused(bg())
	wantErr(t, err, platform.ErrNotFound)
}

func TestSubscribeFocusAndWindow(t *testing.T) {
	x := newFixture(t, nil)
	_, editor := x.kate()
	ctx, cancel := context.WithCancel(bg())
	ch, err := x.a.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x.f.emit(a11ySignal{Kind: sigFocus, Ref: editor, Gained: true})
	ev := recv(t, ch)
	if ev.Kind != platform.EventFocus || ev.Element.Ref != elementRef(editor) || ev.App != "kate" {
		t.Fatalf("focus event = %+v", ev)
	}
	x.f.emit(a11ySignal{Kind: sigWindowOpen, Ref: a11yRef{":1.10", "/w"}, Gained: true})
	ev = recv(t, ch)
	if ev.Kind != platform.EventWindow || ev.Window != "w-kate" || ev.App != "org.kde.kate" {
		t.Fatalf("window event = %+v", ev)
	}
	cancel()
	for range ch { // closed when ctx is done
	}
}

func TestSubscribeWindowThenSettleSearch(t *testing.T) {
	// An app that emits window activation but no focus event: the search
	// after Settle finds the focused element.
	x := newFixture(t, nil)
	_, editor := x.kate()
	ctx, cancel := context.WithCancel(bg())
	defer cancel()
	ch, err := x.a.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x.f.emit(a11ySignal{Kind: sigWindowOpen, Ref: a11yRef{":1.10", "/w"}, Gained: true})
	if ev := recv(t, ch); ev.Kind != platform.EventWindow {
		t.Fatalf("first = %+v", ev)
	}
	ev := recv(t, ch)
	if ev.Kind != platform.EventFocus || ev.Element.Ref != elementRef(editor) {
		t.Fatalf("settle event = %+v", ev)
	}
}

func TestSubscribePollFindsFocusWithoutEvents(t *testing.T) {
	x := newFixture(t, func(o *AtspiOptions) { o.PollEvery = 10 * time.Millisecond })
	_, editor := x.kate()
	ctx, cancel := context.WithCancel(bg())
	defer cancel()
	ch, err := x.a.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ev := recv(t, ch)
	if ev.Kind != platform.EventFocus || ev.Element.Ref != elementRef(editor) {
		t.Fatalf("poll event = %+v", ev)
	}
	// Focus moves to a new element with no signal: the poll notices that
	// the remembered one lost focus.
	frame := x.f.node(editor)
	frame.states = []int{stShowing, stEnabled}
	root := a11yRef{":1.10", fakeRoot}
	kids := x.f.node(root).children
	btn := x.f.add(kids[0], rolePushButton, "Save", []int{stShowing, stEnabled, stFocused}, "Action")
	ev = recv(t, ch)
	if ev.Element.Ref != elementRef(btn) {
		t.Fatalf("second poll event = %+v", ev)
	}
}

func TestSubscribeUnavailableBus(t *testing.T) {
	x := newFixture(t, nil)
	x.f.dialErr = errors.New("no bus")
	_, err := x.a.Subscribe(bg())
	wantErr(t, err, platform.ErrUnsupported)
	x.f.dialErr = nil
	if _, err := x.a.Subscribe(bg()); err != nil {
		t.Fatalf("after the bus came back: %v", err)
	}
}

func TestReconnectAfterBusRestart(t *testing.T) {
	x := newFixture(t, nil)
	_, editor := x.kate()
	if _, err := x.a.Focused(bg()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg())
	defer cancel()
	ch, err := x.a.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := x.f.dials
	x.f.kill()
	waitFor(t, func() bool { x.f.mu.Lock(); defer x.f.mu.Unlock(); return x.f.dials > before })
	// Events flow again on the new connection.
	waitFor(t, func() bool { x.f.mu.Lock(); defer x.f.mu.Unlock(); return x.f.conn.Alive() })
	time.Sleep(20 * time.Millisecond)
	x.f.emit(a11ySignal{Kind: sigFocus, Ref: editor, Gained: true})
	if ev := recv(t, ch); ev.Kind != platform.EventFocus {
		t.Fatalf("event after reconnect = %+v", ev)
	}
	if _, err := x.a.TextLen(bg(), elementRef(editor)); err != nil {
		t.Fatalf("call after reconnect: %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// ---- sensitive elements ----

func TestPasswordIsSensitive(t *testing.T) {
	x := newFixture(t, nil)
	frame, editor := x.kate()
	x.f.node(editor).states = []int{stShowing}
	pw := x.f.add(frame, rolePasswordText, "Secret phrase", []int{stEnabled, stShowing, stFocused}, "Text", "EditableText", "Action", "Component")
	x.f.setText(pw, "hunter2")

	el, err := x.a.Focused(bg())
	if err != nil {
		t.Fatal(err)
	}
	if !el.Sensitive || el.Name != "" || el.Role != platform.RolePassword {
		t.Fatalf("password element = %+v", el)
	}
	x.f.reset()
	ref := el.Ref
	if _, err := x.a.ReadText(bg(), ref, platform.TextRange{Start: 0, End: 3}); !errors.Is(err, platform.ErrSensitive) {
		t.Errorf("ReadText: %v", err)
	}
	if _, err := x.a.TextLen(bg(), ref); !errors.Is(err, platform.ErrSensitive) {
		t.Errorf("TextLen: %v", err)
	}
	if err := x.a.InsertText(bg(), ref, 0, "x"); !errors.Is(err, platform.ErrSensitive) {
		t.Errorf("InsertText: %v", err)
	}
	if err := x.a.Do(bg(), ref, "click"); !errors.Is(err, platform.ErrSensitive) {
		t.Errorf("Do: %v", err)
	}
	if err := x.a.Focus(bg(), ref); !errors.Is(err, platform.ErrSensitive) {
		t.Errorf("Focus: %v", err)
	}
	for _, c := range []string{"GetText", "CharacterCount", "InsertText", "DoAction", "GrabFocus", "Prop Accessible.Name", "prop " + ifaceAccessible + ".Name"} {
		if x.f.called(c) != 0 {
			t.Errorf("called %s on a password field", c)
		}
	}
}

func TestSecretNameAndDeniedAppAreSensitive(t *testing.T) {
	x := newFixture(t, nil)
	frame, editor := x.kate()
	x.f.node(editor).states = []int{stShowing}
	pin := x.f.add(frame, roleEntry, "Enter PIN", []int{stEnabled, stShowing, stFocused}, "Text")
	x.f.setText(pin, "1234")
	el, err := x.a.Focused(bg())
	if err != nil || !el.Sensitive || el.Name != "" {
		t.Fatalf("pin: %+v %v", el, err)
	}
	if _, err := x.a.ReadText(bg(), el.Ref, platform.TextRange{Start: 0, End: 1}); !errors.Is(err, platform.ErrSensitive) {
		t.Fatalf("ReadText: %v", err)
	}

	root := x.f.addApp(":1.30", "keepassxc", "Qt", 300, unitUTF16)
	fr := x.f.add(root, roleFrame, "KeePassXC", []int{stShowing, stActive})
	x.f.add(fr, rolePushButton, "Open", []int{stShowing, stEnabled}, "Action")
	x.setWindow(platform.Window{ID: "w3", App: "org.keepassxc.KeePassXC", PID: 300})
	_, err = x.a.Actionable(bg(), platform.ActionableQuery{})
	wantErr(t, err, platform.ErrSensitive)
}

// ---- text and units ----

func TestTextRoundTripQtEmoji(t *testing.T) {
	x := newFixture(t, nil)
	_, ed := x.kate()
	ref := elementRef(ed)
	// "a😀b é!": the emoji is 2 UTF-16 units, the combining acute is 1.
	text := "a😀b é!"
	x.f.setText(ed, text)
	runes := len([]rune(text))

	n, err := x.a.TextLen(bg(), ref)
	if err != nil || n != runes {
		t.Fatalf("TextLen = %d, %v; want %d", n, err, runes)
	}
	if got := x.f.units[ed.Bus]; got != unitUTF16 {
		t.Errorf("fake unit %v", got)
	}
	if x.a.units.get(ed.Bus) != unitUTF16 {
		t.Errorf("detected unit = %v, want UTF-16", x.a.units.get(ed.Bus))
	}
	got, err := x.a.ReadText(bg(), ref, platform.TextRange{Start: 1, End: 3})
	if err != nil || got != "😀b" {
		t.Fatalf("ReadText = %q, %v", got, err)
	}
	got, err = x.a.ReadText(bg(), ref, platform.TextRange{Start: 4, End: 6})
	if err != nil || got != "é" {
		t.Fatalf("combining = %q, %v", got, err)
	}
	// Caret after the emoji: rune 2, UTF-16 offset 3.
	if err := x.a.SetCaret(bg(), ref, 2); err != nil {
		t.Fatal(err)
	}
	if x.f.node(ed).caret != 3 {
		t.Errorf("app caret = %d, want 3", x.f.node(ed).caret)
	}
	c, err := x.a.Caret(bg(), ref)
	if err != nil || c != 2 {
		t.Fatalf("Caret = %d, %v", c, err)
	}
	// Selection of "😀b" round trips.
	if err := x.a.SetSelection(bg(), ref, platform.TextRange{Start: 1, End: 3}); err != nil {
		t.Fatal(err)
	}
	if s := x.f.node(ed).sels[0]; s != [2]int{1, 4} {
		t.Errorf("app selection = %v, want [1 4]", s)
	}
	sel, ok, err := x.a.Selection(bg(), ref)
	if err != nil || !ok || sel != (platform.TextRange{Start: 1, End: 3}) {
		t.Fatalf("Selection = %v %v %v", sel, ok, err)
	}
	// Word at an offset after the emoji.
	w, r, err := x.a.TextAt(bg(), ref, 6, platform.GranWord)
	if err != nil || w != "é!" || r != (platform.TextRange{Start: 4, End: 7}) {
		t.Fatalf("TextAt = %q %v %v", w, r, err)
	}
	// Past the end.
	_, err = x.a.ReadText(bg(), ref, platform.TextRange{Start: 0, End: runes + 1})
	wantErr(t, err, platform.ErrRange)
	_, err = x.a.ReadText(bg(), ref, platform.TextRange{Start: -1, End: 2})
	wantErr(t, err, platform.ErrRange)
	_, err = x.a.ReadText(bg(), ref, platform.TextRange{Start: 3, End: 2})
	wantErr(t, err, platform.ErrRange)
	wantErr(t, x.a.SetCaret(bg(), ref, runes+1), platform.ErrRange)
}

func TestTextCodePointToolkitNeedsNoText(t *testing.T) {
	x := newFixture(t, nil)
	root := x.f.addApp(":1.40", "gedit", "gtk", 400, unitRunes)
	fr := x.f.add(root, roleFrame, "gedit", []int{stShowing, stActive})
	ed := x.f.add(fr, roleText, "", []int{stShowing, stEnabled, stFocused, stMultiLine, stEditable}, "Text", "EditableText")
	x.setWindow(platform.Window{ID: "w4", App: "org.gnome.gedit", PID: 400})
	ref := elementRef(ed)
	x.f.setText(ed, "a😀b")

	// First access settles the unit from the data (the emoji gives it away).
	if n, err := x.a.TextLen(bg(), ref); err != nil || n != 3 {
		t.Fatalf("TextLen = %d, %v", n, err)
	}
	if x.a.units.get(ed.Bus) != unitRunes {
		t.Fatalf("unit = %v", x.a.units.get(ed.Bus))
	}
	// Once settled, no whole-text read is needed for a caret or length.
	x.f.reset()
	if n, err := x.a.TextLen(bg(), ref); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if x.f.called("GetText") != 0 {
		t.Error("read the text although the unit is code points")
	}
	got, err := x.a.ReadText(bg(), ref, platform.TextRange{Start: 1, End: 3})
	if err != nil || got != "😀b" {
		t.Fatalf("ReadText = %q, %v", got, err)
	}
}

func TestUnitHintBeforeAstralSeen(t *testing.T) {
	x := newFixture(t, nil)
	_, ed := x.kate()
	x.f.setText(ed, "plain ascii")
	if n, err := x.a.TextLen(bg(), elementRef(ed)); err != nil || n != 11 {
		t.Fatal(n, err)
	}
	if x.a.units.get(ed.Bus) != unitUnknown {
		t.Error("settled without evidence")
	}
	// Emoji arrives later: the unit is settled then, and offsets are right.
	x.f.setText(ed, "😀 ok")
	got, err := x.a.ReadText(bg(), elementRef(ed), platform.TextRange{Start: 1, End: 4})
	if err != nil || got != " ok" {
		t.Fatalf("ReadText = %q, %v", got, err)
	}
	if x.a.units.get(ed.Bus) != unitUTF16 {
		t.Errorf("unit = %v", x.a.units.get(ed.Bus))
	}
}

func TestDetectUnit(t *testing.T) {
	cases := []struct {
		n    int
		text string
		want textUnit
	}{
		{3, "a😀b", unitRunes},
		{4, "a😀b", unitUTF16},
		{3, "abc", unitUnknown}, // no astral: both agree
		{9, "a😀b", unitUnknown},
		{0, "", unitUnknown},
		{6, "éé́", unitUnknown}, // combining marks count the same in both
	}
	for _, c := range cases {
		if got := detectUnit(c.n, c.text); got != c.want {
			t.Errorf("detectUnit(%d, %q) = %v, want %v", c.n, c.text, got, c.want)
		}
	}
}

func TestTextViewConversions(t *testing.T) {
	text := "x😀é😀y"
	// runes: x, 😀, e, ◌́, 😀, y = 6; UTF-16: 1+2+1+1+2+1 = 8
	v := textView{n: 8, text: text}
	if v.runes() != 6 {
		t.Fatalf("runes = %d", v.runes())
	}
	for rn, un := range []int{0, 1, 3, 4, 5, 7, 8} {
		got, ok := v.toApp(rn)
		if !ok || got != un {
			t.Errorf("toApp(%d) = %d,%v want %d", rn, got, ok, un)
		}
		back, ok := v.fromApp(un)
		if !ok || back != rn {
			t.Errorf("fromApp(%d) = %d,%v want %d", un, back, ok, rn)
		}
	}
	if _, ok := v.toApp(7); ok {
		t.Error("toApp past the end")
	}
	if _, ok := v.fromApp(2); ok {
		t.Error("fromApp inside a surrogate pair")
	}
	if v.appLen("a😀") != 3 {
		t.Error("appLen utf16")
	}
	id := textView{identity: true, n: 6}
	if g, ok := id.toApp(6); !ok || g != 6 {
		t.Error("identity end")
	}
	if _, ok := id.toApp(7); ok {
		t.Error("identity past the end")
	}
	if id.appLen("a😀") != 2 {
		t.Error("appLen runes")
	}
}

func TestInsertDeleteQt(t *testing.T) {
	x := newFixture(t, nil)
	_, ed := x.kate()
	ref := elementRef(ed)
	x.f.setText(ed, "a😀b")
	// Insert after the emoji (rune 2): UTF-16 position 3, length counted in UTF-16.
	if err := x.a.InsertText(bg(), ref, 2, "🙂!"); err != nil {
		t.Fatal(err)
	}
	if got := x.f.node(ed).text; got != "a😀🙂!b" {
		t.Fatalf("text = %q", got)
	}
	// Delete the emoji and the smiley: runes 1..3.
	if err := x.a.DeleteText(bg(), ref, platform.TextRange{Start: 1, End: 3}); err != nil {
		t.Fatal(err)
	}
	if got := x.f.node(ed).text; got != "a!b" {
		t.Fatalf("text = %q", got)
	}
	wantErr(t, x.a.InsertText(bg(), ref, 9, "x"), platform.ErrRange)
	wantErr(t, x.a.DeleteText(bg(), ref, platform.TextRange{Start: 0, End: 9}), platform.ErrRange)
}

func TestEditNeedsEditableText(t *testing.T) {
	x := newFixture(t, nil)
	frame, _ := x.kate()
	ro := x.f.add(frame, roleText, "Log", []int{stShowing, stEnabled, stMultiLine, stReadOnly}, "Text")
	x.f.setText(ro, "hello")
	wantErr(t, x.a.InsertText(bg(), elementRef(ro), 0, "x"), platform.ErrUnsupported)

	// Editable interface but the state says read-only.
	ro2 := x.f.add(frame, roleText, "Ro", []int{stShowing, stEnabled, stEditable, stReadOnly}, "Text", "EditableText")
	wantErr(t, x.a.DeleteText(bg(), elementRef(ro2), platform.TextRange{}), platform.ErrUnsupported)

	// A button has no Text interface.
	b := x.f.add(frame, rolePushButton, "B", []int{stShowing, stEnabled}, "Action")
	_, err := x.a.ReadText(bg(), elementRef(b), platform.TextRange{})
	wantErr(t, err, platform.ErrUnsupported)
}

func TestTerminalIsNeverEditable(t *testing.T) {
	x := newFixture(t, nil)
	root := x.f.addApp(":1.50", "konsole", "Qt", 500, unitUTF16)
	fr := x.f.add(root, roleFrame, "Konsole", []int{stShowing, stActive})
	term := x.f.add(fr, roleTerminal, "Terminal", []int{stShowing, stEnabled, stFocused, stEditable, stMultiLine}, "Text", "EditableText", "Component")
	x.setWindow(platform.Window{ID: "w5", App: "org.kde.konsole", PID: 500})
	el, err := x.a.Focused(bg())
	if err != nil {
		t.Fatal(err)
	}
	if el.Role != platform.RoleTerminal || el.Caps.Has(platform.CapEditableText) || !el.Caps.Has(platform.CapText) {
		t.Fatalf("terminal = %+v", el)
	}
	wantErr(t, x.a.InsertText(bg(), el.Ref, 0, "rm -rf"), platform.ErrUnsupported)
	_ = term
}

func TestSelectionBackwardsAndEmpty(t *testing.T) {
	x := newFixture(t, nil)
	_, ed := x.kate()
	ref := elementRef(ed)
	x.f.setText(ed, "hello world")
	if _, ok, err := x.a.Selection(bg(), ref); ok || err != nil {
		t.Fatalf("no selection: %v %v", ok, err)
	}
	x.f.node(ed).sels = [][2]int{{5, 2}}
	sel, ok, _ := x.a.Selection(bg(), ref)
	if !ok || sel != (platform.TextRange{Start: 2, End: 5}) {
		t.Fatalf("backwards = %v %v", sel, ok)
	}
	x.f.node(ed).sels = [][2]int{{3, 3}}
	if _, ok, _ := x.a.Selection(bg(), ref); ok {
		t.Error("empty selection reported")
	}
	// SetSelection with an empty range is SetCaret and clears selections.
	x.f.node(ed).sels = [][2]int{{0, 4}}
	if err := x.a.SetSelection(bg(), ref, platform.TextRange{Start: 6, End: 6}); err != nil {
		t.Fatal(err)
	}
	if len(x.f.node(ed).sels) != 0 || x.f.node(ed).caret != 6 {
		t.Fatalf("node = %+v", x.f.node(ed))
	}
	if err := x.a.ScrollTextIntoView(bg(), ref, platform.TextRange{Start: 0, End: 5}); err != nil {
		t.Fatal(err)
	}
	x.f.refuse["SetCaretOffset"] = true
	if err := x.a.SetCaret(bg(), ref, 1); err == nil {
		t.Error("a refused SetCaretOffset reported success")
	}
}

// ---- actions and component ----

func TestActions(t *testing.T) {
	x := newFixture(t, nil)
	frame, _ := x.kate()
	btn := x.f.add(frame, rolePushButton, "Save", []int{stShowing, stEnabled}, "Action", "Component")
	x.f.node(btn).actions = []string{"Press", "Focus"}
	ref := elementRef(btn)
	names, err := x.a.Actions(bg(), ref)
	if err != nil || !reflect.DeepEqual(names, []string{"press", "focus"}) {
		t.Fatalf("Actions = %v, %v", names, err)
	}
	// "click" finds the press-like action; an exact name works too.
	if err := x.a.Do(bg(), ref, "click"); err != nil {
		t.Fatal(err)
	}
	if err := x.a.Do(bg(), ref, "Focus"); err != nil {
		t.Fatal(err)
	}
	if x.f.called("did "+btn.Path+"#0") != 1 || x.f.called("did "+btn.Path+"#1") != 1 {
		t.Errorf("calls = %v", x.f.calls)
	}
	wantErr(t, x.a.Do(bg(), ref, "expand"), platform.ErrUnsupported)
	// An element with no Action interface.
	lbl := x.f.add(frame, roleLabel, "x", []int{stShowing})
	wantErr(t, x.a.Do(bg(), elementRef(lbl), "click"), platform.ErrUnsupported)
	_, err = x.a.Actions(bg(), elementRef(lbl))
	wantErr(t, err, platform.ErrUnsupported)
}

func TestComponent(t *testing.T) {
	x := newFixture(t, nil)
	frame, _ := x.kate()
	e := x.f.add(frame, roleEntry, "Search", []int{stShowing, stEnabled}, "Text", "Component")
	x.f.node(e).extents = [4]int{10, 20, 300, 24}
	el, err := x.a.Element(bg(), elementRef(e))
	if err != nil || el.Bounds != (platform.Rect{X: 10, Y: 20, W: 300, H: 24}) {
		t.Fatalf("bounds = %+v, %v", el.Bounds, err)
	}
	if err := x.a.Focus(bg(), elementRef(e)); err != nil {
		t.Fatal(err)
	}
	if err := x.a.ScrollTo(bg(), elementRef(e)); err != nil {
		t.Fatal(err)
	}
	x.f.refuse["GrabFocus"] = true
	if err := x.a.Focus(bg(), elementRef(e)); err == nil {
		t.Error("refused GrabFocus reported success")
	}
	noComp := x.f.add(frame, roleLabel, "l", []int{stShowing})
	wantErr(t, x.a.Focus(bg(), elementRef(noComp)), platform.ErrUnsupported)
	wantErr(t, x.a.ScrollTo(bg(), elementRef(noComp)), platform.ErrUnsupported)
}

// ---- vanished elements ----

func TestVanishedElement(t *testing.T) {
	x := newFixture(t, nil)
	_, ed := x.kate()
	ref := elementRef(ed)
	x.f.setText(ed, "abc")
	if _, err := x.a.TextLen(bg(), ref); err != nil {
		t.Fatal(err)
	}
	// The object goes away.
	delete(x.f.nodes, ed)
	_, err := x.a.Element(bg(), ref)
	wantErr(t, err, platform.ErrNotFound)
	_, err = x.a.ReadText(bg(), ref, platform.TextRange{Start: 0, End: 1})
	wantErr(t, err, platform.ErrNotFound)
	wantErr(t, x.a.Do(bg(), ref, "click"), platform.ErrNotFound)
	// The whole app goes away.
	x.f.gone[":1.10"] = true
	_, err = x.a.Element(bg(), ref)
	wantErr(t, err, platform.ErrNotFound)
	if x.a.units.get(":1.10") != unitUnknown {
		t.Error("kept a unit for a vanished app")
	}
	// A defunct element and a malformed ref are not found either.
	x.f.gone = map[string]bool{}
	d := x.f.add(a11yRef{":1.10", fakeRoot}, roleLabel, "d", []int{stDefunct})
	_, err = x.a.Element(bg(), elementRef(d))
	wantErr(t, err, platform.ErrNotFound)
	_, err = x.a.Element(bg(), "garbage")
	wantErr(t, err, platform.ErrNotFound)
}

// ---- Actionable ----

func buildToolbar(x *fixture) a11yRef {
	frame, editor := x.kate()
	x.f.node(editor).states = []int{stShowing, stEnabled, stMultiLine, stEditable}
	bar := x.f.add(frame, rolePanel, "bar", []int{stShowing, stEnabled})
	for _, n := range []string{"Open", "Save", "Close"} {
		x.f.add(bar, rolePushButton, n, []int{stShowing, stEnabled, stFocusable}, "Action", "Component")
	}
	x.f.add(bar, rolePushButton, "Disabled", []int{stShowing}, "Action")            // not enabled
	x.f.add(bar, rolePushButton, "Scrolled out", []int{stEnabled}, "Action")        // not showing
	x.f.add(bar, roleLabel, "Just a label", []int{stShowing, stEnabled})            // not actionable
	x.f.add(bar, rolePasswordText, "Password", []int{stShowing, stEnabled}, "Text") // sensitive
	x.f.add(bar, roleEntry, "Enter PIN", []int{stShowing, stEnabled}, "Text")       // secret name
	x.f.add(frame, roleLink, "Docs", []int{stShowing, stEnabled}, "Action")
	return frame
}

func TestActionable(t *testing.T) {
	x := newFixture(t, nil)
	buildToolbar(x)
	res, err := x.a.Actionable(bg(), platform.ActionableQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range res.Elements {
		names = append(names, e.Name)
		if e.Window != "w-kate" || e.Sensitive {
			t.Errorf("element %+v", e)
		}
	}
	// Reading order: the editor first (it is enabled, showing, a text area),
	// then the toolbar in order, then the link.
	want := []string{"Editor", "Open", "Save", "Close", "Docs"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	if res.Truncated {
		t.Error("truncated")
	}
}

func TestActionableBounds(t *testing.T) {
	x := newFixture(t, nil)
	buildToolbar(x)
	res, err := x.a.Actionable(bg(), platform.ActionableQuery{Max: 2})
	if err != nil || len(res.Elements) != 2 || !res.Truncated {
		t.Fatalf("max: %d truncated=%v err=%v", len(res.Elements), res.Truncated, err)
	}
	// Each call costs 10 ms on the virtual clock; 100 ms of budget runs out.
	x.f.cost = 10 * time.Millisecond
	res, err = x.a.Actionable(bg(), platform.ActionableQuery{Timeout: 100 * time.Millisecond})
	if err != nil || !res.Truncated || len(res.Elements) >= 5 {
		t.Fatalf("timeout: %d truncated=%v err=%v", len(res.Elements), res.Truncated, err)
	}
}

// ---- no tree (Chromium without --force-renderer-accessibility) ----

func TestNoTreeAppNotOnBus(t *testing.T) {
	x := newFixture(t, nil)
	x.kate()
	x.setWindow(platform.Window{ID: "w-brave", App: "brave-browser", PID: 900})
	for name, fn := range map[string]func() error{
		"Focused":    func() error { _, err := x.a.Focused(bg()); return err },
		"Actionable": func() error { _, err := x.a.Actionable(bg(), platform.ActionableQuery{}); return err },
	} {
		err := fn()
		var nt *NoTreeError
		if !errors.As(err, &nt) {
			t.Fatalf("%s: %v", name, err)
		}
		if !nt.Chromium || !strings.Contains(nt.Hint(), "--force-renderer-accessibility") {
			t.Errorf("%s: %+v hint %q", name, nt, nt.Hint())
		}
		wantErr(t, err, ErrNoAccessibilityTree)
		wantErr(t, err, platform.ErrUnsupported)
	}
}

func TestNoTreeChromiumWithoutPage(t *testing.T) {
	x := newFixture(t, nil)
	root := x.f.addApp(":1.60", "brave-browser", "Chromium", 600, unitRunes)
	fr := x.f.add(root, roleFrame, "Brave", []int{stShowing, stActive})
	x.f.add(fr, rolePanel, "toolbar", []int{stShowing, stEnabled}) // chrome only, no document
	x.setWindow(platform.Window{ID: "w6", App: "brave-browser", PID: 600})
	_, err := x.a.Focused(bg())
	wantErr(t, err, ErrNoAccessibilityTree)
	res, err := x.a.Actionable(bg(), platform.ActionableQuery{})
	wantErr(t, err, ErrNoAccessibilityTree)
	if len(res.Elements) != 0 {
		t.Error("elements from nothing")
	}
	c, err := x.a.CheckActive(bg())
	if err != nil || !c.OnBus || !c.Chromium || c.Document || c.Err == nil || c.Toolkit != "Chromium" {
		t.Fatalf("CheckActive = %+v, %v", c, err)
	}

	// With the page exposed (flag on) it works.
	doc := x.f.add(fr, roleDocWeb, "Teams", []int{stShowing, stEnabled}, "Text")
	x.f.add(doc, rolePushButton, "Join", []int{stShowing, stEnabled}, "Action")
	res, err = x.a.Actionable(bg(), platform.ActionableQuery{})
	if err != nil || len(res.Elements) != 1 || res.Elements[0].Name != "Join" {
		t.Fatalf("with page: %+v %v", res, err)
	}
	c, err = x.a.CheckActive(bg())
	if err != nil || !c.Document || c.Err != nil || c.Frames != 1 {
		t.Fatalf("CheckActive = %+v, %v", c, err)
	}
}

func TestNoTreeAppWithoutWindows(t *testing.T) {
	x := newFixture(t, nil)
	x.f.addApp(":1.70", "dolphin", "Qt", 700, unitUTF16)
	x.setWindow(platform.Window{ID: "w7", App: "org.kde.dolphin", PID: 700})
	_, err := x.a.Focused(bg())
	wantErr(t, err, ErrNoAccessibilityTree)
	var nt *NoTreeError
	if !errors.As(err, &nt) || nt.Chromium {
		t.Fatalf("err = %v", err)
	}
}

// ---- the session switch ----

func TestEnabledSwitchRestored(t *testing.T) {
	x := newFixture(t, nil)
	x.kate()
	if _, err := x.a.Focused(bg()); err != nil {
		t.Fatal(err)
	}
	if !x.f.enabled || !reflect.DeepEqual(x.f.setCalls, []bool{true}) {
		t.Fatalf("enabled = %v, calls = %v", x.f.enabled, x.f.setCalls)
	}
	if err := x.a.Close(); err != nil {
		t.Fatal(err)
	}
	if x.f.enabled || !reflect.DeepEqual(x.f.setCalls, []bool{true, false}) {
		t.Fatalf("after close: enabled = %v, calls = %v", x.f.enabled, x.f.setCalls)
	}
}

func TestEnabledSwitchLeftAloneWhenAlreadyOn(t *testing.T) {
	x := newFixture(t, nil)
	x.f.enabled = true
	x.kate()
	_, _ = x.a.Focused(bg())
	_ = x.a.Close()
	if len(x.f.setCalls) != 0 || !x.f.enabled {
		t.Fatalf("calls = %v, enabled = %v", x.f.setCalls, x.f.enabled)
	}
}

func TestEnabledSwitchOff(t *testing.T) {
	x := newFixture(t, func(o *AtspiOptions) { o.Mode = AccessibilityOff })
	x.kate()
	_, _ = x.a.Focused(bg())
	_ = x.a.Close()
	if len(x.f.setCalls) != 0 || x.f.enabled {
		t.Fatalf("mode off touched the switch: %v", x.f.setCalls)
	}
}

func TestLazyConnect(t *testing.T) {
	x := newFixture(t, nil)
	if x.f.dials != 0 {
		t.Fatal("dialled at construction")
	}
	_ = x.a.Close()
	if x.f.dials != 0 || len(x.f.setCalls) != 0 {
		t.Fatal("Close without use touched the bus")
	}
}

func TestOnlyReadOnlyCallsWhileObserving(t *testing.T) {
	// Observing (Focused, Actionable, Element) never calls a method that
	// changes anything or reads text.
	x := newFixture(t, nil)
	buildToolbar(x)
	_, _ = x.a.Focused(bg())
	_, _ = x.a.Actionable(bg(), platform.ActionableQuery{})
	for _, c := range x.f.calls {
		for _, bad := range []string{"GetText", "SetCaret", "InsertText", "DeleteText", "DoAction", "GrabFocus", "SetSelection", "AddSelection"} {
			if strings.Contains(c, bad) {
				t.Errorf("observation called %s", c)
			}
		}
	}
}
