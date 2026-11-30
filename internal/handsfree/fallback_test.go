package handsfree_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

// appSim is a text app that exposes nothing to accessibility: a document, a
// caret, select all, copy, and typing. It is the Input, the key sender and the
// terminal check of one fake desktop.
type appSim struct {
	cb       *fake.Clipboard
	doc      []rune
	caret    int
	selAll   bool
	keys     []string
	terminal bool
	failKey  string // a chord whose press errors
	failPast error
	onKey    func(combo string)
}

func (a *appSim) Hotkeys(context.Context, []string) (<-chan platform.HotkeyEvent, error) {
	return nil, nil
}

func (a *appSim) put(text string) {
	if a.selAll {
		a.doc, a.caret, a.selAll = nil, 0, false
	}
	rs := []rune(text)
	a.doc = slices.Insert(a.doc, a.caret, rs...)
	a.caret += len(rs)
}

func (a *appSim) Type(_ context.Context, text string) error { a.put(text); return nil }

func (a *appSim) Paste(_ context.Context, text string) error {
	if a.failPast != nil {
		return a.failPast
	}
	a.put(text)
	return nil
}

func (a *appSim) FocusedTerminal(context.Context) bool { return a.terminal }
func (a *appSim) Backspace(_ context.Context, n int) error {
	for range n {
		_ = a.Key(context.Background(), "Backspace")
	}
	return nil
}

func (a *appSim) Key(ctx context.Context, combo string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.failKey != "" && strings.EqualFold(a.failKey, combo) {
		return errors.New("key failed")
	}
	a.keys = append(a.keys, combo)
	if a.onKey != nil {
		a.onKey(combo)
	}
	switch strings.ToLower(combo) {
	case "left":
		a.selAll = false
		a.caret = max(0, a.caret-1)
	case "right":
		if a.selAll {
			a.caret = len(a.doc)
		} else {
			a.caret = min(len(a.doc), a.caret+1)
		}
		a.selAll = false
	case "backspace":
		if a.selAll {
			a.doc, a.caret, a.selAll = nil, 0, false
		} else if a.caret > 0 {
			a.doc = slices.Delete(a.doc, a.caret-1, a.caret)
			a.caret--
		}
	case "ctrl+a":
		a.selAll = true
	case "ctrl+c":
		if a.selAll {
			_ = a.cb.WriteText(context.Background(), string(a.doc))
		}
	case "ctrl+end":
		a.caret, a.selAll = len(a.doc), false
	case "ctrl+home":
		a.caret, a.selAll = 0, false
	}
	return nil
}

func (a *appSim) text() string { return string(a.doc) }

type fbRig struct {
	t    *testing.T
	app  *appSim
	cb   *fake.Clipboard
	f    *handsfree.Fallback
	env  handsfree.FallbackEnv
	now  time.Time
	ask  []handsfree.Confirmation
	yes  bool
	wins *fake.Windows
}

func newFB(t *testing.T, appID string) *fbRig {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cb := p.Clipboard().(*fake.Clipboard)
	app := &appSim{cb: cb}
	wins := p.Windows().(*fake.Windows)
	wins.Set([]platform.Window{{ID: "w1", App: appID, Title: "notes - " + appID}, {ID: "w2", App: "other", Title: "Other"}}, "w1")
	r := &fbRig{t: t, app: app, cb: cb, f: handsfree.NewFallback(), now: time.Unix(1_700_000_000, 0), yes: true, wins: wins}
	r.env = handsfree.FallbackEnv{
		Windows: wins, Input: app, Clipboard: cb,
		Guard:      testGuard{},
		IsTerminal: func(app, role string) bool { return app == "konsole" || role == "terminal" },
		Deny:       handsfree.NewDenyList(handsfree.DefaultDeny),
		Now:        func() time.Time { return r.now },
		Sleep:      func(context.Context, time.Duration) error { return nil },
		Insert:     func(ctx context.Context, s string) error { return app.Type(ctx, s) },
		Confirm: func(_ context.Context, c handsfree.Confirmation) (bool, error) {
			r.ask = append(r.ask, c)
			return r.yes, nil
		},
	}
	return r
}

type testGuard struct{}

func (testGuard) SensitiveElement(app, role, name string) bool {
	return strings.Contains(strings.ToLower(name), "password")
}
func (testGuard) SensitiveWindow(app, title string) bool { return app == "keepassxc" }

// typed simulates dictation typing text and noting it.
func (r *fbRig) typed(text string) {
	r.t.Helper()
	if err := r.app.Type(context.Background(), text); err != nil {
		r.t.Fatal(err)
	}
	r.f.Note(text, "w1", r.now)
}

func (r *fbRig) do(cmd handsfree.Command) handsfree.FallbackReply {
	r.t.Helper()
	rep, err := r.f.Do(context.Background(), r.env, cmd)
	if err != nil {
		r.t.Fatalf("Do: %v", err)
	}
	return rep
}

func phrase(op handsfree.Op, p, text string) handsfree.Command {
	return handsfree.Command{Op: op, Target: handsfree.Target{Kind: handsfree.TargetPhrase, Phrase: p}, Text: text}
}

func TestRecordReplaceInLastTyped(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("Dear Sam, thanks for the brown fox. ")
	r.typed("See you soon.")
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if rep.Refused || rep.Rung != handsfree.FallbackRecord {
		t.Fatalf("reply = %+v", rep)
	}
	if got, want := r.app.text(), "Dear Sam, thanks for the red fox. See you soon."; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if r.app.caret != len(r.app.doc) {
		t.Errorf("caret moved to %d of %d", r.app.caret, len(r.app.doc))
	}
	if r.cb.Restores() != 0 {
		t.Error("the record rung touched the clipboard")
	}
	// The record follows the edit, so a second edit works, and put it back
	// returns the first.
	if rep = r.do(phrase(handsfree.OpReplace, "soon", "later")); rep.Refused {
		t.Fatalf("second replace: %+v", rep)
	}
	if got := r.app.text(); !strings.HasSuffix(got, "See you later.") {
		t.Errorf("text = %q", got)
	}
	if rep = r.do(handsfree.Command{Op: handsfree.OpPutBack}); rep.Refused || rep.Say != "Put it back." {
		t.Fatalf("put back: %+v", rep)
	}
	if got, want := r.app.text(), "Dear Sam, thanks for the red fox. See you soon."; got != want {
		t.Errorf("after put back = %q, want %q", got, want)
	}
}

func TestRecordThatAndDelete(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("First line. ")
	r.typed("A mistake.")
	that := handsfree.Command{Op: handsfree.OpReplace, Target: handsfree.Target{Kind: handsfree.TargetSelection}, Text: "Fixed."}
	if rep := r.do(that); rep.Refused || rep.Rung != handsfree.FallbackRecord {
		t.Fatalf("reply = %+v", rep)
	}
	if got := r.app.text(); got != "First line. Fixed." {
		t.Errorf("text = %q", got)
	}
	del := handsfree.Command{Op: handsfree.OpDelete, Target: handsfree.Target{Kind: handsfree.TargetSelection}}
	if rep := r.do(del); rep.Refused {
		t.Fatalf("delete: %+v", rep)
	}
	if got := strings.TrimSpace(r.app.text()); got != "First line." {
		t.Errorf("text = %q", got)
	}
}

func TestRecordInsertAfter(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("Thanks for coming. Bye.")
	if rep := r.do(phrase(handsfree.OpInsertAfter, "coming", "again")); rep.Refused {
		t.Fatalf("reply = %+v", rep)
	}
	if got := r.app.text(); !strings.Contains(got, "coming again") || !strings.HasSuffix(got, "Bye.") {
		t.Errorf("text = %q", got)
	}
}

func TestRecordInvalidation(t *testing.T) {
	cases := map[string]func(r *fbRig){
		"window changed": func(r *fbRig) { r.wins.Set([]platform.Window{{ID: "w2", App: "other"}}, "w2") },
		"quiet period":   func(r *fbRig) { r.now = r.now.Add(handsfree.DefaultRecordTTL + time.Second) },
		"invalidated":    func(r *fbRig) { r.f.Invalidate() },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := newFB(t, "someapp")
			r.typed("the brown fox")
			mutate(r)
			rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
			if !rep.Refused || r.app.text() != "the brown fox" || len(r.app.keys) != 0 {
				t.Errorf("reply = %+v, text %q, keys %v", rep, r.app.text(), r.app.keys)
			}
			if !strings.Contains(rep.Say, "can't see the text") {
				t.Errorf("say = %q", rep.Say)
			}
		})
	}
}

func TestRecordScratch(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("keep this. ")
	r.typed("drop this.")
	r.f.Scratch() // "scratch that" took the last one off the screen
	if _, ok := r.f.Typed("w1", r.now, 0); !ok {
		t.Fatal("record lost")
	}
	if rep := r.do(phrase(handsfree.OpReplace, "drop", "x")); !rep.Refused {
		t.Errorf("replaced scratched text: %+v", rep)
	}
}

func TestRecordTooFarAndAccents(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("brown " + strings.Repeat("word ", 40))
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || !strings.Contains(rep.Say, "too far back") {
		t.Errorf("reply = %+v", rep)
	}
	r2 := newFB(t, "someapp")
	r2.typed("café brown")
	if rep := r2.do(phrase(handsfree.OpReplace, "caf", "x")); !rep.Refused {
		t.Errorf("accent: %+v", rep)
	}
	r3 := newFB(t, "someapp")
	r3.typed("é brown fox")
	if rep := r3.do(phrase(handsfree.OpReplace, "brown", "red")); rep.Refused || !strings.Contains(r3.app.text(), "red fox") {
		t.Errorf("accent before the edit should not matter: %+v %q", rep, r3.app.text())
	}
}

func TestRecordKeyErrorDropsRecord(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("the brown fox")
	r.app.failKey = "Left"
	if _, err := r.f.Do(context.Background(), r.env, phrase(handsfree.OpReplace, "brown", "red")); err == nil {
		t.Fatal("no error")
	}
	if _, ok := r.f.Typed("w1", r.now, 0); ok {
		t.Error("record kept after a half edit")
	}
}

func TestRecordDestructiveAsks(t *testing.T) {
	r := newFB(t, "someapp")
	r.env.Edit.LargeEdit = 10
	r.typed("start " + strings.Repeat("long ", 20) + "end")
	r.yes = false
	del := handsfree.Command{Op: handsfree.OpDelete, Target: handsfree.Target{Kind: handsfree.TargetSelection}}
	if rep := r.do(del); !rep.Refused || len(r.ask) != 1 {
		t.Fatalf("reply %+v, asked %d", rep, len(r.ask))
	}
	if len(r.app.keys) != 0 {
		t.Errorf("keys pressed after a no: %v", r.app.keys)
	}
}

func TestRefusals(t *testing.T) {
	t.Run("terminal", func(t *testing.T) {
		r := newFB(t, "konsole")
		r.typed("brown")
		for _, cmd := range []handsfree.Command{
			phrase(handsfree.OpReplace, "brown", "red"),
			{Op: handsfree.OpGoto, Target: handsfree.Target{Kind: handsfree.TargetAll}},
			{Op: handsfree.OpPutBack},
		} {
			if rep := r.do(cmd); !rep.Refused || !strings.Contains(rep.Say, "terminal") {
				t.Errorf("%v: %+v", cmd.Op, rep)
			}
		}
		if len(r.app.keys) != 0 || r.app.text() != "brown" {
			t.Errorf("keys %v, text %q", r.app.keys, r.app.text())
		}
	})
	t.Run("terminal by input report", func(t *testing.T) {
		r := newFB(t, "someapp")
		r.typed("brown")
		r.app.terminal = true
		if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused {
			t.Errorf("%+v", rep)
		}
	})
	t.Run("sensitive app", func(t *testing.T) {
		r := newFB(t, "keepassxc")
		r.typed("brown")
		if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || len(r.app.keys) != 0 {
			t.Errorf("%+v keys %v", rep, r.app.keys)
		}
	})
	t.Run("a button has focus", func(t *testing.T) {
		r := newFB(t, "org.kde.kate")
		p, err := fake.New(registry.Map{"root": t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		btn := p.A11y.Add(fake.ElementSpec{App: "kate", Role: platform.RoleButton, Name: "OK",
			States: platform.StateFocusable, Caps: platform.CapAction})
		p.A11y.SetFocus(btn)
		r.env.A11y = p
		if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || len(r.app.keys) != 0 {
			t.Errorf("%+v keys %v", rep, r.app.keys)
		}
	})
	t.Run("sensitive field", func(t *testing.T) {
		r := newFB(t, "someapp")
		r.typed("brown")
		r.env.A11y = a11yPassword(t)
		if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || !strings.Contains(rep.Say, "password") || len(r.app.keys) != 0 {
			t.Errorf("%+v", rep)
		}
	})
}

func a11yPassword(t *testing.T) platform.Accessibility {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ref := p.A11y.Add(fake.ElementSpec{App: "someapp", Role: platform.RolePassword, Name: "Password",
		States: platform.StateEditable | platform.StateFocusable, Caps: platform.CapText})
	p.A11y.SetFocus(ref)
	return p
}

func TestRecipes(t *testing.T) {
	r := newFB(t, "org.kde.kate")
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if rep.Refused || rep.Rung != handsfree.FallbackRecipe || !strings.Contains(rep.Say, "Kate") {
		t.Fatalf("reply = %+v", rep)
	}
	want := []string{"Ctrl+R", "Tab", "Enter", "Escape"}
	if !slices.Equal(r.app.keys, want) {
		t.Errorf("keys = %v, want %v", r.app.keys, want)
	}
	if got := r.app.text(); got != "brownred" {
		// The phrases are typed into the dialog: find, then replace.
		t.Errorf("typed text = %q", got)
	}
}

func TestRecipeUnknownAppAndAll(t *testing.T) {
	r := newFB(t, "mystery")
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused {
		t.Errorf("unknown app: %+v", rep)
	}
	r = newFB(t, "brave-browser")
	cmd := phrase(handsfree.OpReplace, "brown", "red")
	if rep := r.do(cmd); !rep.Refused {
		t.Errorf("Brave has no replace recipe: %+v", rep)
	}
	find := phrase(handsfree.OpFind, "brown", "")
	if rep := r.do(find); rep.Refused || rep.Rung != handsfree.FallbackRecipe {
		t.Errorf("Brave find: %+v", rep)
	}
	if !slices.Equal(r.app.keys, []string{"Ctrl+F", "Enter", "Escape"}) {
		t.Errorf("keys = %v", r.app.keys)
	}
	r = newFB(t, "code")
	r.env.Config.Recipes = nil
	all := cmd
	all.All = true
	if rep := r.do(all); rep.Refused || !slices.Contains(r.app.keys, "Ctrl+Alt+Enter") {
		t.Errorf("replace all: %+v keys %v", rep, r.app.keys)
	}
}

func TestRecipeErrorClosesDialog(t *testing.T) {
	r := newFB(t, "org.kde.kate")
	r.app.failKey = "Tab"
	if _, err := r.f.Do(context.Background(), r.env, phrase(handsfree.OpReplace, "a", "b")); err == nil {
		t.Fatal("no error")
	}
	if got := r.app.keys[len(r.app.keys)-1]; got != "Escape" {
		t.Errorf("keys = %v, want a closing Escape", r.app.keys)
	}
}

func TestParseRecipes(t *testing.T) {
	deny := handsfree.NewDenyList(handsfree.DefaultDeny)
	if _, err := handsfree.ParseRecipes([]byte(`{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"key":"Ctrl+F"},{"type":"{find}"}]}]}`), deny); err != nil {
		t.Errorf("valid: %v", err)
	}
	bad := map[string]string{
		"deny":        `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"key":"Ctrl+Alt+Delete"},{"type":"{find}"}]}]}`,
		"both":        `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"key":"Tab","type":"{find}"}]}]}`,
		"placeholder": `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"type":"{find}{oops}"}]}]}`,
		"never types": `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"key":"Ctrl+F"}]}]}`,
		"newline":     `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"type":"{find}\n"}]}]}`,
		"no replace":  `{"version":1,"apps":[{"id":"x","match":["x"],"replace":[{"type":"{find}"}]}]}`,
		"version":     `{"version":2,"apps":[]}`,
		"unknown":     `{"version":1,"apps":[],"surprise":true}`,
		"dup":         `{"version":1,"apps":[{"id":"x","match":["x"]},{"id":"X","match":["y"]}]}`,
		"chord":       `{"version":1,"apps":[{"id":"x","match":["x"],"find":[{"key":"Ctrl+F then Tab"},{"type":"{find}"}]}]}`,
	}
	for name, src := range bad {
		if _, err := handsfree.ParseRecipes([]byte(src), deny); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGoldenRecipes(t *testing.T) {
	rs := handsfree.DefaultRecipes()
	kate, ok := rs.For("org.kde.kate")
	if !ok || !kate.PlainText || len(kate.Replace) == 0 || kate.Replace[0].Key != "Ctrl+R" {
		t.Errorf("kate = %+v", kate)
	}
	brave, ok := rs.For("brave-browser")
	if !ok || brave.PlainText || len(brave.Replace) != 0 || len(brave.Find) == 0 {
		t.Errorf("brave = %+v", brave)
	}
	if lo, ok := rs.For("libreoffice-writer"); ok {
		t.Errorf("libreoffice-writer should not match by prefix: %+v", lo)
	}
	if _, ok := rs.For("libreoffice"); !ok {
		t.Error("libreoffice missing")
	}
	if _, ok := rs.For("barcode"); ok {
		t.Error("matched by substring")
	}
	for _, id := range []string{"code", "org.kde.kwrite.desktop"} {
		if _, ok := rs.For(id); !ok {
			t.Errorf("%s missing", id)
		}
	}
}

func TestLoadRecipesOverlay(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/mine.json"
	writeTestFile(t, path, `{"version":1,"apps":[
	  {"id":"kate","match":["kate"],"plain_text":false},
	  {"id":"gedit","name":"Text Editor","match":["org.gnome.gedit"],"plain_text":true,"find":[{"key":"Ctrl+F"},{"type":"{find}"}]}]}`)
	rs, err := handsfree.LoadRecipes(path, handsfree.DefaultRecipes(), handsfree.NewDenyList(handsfree.DefaultDeny))
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := rs.For("kate"); k.PlainText || len(k.Replace) != 0 {
		t.Errorf("owner's kate did not replace the built-in: %+v", k)
	}
	if g, ok := rs.For("org.gnome.gedit"); !ok || g.Name != "Text Editor" {
		t.Errorf("gedit = %+v", g)
	}
	if _, err := handsfree.LoadRecipes(dir+"/missing.json", handsfree.DefaultRecipes(), handsfree.DenyList{}); err == nil {
		t.Error("missing file accepted")
	}
}

// ----- clipboard round trip -----

func clipRig(t *testing.T) *fbRig {
	r := newFB(t, "org.kde.kate")
	r.env.Config.ClipboardApps = []string{"plain-text"}
	r.env.Config.Recipes = &handsfree.Recipes{} // no recipe: go to the clipboard rung
	r.env.Config.Recipes = handsfreeRecipesPlain(t)
	r.app.doc = []rune("The quick brown fox jumps over the lazy dog.")
	r.app.caret = 5
	return r
}

// handsfreeRecipesPlain is a recipe set with Kate as a plain-text app that has
// no replace recipe, so the clipboard rung is reached.
func handsfreeRecipesPlain(t *testing.T) *handsfree.Recipes {
	t.Helper()
	rs, err := handsfree.ParseRecipes([]byte(`{"version":1,"apps":[{"id":"kate","name":"Kate","match":["kate"],"plain_text":true}]}`), handsfree.DenyList{})
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func TestClipboardRoundTrip(t *testing.T) {
	r := clipRig(t)
	if err := r.cb.WriteText(context.Background(), "my precious clipboard"); err != nil {
		t.Fatal(err)
	}
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if rep.Refused || rep.Rung != handsfree.FallbackClipboard {
		t.Fatalf("reply = %+v", rep)
	}
	if got, want := r.app.text(), "The quick red fox jumps over the lazy dog."; got != want {
		t.Errorf("doc = %q, want %q", got, want)
	}
	if got, _ := r.cb.ReadText(context.Background()); got != "my precious clipboard" {
		t.Errorf("clipboard = %q, not restored", got)
	}
	if !strings.Contains(rep.Say, "cursor") || !strings.Contains(rep.Say, "clipboard") {
		t.Errorf("say = %q should say the cursor moved", rep.Say)
	}
}

func TestClipboardKeepsImage(t *testing.T) {
	r := clipRig(t)
	r.cb.SetOther("image/png", []byte{1, 2, 3})
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); rep.Refused {
		t.Fatalf("reply = %+v", rep)
	}
	if mime, data := r.cb.Other(); mime != "image/png" || !slices.Equal(data, []byte{1, 2, 3}) {
		t.Errorf("image not restored: %q %v", mime, data)
	}
}

func TestClipboardEmptyRestoredEmpty(t *testing.T) {
	r := clipRig(t)
	if rep := r.do(phrase(handsfree.OpDelete, "lazy", "")); rep.Refused {
		t.Fatalf("reply = %+v", rep)
	}
	if got, _ := r.cb.ReadText(context.Background()); got != "" {
		t.Errorf("clipboard = %q, want empty", got)
	}
	if got := r.app.text(); strings.Contains(got, "lazy") {
		t.Errorf("doc = %q", got)
	}
}

func TestClipboardRestoreOnEveryPath(t *testing.T) {
	const mine = "keep me"
	setup := func(t *testing.T) *fbRig {
		r := clipRig(t)
		_ = r.cb.WriteText(context.Background(), mine)
		return r
	}
	check := func(t *testing.T, r *fbRig) {
		t.Helper()
		if got, _ := r.cb.ReadText(context.Background()); got != mine {
			t.Errorf("clipboard = %q, want %q", got, mine)
		}
		if r.app.selAll {
			t.Error("select all left active")
		}
	}
	t.Run("paste fails", func(t *testing.T) {
		r := setup(t)
		r.app.failPast = errors.New("paste failed")
		_, err := r.f.Do(context.Background(), r.env, phrase(handsfree.OpReplace, "brown", "red"))
		if err == nil {
			t.Fatal("no error")
		}
		check(t, r)
		if r.app.text() != "The quick brown fox jumps over the lazy dog." {
			t.Errorf("doc changed: %q", r.app.text())
		}
	})
	t.Run("copy fails", func(t *testing.T) {
		r := setup(t)
		r.app.failKey = "Ctrl+C"
		if _, err := r.f.Do(context.Background(), r.env, phrase(handsfree.OpReplace, "brown", "red")); err == nil {
			t.Fatal("no error")
		}
		check(t, r)
	})
	t.Run("app gives no text", func(t *testing.T) {
		r := setup(t)
		r.app.onKey = func(c string) {
			if c == "Ctrl+C" {
				r.app.doc = nil // nothing to copy: the sentinel stays
			}
		}
		rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
		if !rep.Refused {
			t.Errorf("reply = %+v", rep)
		}
		check(t, r)
	})
	t.Run("phrase not found", func(t *testing.T) {
		r := setup(t)
		rep := r.do(phrase(handsfree.OpReplace, "elephant", "red"))
		if !rep.Refused || !strings.Contains(rep.Say, "can't find") {
			t.Errorf("reply = %+v", rep)
		}
		check(t, r)
	})
	t.Run("several matches", func(t *testing.T) {
		r := setup(t)
		r.app.doc = []rune("the cat and the hat")
		rep := r.do(phrase(handsfree.OpReplace, "the", "a"))
		if !rep.Refused || r.app.text() != "the cat and the hat" {
			t.Errorf("reply = %+v doc %q", rep, r.app.text())
		}
		check(t, r)
	})
	t.Run("stopped", func(t *testing.T) {
		r := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		r.app.onKey = func(c string) {
			if c == "Ctrl+C" {
				cancel() // the break-glass stop arrives mid-way
			}
		}
		r.env.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		_, err := r.f.Do(ctx, r.env, phrase(handsfree.OpReplace, "brown", "red"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		check(t, r)
	})
	t.Run("declined confirm", func(t *testing.T) {
		r := setup(t)
		r.env.Edit.LargeEdit = 3
		r.yes = false
		rep := r.do(phrase(handsfree.OpReplace, "quick brown fox", "x"))
		if !rep.Refused || len(r.ask) != 1 || r.app.text() != "The quick brown fox jumps over the lazy dog." {
			t.Errorf("reply %+v asked %d doc %q", rep, len(r.ask), r.app.text())
		}
		check(t, r)
	})
}

func TestClipboardRestoreFailureIsSaid(t *testing.T) {
	r := clipRig(t)
	r.cb.RestoreErr = errors.New("gone")
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if !rep.Refused || !strings.Contains(rep.Say, "clipboard") {
		t.Errorf("reply = %+v", rep)
	}
}

func TestClipboardSaveFailureLeavesEverything(t *testing.T) {
	r := clipRig(t)
	r.cb.SaveErr = errors.New("too large")
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if !rep.Refused || len(r.app.keys) != 0 {
		t.Errorf("reply %+v keys %v", rep, r.app.keys)
	}
}

func TestClipboardReplaceAllAsks(t *testing.T) {
	r := clipRig(t)
	r.app.doc = []rune(strings.Repeat("cat ", 8))
	r.env.Edit.ReplaceAllConfirm = 5
	cmd := phrase(handsfree.OpReplace, "cat", "dog")
	cmd.All = true
	r.yes = false
	if rep := r.do(cmd); !rep.Refused || strings.Contains(r.app.text(), "dog") {
		t.Fatalf("declined: %+v %q", rep, r.app.text())
	}
	r.yes = true
	if rep := r.do(cmd); rep.Refused || strings.Contains(r.app.text(), "cat") {
		t.Fatalf("accepted: %+v %q", rep, r.app.text())
	}
}

func TestClipboardNeedsOptIn(t *testing.T) {
	r := clipRig(t)
	r.env.Config.ClipboardApps = nil
	rep := r.do(phrase(handsfree.OpReplace, "brown", "red"))
	if !rep.Refused || len(r.app.keys) != 0 || !strings.Contains(rep.Say, "Kate") || !strings.Contains(rep.Say, "clipboard") {
		t.Errorf("reply %+v keys %v", rep, r.app.keys)
	}
	// Allowed by name instead of the plain-text marker.
	r.env.Config.ClipboardApps = []string{"org.kde.kate"}
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); rep.Refused {
		t.Errorf("by name: %+v", rep)
	}
	// An app that is not plain text is not allowed by "plain-text".
	r2 := newFB(t, "libreoffice")
	r2.env.Config.ClipboardApps = []string{"plain-text"}
	r2.app.doc = []rune("the brown fox")
	rep = r2.do(phrase(handsfree.OpDelete, "brown", ""))
	if !rep.Refused || r2.app.text() != "the brown fox" {
		t.Errorf("rich text: %+v %q", rep, r2.app.text())
	}
}

func TestClipboardNeverInTerminalOrSensitive(t *testing.T) {
	r := clipRig(t)
	r.app.terminal = true
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || len(r.app.keys) != 0 {
		t.Errorf("terminal: %+v keys %v", rep, r.app.keys)
	}
	r = clipRig(t)
	r.wins.Set([]platform.Window{{ID: "w1", App: "keepassxc"}}, "w1")
	r.env.Config.ClipboardApps = []string{"keepassxc"}
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || len(r.app.keys) != 0 {
		t.Errorf("sensitive: %+v keys %v", rep, r.app.keys)
	}
}

// ----- primary selection, key navigation -----

func TestPrimarySelectionReplace(t *testing.T) {
	r := newFB(t, "someapp")
	that := handsfree.Command{Op: handsfree.OpReplace, Target: handsfree.Target{Kind: handsfree.TargetSelection}, Text: "new"}
	if rep := r.do(that); !rep.Refused {
		t.Fatalf("nothing selected: %+v", rep)
	}
	r.cb.SetPrimary("old words")
	r.app.doc, r.app.caret = []rune("old words"), 9
	r.app.selAll = true
	rep := r.do(that)
	if rep.Refused || rep.Rung != handsfree.FallbackPrimary || r.app.text() != "new" {
		t.Errorf("reply %+v doc %q", rep, r.app.text())
	}
	if got, _ := r.cb.ReadText(context.Background()); got != "" || r.cb.Restores() != 0 {
		t.Errorf("clipboard touched: %q", got)
	}
	// Delete never goes by the primary selection: it might be stale.
	del := handsfree.Command{Op: handsfree.OpDelete, Target: handsfree.Target{Kind: handsfree.TargetSelection}}
	r.cb.SetPrimary("stale")
	if rep := r.do(del); !rep.Refused {
		t.Errorf("delete by primary: %+v", rep)
	}
}

func TestKeyNavigation(t *testing.T) {
	r := newFB(t, "someapp")
	r.app.doc = []rune("hello world")
	end := handsfree.Command{Op: handsfree.OpGoto, Target: handsfree.Target{Kind: handsfree.TargetAll}}
	if rep := r.do(end); rep.Refused || rep.Rung != handsfree.FallbackKeys || r.app.caret != 11 {
		t.Errorf("end: %+v caret %d", rep, r.app.caret)
	}
	start := end
	start.AtStart = true
	if rep := r.do(start); rep.Refused || r.app.caret != 0 {
		t.Errorf("start: %+v", rep)
	}
	all := handsfree.Command{Op: handsfree.OpSelect, Target: handsfree.Target{Kind: handsfree.TargetAll}}
	if rep := r.do(all); rep.Refused || !r.app.selAll {
		t.Errorf("select all: %+v", rep)
	}
	write := end
	write.Text = "bye"
	r.app.selAll = false
	if rep := r.do(write); rep.Refused || r.app.text() != "hello worldbye" {
		t.Errorf("end and write: %+v %q", rep, r.app.text())
	}
	// Find by name cannot be done, and says so.
	rep := r.do(phrase(handsfree.OpFind, "world", ""))
	if !rep.Refused || !strings.Contains(rep.Say, "by keys") {
		t.Errorf("find: %+v", rep)
	}
}

func TestNoKeySender(t *testing.T) {
	r := newFB(t, "someapp")
	r.typed("brown")
	r.env.Input = typeOnly{}
	if rep := r.do(phrase(handsfree.OpReplace, "brown", "red")); !rep.Refused || !strings.Contains(rep.Say, "press keys") {
		t.Errorf("reply = %+v", rep)
	}
}

// typeOnly is an Input without keys.
type typeOnly struct{}

func (typeOnly) Hotkeys(context.Context, []string) (<-chan platform.HotkeyEvent, error) {
	return nil, nil
}
func (typeOnly) Type(context.Context, string) error  { return nil }
func (typeOnly) Paste(context.Context, string) error { return nil }

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
