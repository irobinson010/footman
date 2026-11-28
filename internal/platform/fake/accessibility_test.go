package fake_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
)

const textCaps = platform.CapText | platform.CapEditableText | platform.CapComponent

func newA11y(t *testing.T) (platform.Accessibility, *fake.Accessibility) {
	t.Helper()
	p := newPlatform(t)
	acc, ok := p.(platform.Accessibility)
	if !ok {
		t.Fatal("the fake platform does not implement platform.Accessibility")
	}
	return acc, p.(*fake.Platform).A11y
}

func editor(a *fake.Accessibility, text string) platform.ElementRef {
	return a.Add(fake.ElementSpec{
		App: "org.kde.kate", Window: "w1", Role: platform.RoleTextArea, Name: "Editor", Caps: textCaps,
		States: platform.StateEditable | platform.StateMultiLine | platform.StateShowing | platform.StateEnabled,
		Text:   text,
	})
}

func TestReadSelectInsertUndo(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	ref := editor(a, "the brown fox")
	a.SetFocus(ref)

	// Read.
	n, err := acc.TextLen(ctx, ref)
	if err != nil || n != 13 {
		t.Fatalf("TextLen = %d, %v", n, err)
	}
	got, err := acc.ReadText(ctx, ref, platform.TextRange{Start: 4, End: 9})
	if err != nil || got != "brown" {
		t.Fatalf("ReadText = %q, %v", got, err)
	}

	// Select.
	if err := acc.SetSelection(ctx, ref, platform.TextRange{Start: 4, End: 9}); err != nil {
		t.Fatal(err)
	}
	sel, ok, err := acc.Selection(ctx, ref)
	if err != nil || !ok || sel != (platform.TextRange{Start: 4, End: 9}) {
		t.Fatalf("Selection = %v, %v, %v", sel, ok, err)
	}
	if c, _ := acc.Caret(ctx, ref); c != 9 {
		t.Fatalf("caret after SetSelection = %d, want 9", c)
	}

	// Replace by the direct path: delete the selection, insert the new word.
	if err := acc.DeleteText(ctx, ref, sel); err != nil {
		t.Fatal(err)
	}
	if err := acc.InsertText(ctx, ref, 4, "red"); err != nil {
		t.Fatal(err)
	}
	if got := a.TextOf(ref); got != "the red fox" {
		t.Fatalf("text = %q", got)
	}
	if _, ok, _ := acc.Selection(ctx, ref); ok {
		t.Fatal("selection survived the delete")
	}

	// The app's own undo steps back through both edits.
	if !a.Undo(ref) || a.TextOf(ref) != "the  fox" {
		t.Fatalf("after first undo: %q", a.TextOf(ref))
	}
	if !a.Undo(ref) || a.TextOf(ref) != "the brown fox" {
		t.Fatalf("after second undo: %q", a.TextOf(ref))
	}
	if sel, ok := a.SelectionOf(ref); !ok || sel != (platform.TextRange{Start: 4, End: 9}) {
		t.Fatalf("undo did not restore the selection: %v %v", sel, ok)
	}
	if a.Undo(ref) {
		t.Fatal("undo past the start")
	}

	want := []string{"TextLen e1", "ReadText e1 [4,9)", "SetSelection e1 [4,9)", "Caret e1", "Selection e1"}
	if got := a.Calls(); !reflect.DeepEqual(got[:2], want[:2]) {
		t.Fatalf("calls = %q", got)
	}
}

func TestEditsWithoutUndoStack(t *testing.T) {
	acc, a := newA11y(t)
	a.NoUndo = true
	ref := editor(a, "abc")
	if err := acc.InsertText(context.Background(), ref, 3, "d"); err != nil {
		t.Fatal(err)
	}
	if a.Undo(ref) || a.TextOf(ref) != "abcd" {
		t.Fatal("an edit bypassing the undo stack must not be undoable")
	}
}

func TestOffsetsAreRunes(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	ref := editor(a, "a😀é!") // 4 runes, 5 UTF-16 units, 8 bytes
	if n, _ := acc.TextLen(ctx, ref); n != 4 {
		t.Fatalf("TextLen = %d, want 4 runes", n)
	}
	if got, err := acc.ReadText(ctx, ref, platform.TextRange{Start: 1, End: 3}); err != nil || got != "😀é" {
		t.Fatalf("ReadText = %q, %v", got, err)
	}
	if err := acc.InsertText(ctx, ref, 2, "-"); err != nil || a.TextOf(ref) != "a😀-é!" {
		t.Fatalf("InsertText: %q, %v", a.TextOf(ref), err)
	}
	for _, r := range []platform.TextRange{{Start: 0, End: 6}, {Start: -1, End: 2}, {Start: 3, End: 2}} {
		if _, err := acc.ReadText(ctx, ref, r); !errors.Is(err, platform.ErrRange) {
			t.Errorf("ReadText(%v) err = %v, want ErrRange", r, err)
		}
	}
	if err := acc.SetCaret(ctx, ref, 6); !errors.Is(err, platform.ErrRange) {
		t.Errorf("SetCaret past the end: %v", err)
	}
	if err := acc.InsertText(ctx, ref, 9, "x"); !errors.Is(err, platform.ErrRange) {
		t.Errorf("InsertText past the end: %v", err)
	}
}

func TestInsertAndDeleteMoveCaretAndSelection(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	ref := editor(a, "0123456789")
	_ = acc.SetSelection(ctx, ref, platform.TextRange{Start: 4, End: 8})
	_ = acc.InsertText(ctx, ref, 2, "ab") // before the selection: shifts it right
	if sel, _ := a.SelectionOf(ref); sel != (platform.TextRange{Start: 6, End: 10}) || a.CaretOf(ref) != 10 {
		t.Fatalf("after insert: sel=%v caret=%d", sel, a.CaretOf(ref))
	}
	_ = acc.DeleteText(ctx, ref, platform.TextRange{Start: 0, End: 4}) // before it: shifts left
	if sel, _ := a.SelectionOf(ref); sel != (platform.TextRange{Start: 2, End: 6}) || a.CaretOf(ref) != 6 {
		t.Fatalf("after delete: sel=%v caret=%d", sel, a.CaretOf(ref))
	}
	_ = acc.DeleteText(ctx, ref, platform.TextRange{Start: 1, End: 7}) // covers it: selection gone
	if _, ok := a.SelectionOf(ref); ok || a.CaretOf(ref) != 1 {
		t.Fatalf("after covering delete: caret=%d", a.CaretOf(ref))
	}
}

func TestCapabilitiesAreHonored(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	btn := a.Add(fake.ElementSpec{Role: platform.RoleButton, Name: "Send", Caps: platform.CapAction | platform.CapComponent, Actions: []string{"click"}})
	ro := a.Add(fake.ElementSpec{Role: platform.RoleText, Caps: platform.CapText, Text: "read only"})
	flag := a.Add(fake.ElementSpec{Role: platform.RoleTextField, Caps: platform.CapText | platform.CapEditableText, States: platform.StateEditable | platform.StateReadOnly, Text: "locked"})

	if _, err := acc.TextLen(ctx, btn); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("TextLen on a button: %v", err)
	}
	if err := acc.InsertText(ctx, ro, 0, "x"); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("InsertText on a CapText-only element: %v", err)
	}
	if err := acc.DeleteText(ctx, flag, platform.TextRange{Start: 0, End: 1}); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("DeleteText on a read-only field: %v", err)
	}
	if err := acc.Do(ctx, ro, "click"); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("Do without CapAction: %v", err)
	}
	if err := acc.Focus(ctx, a.Add(fake.ElementSpec{Role: platform.RoleText})); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("Focus without CapComponent: %v", err)
	}
	if names, err := acc.Actions(ctx, btn); err != nil || !reflect.DeepEqual(names, []string{"click"}) {
		t.Errorf("Actions = %v, %v", names, err)
	}
	if err := acc.Do(ctx, btn, "click"); err != nil {
		t.Errorf("Do click: %v", err)
	}
	if err := acc.Do(ctx, btn, "explode"); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("Do of an unknown action: %v", err)
	}
	if err := acc.ScrollTo(ctx, btn); err != nil {
		t.Errorf("ScrollTo: %v", err)
	}
}

func TestStaleRefIsNotFound(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	ref := editor(a, "text")
	a.SetFocus(ref)
	a.Remove(ref)
	r := platform.TextRange{Start: 0, End: 1}
	checks := map[string]error{}
	_, checks["Element"] = acc.Element(ctx, ref)
	_, checks["TextLen"] = acc.TextLen(ctx, ref)
	_, checks["ReadText"] = acc.ReadText(ctx, ref, r)
	_, _, checks["TextAt"] = acc.TextAt(ctx, ref, 0, platform.GranWord)
	_, checks["Caret"] = acc.Caret(ctx, ref)
	checks["SetCaret"] = acc.SetCaret(ctx, ref, 0)
	_, _, checks["Selection"] = acc.Selection(ctx, ref)
	checks["SetSelection"] = acc.SetSelection(ctx, ref, r)
	checks["ScrollTextIntoView"] = acc.ScrollTextIntoView(ctx, ref, r)
	checks["InsertText"] = acc.InsertText(ctx, ref, 0, "x")
	checks["DeleteText"] = acc.DeleteText(ctx, ref, r)
	_, checks["Actions"] = acc.Actions(ctx, ref)
	checks["Do"] = acc.Do(ctx, ref, "click")
	checks["Focus"] = acc.Focus(ctx, ref)
	checks["ScrollTo"] = acc.ScrollTo(ctx, ref)
	for op, err := range checks {
		if !errors.Is(err, platform.ErrNotFound) {
			t.Errorf("%s on a removed element: %v, want ErrNotFound", op, err)
		}
	}
	if _, err := acc.Focused(ctx); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("Focused after the focused element went: %v", err)
	}
	if again := editor(a, "text"); again == ref {
		t.Error("a removed ref was reused")
	}
}

func TestSensitiveElementsAreNeverRead(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	pw := a.Add(fake.ElementSpec{App: "org.kde.kate", Window: "w1", Role: platform.RolePassword, Name: "Password", Caps: textCaps | platform.CapAction,
		States: platform.StateEditable | platform.StateShowing | platform.StateEnabled, Text: "hunter2", Actions: []string{"click"}})
	named := a.Add(fake.ElementSpec{Window: "w1", Role: platform.RoleTextField, Name: "API key", Sensitive: true, Caps: textCaps,
		States: platform.StateEditable | platform.StateShowing | platform.StateEnabled, Text: "sk-1"})
	a.ActivateWindow("w1", "org.kde.kate")
	a.SetFocus(pw)

	e, err := acc.Focused(ctx)
	if err != nil || !e.Sensitive || e.Name != "" || e.Role != platform.RolePassword {
		t.Fatalf("Focused = %+v, %v; want sensitive with no name", e, err)
	}
	if e2, _ := acc.Element(ctx, named); !e2.Sensitive || e2.Name != "" {
		t.Errorf("Element = %+v", e2)
	}
	for _, ref := range []platform.ElementRef{pw, named} {
		r := platform.TextRange{Start: 0, End: 1}
		errs := []error{
			func() error { _, err := acc.TextLen(ctx, ref); return err }(),
			func() error { _, err := acc.ReadText(ctx, ref, r); return err }(),
			func() error { _, _, err := acc.TextAt(ctx, ref, 0, platform.GranChar); return err }(),
			func() error { _, err := acc.Caret(ctx, ref); return err }(),
			acc.SetCaret(ctx, ref, 0),
			acc.SetSelection(ctx, ref, r),
			acc.InsertText(ctx, ref, 0, "x"),
			acc.DeleteText(ctx, ref, r),
			acc.Do(ctx, ref, "click"),
			acc.Focus(ctx, ref),
			acc.ScrollTo(ctx, ref),
			a.Click(ctx, ref),
		}
		for i, err := range errs {
			if !errors.Is(err, platform.ErrSensitive) {
				t.Errorf("op %d on %s: %v, want ErrSensitive", i, ref, err)
			}
		}
	}
	if a.TextOf(pw) != "hunter2" {
		t.Error("a refused edit changed the password text")
	}
	res, err := acc.Actionable(ctx, platform.ActionableQuery{})
	if err != nil || len(res.Elements) != 0 {
		t.Errorf("Actionable listed sensitive elements: %+v, %v", res, err)
	}
}

func TestActionable(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	shown := platform.StateShowing | platform.StateEnabled
	add := func(window string, role platform.Role, name string, st platform.State) platform.ElementRef {
		return a.Add(fake.ElementSpec{App: "org.mozilla.firefox", Window: window, Role: role, Name: name, States: st, Caps: platform.CapAction | platform.CapComponent,
			Bounds: platform.Rect{X: 1, Y: 2, W: 30, H: 10}, WindowBounds: platform.Rect{X: 100, Y: 100, W: 800, H: 600}})
	}
	add("w1", platform.RoleButton, "Send", shown)
	add("w1", platform.RoleLink, "Next", shown)
	add("w1", platform.RoleText, "Just a label", shown)             // not actionable
	add("w1", platform.RoleButton, "Hidden", platform.StateEnabled) // not showing
	add("w1", platform.RoleButton, "Disabled", platform.StateShowing)
	add("w2", platform.RoleButton, "Other window", shown)
	add("w1", platform.RoleTab, "Third", shown)
	a.ActivateWindow("w1", "org.mozilla.firefox")

	res, err := acc.Actionable(ctx, platform.ActionableQuery{})
	if err != nil || res.Truncated {
		t.Fatalf("Actionable = %+v, %v", res, err)
	}
	var names []string
	for _, e := range res.Elements {
		names = append(names, e.Name)
		if e.Bounds.Empty() || e.WindowBounds.Empty() || e.Window != "w1" {
			t.Errorf("element lost its geometry or window: %+v", e)
		}
	}
	if want := []string{"Send", "Next", "Third"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}

	// Size bound.
	res, _ = acc.Actionable(ctx, platform.ActionableQuery{Max: 2})
	if len(res.Elements) != 2 || !res.Truncated {
		t.Fatalf("Max 2: %d elements, truncated=%v", len(res.Elements), res.Truncated)
	}
	// Time bound, in virtual time.
	a.Cost = 100 * time.Millisecond
	res, _ = acc.Actionable(ctx, platform.ActionableQuery{Timeout: 250 * time.Millisecond})
	if len(res.Elements) != 2 || !res.Truncated {
		t.Fatalf("Timeout: %d elements, truncated=%v", len(res.Elements), res.Truncated)
	}
}

func TestSubscribeSeesFocusAndWindowOnly(t *testing.T) {
	acc, a := newA11y(t)
	ctx, cancel := context.WithCancel(context.Background())
	events, err := acc.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	field := editor(a, "hello")
	other := a.Add(fake.ElementSpec{App: "org.kde.konsole", Window: "w2", Role: platform.RoleTerminal, Caps: platform.CapText})

	a.SetFocus(field)
	a.SetText(field, "typed text")                                         // no event
	_ = acc.InsertText(ctx, field, 0, "x")                                 // no event
	_ = acc.SetSelection(ctx, field, platform.TextRange{Start: 0, End: 2}) // no event
	a.ActivateWindow("w2", "org.kde.konsole")
	_ = acc.Focus(ctx, other) // other lacks CapComponent: refused, no event

	got := []platform.AccessibilityEvent{<-events, <-events}
	if got[0].Kind != platform.EventFocus || got[0].Element.Ref != field || !got[0].Element.States.Has(platform.StateFocused) || got[0].At.IsZero() {
		t.Errorf("event 0 = %+v", got[0])
	}
	if got[1].Kind != platform.EventWindow || got[1].Window != "w2" || got[1].App != "org.kde.konsole" {
		t.Errorf("event 1 = %+v", got[1])
	}
	select {
	case ev := <-events:
		t.Fatalf("unexpected event %+v (text and caret changes must not be reported)", ev)
	default:
	}
	cancel()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("event after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("channel not closed when the context ended")
	}
}

func TestTextAtGranularity(t *testing.T) {
	acc, a := newA11y(t)
	ctx := context.Background()
	ref := editor(a, "Hello there. How are you?\nFine, thanks!\n\nNew paragraph.")
	for _, c := range []struct {
		off  int
		g    platform.Granularity
		want string
	}{
		{1, platform.GranChar, "e"},
		{7, platform.GranWord, "there"},
		{5, platform.GranWord, " "},
		{15, platform.GranSentence, "How are you?\n"},
		{2, platform.GranSentence, "Hello there. "},
		{30, platform.GranLine, "Fine, thanks!\n"},
		{45, platform.GranParagraph, "New paragraph."},
		{3, platform.GranParagraph, "Hello there. How are you?\nFine, thanks!\n\n"},
	} {
		got, r, err := acc.TextAt(ctx, ref, c.off, c.g)
		if err != nil || got != c.want {
			t.Errorf("TextAt(%d, %d) = %q, %v; want %q", c.off, c.g, got, err, c.want)
			continue
		}
		if back, _ := acc.ReadText(ctx, ref, r); back != got || c.off < r.Start || c.off >= r.End {
			t.Errorf("TextAt(%d, %d) range %v does not match", c.off, c.g, r)
		}
	}
	if _, _, err := acc.TextAt(ctx, ref, 999, platform.GranWord); !errors.Is(err, platform.ErrRange) {
		t.Errorf("TextAt past the end: %v", err)
	}
}

func TestPlatformOptionalInterfacesAndFailures(t *testing.T) {
	p := newPlatform(t)
	a := p.(*fake.Platform).A11y
	ref := editor(a, "x")
	pc, ok := p.(platform.PointerClick)
	if !ok {
		t.Fatal("fake platform lacks PointerClick")
	}
	ctx := context.Background()
	if err := pc.Click(ctx, ref); err != nil {
		t.Errorf("Click: %v", err)
	}
	a.NoPointer = true
	if err := pc.Click(ctx, ref); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("Click without a pointer grant: %v", err)
	}
	down := errors.New("accessibility service is down")
	a.Err = down
	acc := p.(platform.Accessibility)
	if _, err := acc.Focused(ctx); !errors.Is(err, down) {
		t.Errorf("Err not returned: %v", err)
	}
	if _, err := acc.TextLen(ctx, ref); !errors.Is(err, down) {
		t.Errorf("Err not returned: %v", err)
	}
	a.Err = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := acc.TextLen(cctx, ref); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled context was ignored: %v", err)
	}
}
