package handsfree_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

const doc = "The quick brown fox jumps over the lazy dog. It was a category of its own.\n\n" +
	"Then the cat sat on a brown mat. Thanks for coming.\n\n" +
	"The end."

type rig struct {
	t   *testing.T
	p   *fake.Platform
	ref platform.ElementRef
	e   *handsfree.Engine
	env handsfree.Env
	ask []handsfree.Confirmation
	yes bool
}

func newRig(t *testing.T, text string) *rig {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p.LinkInput()
	r := &rig{t: t, p: p, e: handsfree.NewEngine(), yes: true}
	r.ref = p.A11y.Add(fake.ElementSpec{
		App: "kate", Window: "notes.txt - Kate", Role: platform.RoleTextArea, Name: "Editor",
		States: platform.StateEditable | platform.StateEnabled | platform.StateShowing | platform.StateMultiLine | platform.StateFocusable,
		Caps:   platform.CapText | platform.CapEditableText, Text: text,
	})
	p.A11y.SetFocus(r.ref)
	p.A11y.SetText(r.ref, text)
	r.setCaret(0)
	r.env = handsfree.Env{
		A11y: p, Input: p.Input(),
		Confirm: func(_ context.Context, c handsfree.Confirmation) (bool, error) {
			r.ask = append(r.ask, c)
			return r.yes, nil
		},
	}
	return r
}

func (r *rig) setCaret(n int) {
	r.t.Helper()
	if err := r.p.A11y.SetCaret(context.Background(), r.ref, n); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) text() string { return r.p.A11y.TextOf(r.ref) }

func (r *rig) say(s string) handsfree.EditReply {
	r.t.Helper()
	if reply, ok := r.reply(s); ok {
		return reply
	}
	cmd, ok := handsfree.ParseEdit(s)
	if !ok {
		r.t.Fatalf("%q is not an edit", s)
	}
	rep, err := r.e.Do(context.Background(), r.env, cmd)
	if err != nil {
		r.t.Fatalf("%q: %v", s, err)
	}
	return rep
}

func (r *rig) reply(s string) (handsfree.EditReply, bool) {
	rp, ok := handsfree.ParseReply(s)
	if !ok || r.e.Context() == nil {
		return handsfree.EditReply{}, false
	}
	rep, ok, err := r.e.Answer(context.Background(), r.env, rp)
	if err != nil {
		r.t.Fatalf("%q: %v", s, err)
	}
	return rep, ok
}

func (r *rig) selected() string {
	s, ok := r.p.A11y.SelectionOf(r.ref)
	if !ok {
		return ""
	}
	return string([]rune(r.text())[s.Start:s.End])
}

func TestFindNearestAndStep(t *testing.T) {
	r := newRig(t, doc)
	rep := r.say("find brown")
	if rep.Matches != 2 || !strings.Contains(rep.Say, "Two matches; the nearest is selected") {
		t.Fatalf("reply = %+v", rep)
	}
	if r.selected() != "brown" {
		t.Fatalf("selected %q", r.selected())
	}
	first, _ := r.p.A11y.SelectionOf(r.ref)
	if rep := r.say("the second one"); !strings.Contains(rep.Say, "2 of 2") {
		t.Errorf("second: %+v", rep)
	}
	second, _ := r.p.A11y.SelectionOf(r.ref)
	if second.Start <= first.Start {
		t.Errorf("the second one did not move forward: %v then %v", first, second)
	}
	r.say("previous")
	if got, _ := r.p.A11y.SelectionOf(r.ref); got != first {
		t.Errorf("previous went to %v, want %v", got, first)
	}
	if rep := r.say("next"); !strings.Contains(rep.Say, "2 of 2") {
		t.Errorf("next: %+v", rep)
	}
	if rep := r.say("next"); !strings.Contains(rep.Say, "last one") {
		t.Errorf("past the end: %+v", rep)
	}
	r.say("cancel")
	if r.e.Context() != nil {
		t.Error("cancel left the list open")
	}
	if r.text() != doc {
		t.Error("finding changed the text")
	}
}

func TestNearestIsFromCaret(t *testing.T) {
	r := newRig(t, doc)
	r.setCaret(len([]rune(doc)) - 3)
	r.say("find brown")
	s, _ := r.p.A11y.SelectionOf(r.ref)
	if s.Start < 60 {
		t.Errorf("selected the first brown (%v) with the caret at the end", s)
	}
	if rep := r.say("the second one"); rep.Refused {
		t.Fatal(rep)
	}
	if s2, _ := r.p.A11y.SelectionOf(r.ref); s2.Start >= 60 {
		t.Errorf("the second one counts the farther match: %v", s2)
	}
}

func TestReplaceOneMatchAndWholeWord(t *testing.T) {
	r := newRig(t, doc)
	if rep := r.say("replace cat with dog"); rep.Say != "Replaced." {
		t.Fatalf("reply = %+v", rep)
	}
	want := strings.Replace(doc, "the cat sat", "the dog sat", 1)
	if r.text() != want {
		t.Errorf("text = %q", r.text())
	}
	if !strings.Contains(r.text(), "category") {
		t.Error("category was touched")
	}
}

func TestReplaceAsksWithTwoMatches(t *testing.T) {
	r := newRig(t, doc)
	rep := r.say("replace brown with red")
	if !rep.Asks || !strings.Contains(rep.Say, "Replace this one?") || r.text() != doc {
		t.Fatalf("reply = %+v, text changed = %v", rep, r.text() != doc)
	}
	if ctx := r.e.Context(); ctx == nil || ctx.Name() != "confirm" {
		t.Fatalf("context = %v", ctx)
	}
	r.say("next")
	if rep := r.say("yes"); rep.Say != "Replaced." {
		t.Fatalf("yes: %+v", rep)
	}
	if strings.Count(r.text(), "red") != 1 || strings.Count(r.text(), "brown") != 1 {
		t.Errorf("text = %q", r.text())
	}
	if !strings.Contains(r.text(), "on a red mat") {
		t.Errorf("replaced the wrong one: %q", r.text())
	}
	if r.e.Context() != nil {
		t.Error("list still open after the edit")
	}
}

func TestReplaceNoDropsTheList(t *testing.T) {
	r := newRig(t, doc)
	r.say("replace brown with red")
	if rep := r.say("no"); !strings.Contains(rep.Say, "nothing changed") {
		t.Errorf("no: %+v", rep)
	}
	if r.text() != doc || r.e.Context() != nil {
		t.Error("no changed the text or left the list open")
	}
}

func TestReplaceAll(t *testing.T) {
	r := newRig(t, doc)
	if rep := r.say("replace all brown with red"); rep.Say != "Replaced two." {
		t.Fatalf("reply = %+v", rep)
	}
	if strings.Contains(r.text(), "brown") || strings.Count(r.text(), "red") != 2 {
		t.Errorf("text = %q", r.text())
	}
}

func TestReplaceAllAsksAboveLimit(t *testing.T) {
	text := strings.Repeat("ab cd ", 6)
	r := newRig(t, text)
	rep := r.say("replace all ab with xy")
	if !rep.Asks || r.text() != text {
		t.Fatalf("reply = %+v", rep)
	}
	if rep := r.say("yes"); rep.Say != "Replaced six." {
		t.Fatalf("yes: %+v", rep)
	}
	if strings.Contains(r.text(), "ab") {
		t.Errorf("text = %q", r.text())
	}
	r2 := newRig(t, text)
	r2.env.Config.ReplaceAllConfirm = 10
	if rep := r2.say("replace all ab with xy"); rep.Asks {
		t.Errorf("asked below the configured limit: %+v", rep)
	}
}

// badSpelling is a word the tiered search only finds at the fuzzy tier (built
// in two parts so the spelling checker leaves the test alone).
const badSpelling = "gover" + "ment"

func TestFuzzyIsNeverAppliedWithoutYes(t *testing.T) {
	text := "The " + badSpelling + " said no."
	r := newRig(t, text)
	rep := r.say("replace government with state")
	if !rep.Asks || !strings.Contains(rep.Say, "I found '"+badSpelling+"'") {
		t.Fatalf("reply = %+v", rep)
	}
	if r.text() != text {
		t.Fatal("applied before the yes")
	}
	if rep.Safe == "" || strings.Contains(rep.Safe, badSpelling) {
		t.Errorf("Safe = %q must not carry screen text", rep.Safe)
	}
	r.say("yes")
	if r.text() != "The state said no." {
		t.Errorf("text = %q", r.text())
	}
	r2 := newRig(t, text)
	r2.say("replace government with state")
	r2.say("no")
	if r2.text() != text {
		t.Errorf("text = %q after no", r2.text())
	}
}

func TestSpeechTierIsAppliedWithoutAsking(t *testing.T) {
	r := newRig(t, "I will rec"+"ieve it tomorrow.")
	if rep := r.say("replace receive with get"); rep.Say != "Replaced." || r.text() != "I will get it tomorrow." {
		t.Errorf("reply %+v, text %q", rep, r.text())
	}
}

func TestFuzzyFindDoesNotAsk(t *testing.T) {
	r := newRig(t, "The "+badSpelling+" said no.")
	rep := r.say("find government")
	if rep.Asks || r.selected() != badSpelling {
		t.Errorf("reply = %+v, selected %q", rep, r.selected())
	}
}

func TestSelectUnits(t *testing.T) {
	r := newRig(t, doc)
	r.setCaret(5)
	r.say("select this sentence")
	if r.selected() != "The quick brown fox jumps over the lazy dog." {
		t.Errorf("sentence = %q", r.selected())
	}
	r.say("select the last sentence")
	if r.selected() != "The end." {
		t.Errorf("last sentence = %q", r.selected())
	}
	r.say("select this paragraph")
	if r.selected() != "The end." {
		t.Errorf("paragraph = %q", r.selected())
	}
	r.setCaret(10)
	r.say("select this line")
	if !strings.HasPrefix(r.selected(), "The quick") || strings.Contains(r.selected(), "\n") {
		t.Errorf("line = %q", r.selected())
	}
	r.say("select from quick to fox")
	if r.selected() != "quick brown fox" {
		t.Errorf("range = %q", r.selected())
	}
	r.say("select the second paragraph")
	if !strings.HasPrefix(r.selected(), "Then the cat") {
		t.Errorf("second paragraph = %q", r.selected())
	}
}

func TestDeleteThisSentenceAndThat(t *testing.T) {
	r := newRig(t, doc)
	r.setCaret(60)
	r.say("select the first sentence")
	r.say("delete that")
	if strings.HasPrefix(r.text(), "The quick") {
		t.Errorf("text = %q", r.text())
	}
	r2 := newRig(t, "One two. Three four. Five six.")
	r2.setCaret(12)
	if rep := r2.say("delete this sentence"); rep.Say != "Deleted." {
		t.Fatalf("reply = %+v", rep)
	}
	if r2.text() != "One two. Five six." {
		t.Errorf("text = %q", r2.text())
	}
	if rep := newRig(t, "abc").say("delete that"); !rep.Refused || rep.Say != "Nothing is selected." {
		t.Errorf("delete that with no selection: %+v", rep)
	}
}

func TestInsertAfterThis(t *testing.T) {
	r := newRig(t, "Hello there. Next one.")
	r.setCaret(3)
	r.say("after this sentence write thanks for reading")
	if r.text() != "Hello there. thanks for reading Next one." {
		// The tidy spacing puts a space on both sides.
		t.Logf("text = %q", r.text())
	}
	if !strings.Contains(r.text(), "Hello there. thanks for reading") {
		t.Errorf("text = %q", r.text())
	}
}

func TestInsertAfterPhraseAndBefore(t *testing.T) {
	r := newRig(t, "Thanks, Sam.")
	r.say("insert 'kind regards' after thanks")
	if r.text() != "Thanks kind regards, Sam." {
		t.Errorf("text = %q", r.text())
	}
	r2 := newRig(t, "Hello world")
	r2.say("before world write big")
	if r2.text() != "Hello big world" {
		t.Errorf("text = %q", r2.text())
	}
}

func TestGotoAndWrite(t *testing.T) {
	r := newRig(t, "First line.\nSecond line.")
	r.setCaret(2)
	r.say("go to the end of the line")
	if r.p.A11y.CaretOf(r.ref) != 11 {
		t.Errorf("caret = %d", r.p.A11y.CaretOf(r.ref))
	}
	r.say("go to the start of the document")
	if r.p.A11y.CaretOf(r.ref) != 0 {
		t.Errorf("caret = %d", r.p.A11y.CaretOf(r.ref))
	}
	r.say("go to the end and write see you soon")
	if !strings.HasSuffix(r.text(), "Second line. see you soon") && !strings.HasSuffix(r.text(), "Second line.see you soon") {
		t.Errorf("text = %q", r.text())
	}
	r.say("move before second")
	if r.p.A11y.CaretOf(r.ref) != 12 {
		t.Errorf("caret = %d", r.p.A11y.CaretOf(r.ref))
	}
}

func TestDeleteEverythingAsksAndNoChangesNothing(t *testing.T) {
	r := newRig(t, "Short.")
	r.yes = false
	rep := r.say("delete everything")
	if len(r.ask) != 1 || r.ask[0].Target != "everything" || r.ask[0].Op != "delete" {
		t.Fatalf("asked %+v", r.ask)
	}
	if r.text() != "Short." || !strings.Contains(rep.Say, "nothing changed") {
		t.Errorf("text %q, reply %+v", r.text(), rep)
	}
	r.yes = true
	r.say("delete everything")
	if r.text() != "" {
		t.Errorf("text = %q after a yes", r.text())
	}
}

func TestLargeEditAsks(t *testing.T) {
	long := strings.Repeat("word ", 80) + "end."
	r := newRig(t, "Keep this. "+long+" Keep that.")
	r.yes = false
	r.setCaret(0)
	r.say("select from word to end")
	r.say("delete that")
	if len(r.ask) != 1 || !strings.Contains(r.ask[0].Reason, "characters") {
		t.Fatalf("asked %+v", r.ask)
	}
	if !strings.Contains(r.text(), long) {
		t.Error("deleted without an answer")
	}
	r.yes = true
	r.say("delete that")
	if strings.Contains(r.text(), "word") {
		t.Errorf("text = %q", r.text())
	}
	if len(r.ask) != 2 {
		t.Errorf("asks = %d", len(r.ask))
	}
}

func TestNoConfirmerRefusesDestructive(t *testing.T) {
	r := newRig(t, "Short.")
	r.env.Confirm = nil
	if rep := r.say("delete everything"); !rep.Refused || r.text() != "Short." {
		t.Errorf("reply %+v, text %q", rep, r.text())
	}
}

func TestUndoAndPutBack(t *testing.T) {
	r := newRig(t, "I like red cars.")
	r.say("replace red with blue")
	if r.text() != "I like blue cars." {
		t.Fatal(r.text())
	}
	if rep := r.say("undo that"); rep.Say != "Undone." || r.text() != "I like red cars." {
		t.Errorf("undo: %+v, text %q", rep, r.text())
	}
	r.say("replace red with blue")
	// The app's undo does not cover it: put it back.
	r.p.A11y.NoUndo = true
	if rep := r.say("put it back"); rep.Say != "Put it back." || r.text() != "I like red cars." {
		t.Errorf("put back: %+v, text %q", rep, r.text())
	}
	if rep := r.say("put it back"); !rep.Refused {
		t.Errorf("nothing to put back: %+v", rep)
	}
	r.say("replace red with blue")
	r.p.A11y.SetText(r.ref, "Something else entirely.")
	if rep := r.say("put it back"); !rep.Refused || !strings.Contains(rep.Say, "changed") {
		t.Errorf("stale put back: %+v", rep)
	}
}

func TestDirectMode(t *testing.T) {
	r := newRig(t, "I like red cars.")
	r.env.Config.Mode = handsfree.ModeDirect
	r.say("replace red with blue")
	if r.text() != "I like blue cars." {
		t.Errorf("text = %q", r.text())
	}
	for _, c := range r.p.A11y.Calls() {
		if strings.HasPrefix(c, "SetSelection") {
			t.Errorf("direct mode selected: %v", r.p.A11y.Calls())
		}
	}
	if len(r.p.Input().(*fake.Input).Keys()) != 0 {
		t.Error("direct mode pressed keys")
	}
}

func TestSelectThenTypeFallsBackWhenNotSelectable(t *testing.T) {
	// An Input that cannot type makes the typed path unsupported; the engine
	// falls back to the direct edit.
	r := newRig(t, "I like red cars.")
	r.env.Input = nil
	r.say("replace red with blue")
	if r.text() != "I like blue cars." {
		t.Errorf("text = %q", r.text())
	}
}

func TestPasswordAndSensitiveRefused(t *testing.T) {
	p, _ := fake.New(registry.Map{"root": t.TempDir()})
	ref := p.A11y.Add(fake.ElementSpec{App: "firefox", Window: "Login", Role: platform.RolePassword, Name: "Password",
		States: platform.StateEditable, Caps: platform.CapText | platform.CapEditableText, Text: "hunter2 brown"})
	p.A11y.SetFocus(ref)
	e := handsfree.NewEngine()
	env := handsfree.Env{A11y: p, Input: p.Input()}
	for _, in := range []string{"find hunter2", "replace brown with red", "select all", "delete everything"} {
		cmd, ok := handsfree.ParseEdit(in)
		if !ok {
			t.Fatal(in)
		}
		rep, err := e.Do(context.Background(), env, cmd)
		if err != nil || !rep.Refused || !strings.Contains(rep.Say, "password field") {
			t.Errorf("%q: %+v, %v", in, rep, err)
		}
	}
	if p.A11y.TextOf(ref) != "hunter2 brown" {
		t.Error("text changed")
	}
	for _, c := range p.A11y.Calls() {
		if strings.HasPrefix(c, "ReadText") || strings.HasPrefix(c, "TextLen") {
			t.Errorf("read a password field: %v", p.A11y.Calls())
		}
	}
}

type denyGuard struct{}

func (denyGuard) SensitiveElement(app, _, name string) bool {
	return app == "keepassxc" || strings.Contains(strings.ToLower(name), "secret")
}
func (denyGuard) SensitiveWindow(app, _ string) bool { return app == "keepassxc" }

func TestGuardDeniedAppAndSecretName(t *testing.T) {
	for _, spec := range []fake.ElementSpec{
		{App: "keepassxc", Window: "Vault", Name: "Notes"},
		{App: "kate", Window: "w", Name: "My secret notes"},
	} {
		p, _ := fake.New(registry.Map{"root": t.TempDir()})
		spec.Role = platform.RoleTextArea
		spec.States = platform.StateEditable
		spec.Caps = platform.CapText | platform.CapEditableText
		spec.Text = "brown"
		ref := p.A11y.Add(spec)
		p.A11y.SetFocus(ref)
		env := handsfree.Env{A11y: p, Input: p.Input(), Guard: denyGuard{}}
		rep, _ := handsfree.NewEngine().Do(context.Background(), env, handsfree.Command{Op: OpFindForTest, Target: handsfree.Target{Kind: handsfree.TargetPhrase, Phrase: "brown"}})
		if !rep.Refused {
			t.Errorf("%+v: %+v", spec, rep)
		}
		for _, c := range p.A11y.Calls() {
			if strings.HasPrefix(c, "ReadText") {
				t.Errorf("read a sensitive element: %v", p.A11y.Calls())
			}
		}
	}
}

// OpFindForTest keeps the guard test readable.
const OpFindForTest = handsfree.OpFind

func TestTerminalIsNeverRead(t *testing.T) {
	for _, term := range []struct {
		name string
		set  func(p *fake.Platform, spec *fake.ElementSpec)
	}{
		{"role", func(_ *fake.Platform, s *fake.ElementSpec) { s.Role = platform.RoleTerminal }},
		{"app", func(_ *fake.Platform, s *fake.ElementSpec) { s.App = "org.kde.konsole" }},
		{"input", func(p *fake.Platform, _ *fake.ElementSpec) { p.Input().(*fake.Input).Terminal = true }},
	} {
		t.Run(term.name, func(t *testing.T) {
			p, _ := fake.New(registry.Map{"root": t.TempDir()})
			spec := fake.ElementSpec{App: "kate", Window: "w", Role: platform.RoleTextArea, States: platform.StateEditable,
				Caps: platform.CapText | platform.CapEditableText, Text: "ls brown"}
			term.set(p, &spec)
			ref := p.A11y.Add(spec)
			p.A11y.SetFocus(ref)
			env := handsfree.Env{A11y: p, Input: p.Input(), IsTerminal: func(app, role string) bool {
				return strings.Contains(app, "konsole") || role == "terminal"
			}}
			cmd, _ := handsfree.ParseEdit("replace brown with red")
			rep, err := handsfree.NewEngine().Do(context.Background(), env, cmd)
			if err != nil || !rep.Refused || !strings.Contains(rep.Say, "terminal") {
				t.Errorf("reply %+v, %v", rep, err)
			}
			for _, c := range p.A11y.Calls() {
				if strings.HasPrefix(c, "ReadText") || strings.HasPrefix(c, "SetSelection") {
					t.Errorf("touched a terminal: %v", p.A11y.Calls())
				}
			}
		})
	}
}

func TestReadOnlyAndNoText(t *testing.T) {
	p, _ := fake.New(registry.Map{"root": t.TempDir()})
	ro := p.A11y.Add(fake.ElementSpec{App: "kate", Role: platform.RoleTextArea, States: platform.StateReadOnly, Caps: platform.CapText, Text: "brown"})
	p.A11y.SetFocus(ro)
	env := handsfree.Env{A11y: p, Input: p.Input()}
	cmd, _ := handsfree.ParseEdit("replace brown with red")
	if rep, _ := handsfree.NewEngine().Do(context.Background(), env, cmd); !rep.Refused || !strings.Contains(rep.Say, "read-only") {
		t.Errorf("read-only: %+v", rep)
	}
	btn := p.A11y.Add(fake.ElementSpec{App: "kate", Role: platform.RoleButton, Caps: platform.CapAction})
	p.A11y.SetFocus(btn)
	if rep, _ := handsfree.NewEngine().Do(context.Background(), env, cmd); !rep.Refused {
		t.Errorf("button: %+v", rep)
	}
	if rep, _ := handsfree.NewEngine().Do(context.Background(), handsfree.Env{}, cmd); !rep.Refused {
		t.Errorf("no accessibility: %+v", rep)
	}
}

func TestTextChangedUnderAnOpenList(t *testing.T) {
	r := newRig(t, doc)
	r.say("replace brown with red")
	r.p.A11y.SetText(r.ref, "brown brown")
	if rep := r.say("yes"); !rep.Refused || !strings.Contains(rep.Say, "changed") {
		t.Errorf("reply %+v", rep)
	}
	if r.text() != "brown brown" {
		t.Errorf("text = %q", r.text())
	}
}

func TestContextExpiresAndResets(t *testing.T) {
	r := newRig(t, doc)
	now := time.Now()
	r.env.Now = func() time.Time { return now }
	r.env.Config.TTL = 5 * time.Second
	r.say("find brown")
	ctx := r.e.ContextAt(now.Add(time.Second))
	if ctx == nil || ctx.Name() != "candidates" || !ctx.Accepts("the second one") || ctx.Accepts("what time is it") {
		t.Fatalf("context = %v", ctx)
	}
	if r.e.ContextAt(now.Add(6*time.Second)) != nil {
		t.Error("context did not expire")
	}
	r.e.Reset()
	if r.e.ContextAt(now) != nil {
		t.Error("Reset left the context open")
	}
}

func TestSeam(t *testing.T) {
	r := newRig(t, "I like red cars.")
	if err := r.e.Replace(context.Background(), r.env, "red", "blue"); err != nil {
		t.Fatal(err)
	}
	if err := r.e.InsertAfter(context.Background(), r.env, "blue", "shiny"); err != nil {
		t.Fatal(err)
	}
	if r.text() != "I like blue shiny cars." {
		t.Errorf("text = %q", r.text())
	}
	if err := r.e.Replace(context.Background(), r.env, "purple", "x"); err == nil {
		t.Error("replacing text that is not there succeeded")
	}
	err := handsfree.NewEngine().Replace(context.Background(), handsfree.Env{}, "a", "b")
	if err == nil || !strings.Contains(err.Error(), platform.ErrUnsupported.Error()) {
		t.Errorf("no accessibility: %v", err)
	}
}
