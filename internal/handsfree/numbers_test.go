package handsfree_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestParseNumbers(t *testing.T) {
	show := handsfree.NumbersCommand{Kind: handsfree.NumbersShow}
	hide := handsfree.NumbersCommand{Kind: handsfree.NumbersHide}
	click := func(n int) handsfree.NumbersCommand {
		return handsfree.NumbersCommand{Kind: handsfree.NumbersClick, N: n}
	}
	for _, tc := range []struct {
		in   string
		open bool
		want handsfree.NumbersCommand
		ok   bool
	}{
		{"show numbers", false, show, true},
		{"Show the numbers.", false, show, true},
		{"please show me the numbers", false, show, true},
		{"hide numbers", false, hide, true},
		{"Numbers off", true, hide, true},
		{"click 7", false, click(7), true},
		{"click number seven", false, click(7), true},
		{"Click twenty one", false, click(21), true},
		{"press 12", false, click(12), true},
		{"click on 3", true, click(3), true},
		// Bare numbers and cancel count only while numbers show.
		{"7", true, click(7), true},
		{"seven", true, click(7), true},
		{"number seven", true, click(7), true},
		{"ninety nine", true, click(99), true},
		{"hide", true, hide, true},
		{"cancel", true, hide, true},
		{"no", true, hide, true},
		{"7", false, handsfree.NumbersCommand{}, false},
		{"cancel", false, handsfree.NumbersCommand{}, false},
		// Not numbers commands.
		{"click send", false, handsfree.NumbersCommand{}, false},
		{"click 0", false, handsfree.NumbersCommand{}, false},
		{"click 1000", false, handsfree.NumbersCommand{}, false},
		{"click the second one", true, handsfree.NumbersCommand{}, false},
		{"open firefox", true, handsfree.NumbersCommand{}, false},
		{"what's the weather", true, handsfree.NumbersCommand{}, false},
	} {
		got, ok := handsfree.ParseNumbers(tc.in, tc.open)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseNumbers(%q, %v) = %+v, %v; want %+v, %v", tc.in, tc.open, got, ok, tc.want, tc.ok)
		}
	}
	// The click grammar leaves "click number 7" to the overlay.
	if _, ok := handsfree.ParseClick("click number 7"); ok {
		t.Error("ParseClick takes 'click number 7'")
	}
}

func btn(name string, x, y, w, h int) platform.Element {
	return platform.Element{Ref: platform.ElementRef(name), Name: name, Role: platform.RoleButton, Bounds: platform.Rect{X: x, Y: y, W: w, H: h}}
}

func numbersOf(l handsfree.Layout) []string {
	var out []string
	for _, it := range l.Items {
		out = append(out, fmt.Sprintf("%d=%s", it.N, it.El.Name))
	}
	return out
}

func TestLayoutReadingOrderAndLimit(t *testing.T) {
	els := []platform.Element{btn("a", 0, 0, 50, 20), btn("b", 60, 0, 50, 20), btn("c", 0, 30, 50, 20)}
	l := handsfree.LayoutNumbers(els, platform.Rect{}, 0)
	if got := numbersOf(l); !slices.Equal(got, []string{"1=a", "2=b", "3=c"}) {
		t.Errorf("numbers %v", got)
	}
	// Over the limit with no focus: the first ones.
	var many []platform.Element
	for i := range 150 {
		many = append(many, btn(fmt.Sprintf("n%d", i), (i%10)*60, (i/10)*30, 50, 20))
	}
	l = handsfree.LayoutNumbers(many, platform.Rect{}, 99)
	if len(l.Items) != 99 || len(l.Badges) != 99 || l.Dropped != 51 {
		t.Fatalf("%d items, %d badges, %d dropped", len(l.Items), len(l.Badges), l.Dropped)
	}
	if l.Items[0].El.Name != "n0" || l.Items[98].N != 99 || l.Items[98].El.Name != "n98" {
		t.Errorf("first %v last %v", l.Items[0], l.Items[98])
	}
	// A lower limit from the config.
	if l := handsfree.LayoutNumbers(many, platform.Rect{}, 5); len(l.Items) != 5 {
		t.Errorf("max 5 gave %d", len(l.Items))
	}
}

func TestLayoutNearestFocusKept(t *testing.T) {
	var els []platform.Element
	for i := range 10 {
		els = append(els, btn(fmt.Sprintf("n%d", i), i*100, 0, 50, 20))
	}
	// The focus is on n7: with room for 3, n6, n7 and n8 are kept, and are
	// numbered in reading order.
	l := handsfree.LayoutNumbers(els, platform.Rect{X: 700, Y: 0, W: 50, H: 20}, 3)
	if got := numbersOf(l); !slices.Equal(got, []string{"1=n6", "2=n7", "3=n8"}) {
		t.Errorf("numbers %v", got)
	}
}

func TestLayoutSkipsNoBoundsAndDuplicates(t *testing.T) {
	els := []platform.Element{
		btn("none", 0, 0, 0, 0),
		btn("a", 0, 0, 50, 20),
		btn("a label", 0, 0, 50, 20), // the same target as a
		btn("b", 60, 0, 50, 20),
	}
	l := handsfree.LayoutNumbers(els, platform.Rect{}, 99)
	if got := numbersOf(l); !slices.Equal(got, []string{"1=a", "2=b"}) || l.Dropped != 2 {
		t.Errorf("numbers %v dropped %d", got, l.Dropped)
	}
}

func overlapAny(bs []platform.Badge) bool {
	for i := range bs {
		for j := i + 1; j < len(bs); j++ {
			a, b := bs[i].Box, bs[j].Box
			if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				return true
			}
		}
	}
	return false
}

func TestLayoutBadgesDoNotOverlap(t *testing.T) {
	// Tiny controls packed together: a badge at each top-left would collide.
	var els []platform.Element
	for i := range 30 {
		els = append(els, btn(fmt.Sprintf("t%d", i), i*10, 0, 9, 18))
	}
	l := handsfree.LayoutNumbers(els, platform.Rect{}, 99)
	if len(l.Badges) != 30 {
		t.Fatalf("%d badges", len(l.Badges))
	}
	if overlapAny(l.Badges) {
		t.Errorf("badges overlap: %+v", l.Badges)
	}
	// Roomy controls keep the badge at the top-left corner.
	l = handsfree.LayoutNumbers([]platform.Element{btn("a", 100, 40, 200, 60)}, platform.Rect{}, 99)
	want := platform.Rect{X: 100, Y: 40, W: handsfree.BadgeWidth(1), H: handsfree.BadgeHeight}
	if l.Badges[0].Box != want {
		t.Errorf("badge %+v, want %+v", l.Badges[0].Box, want)
	}
	// Two-digit badges are wider.
	if handsfree.BadgeWidth(12) <= handsfree.BadgeWidth(2) {
		t.Error("badge width does not grow with digits")
	}
}

// ---- the engine on the fake ----

type numRig struct {
	t    *testing.T
	p    *fake.Platform
	e    *handsfree.NumbersEngine
	env  handsfree.NumbersEnv
	ask  []handsfree.ClickConfirmation
	yes  bool
	n    int
	now  time.Time
	refs map[string]platform.ElementRef
}

type fakeTimer struct{ stopped bool }

func (f *fakeTimer) Stop() bool { f.stopped = true; return true }

const numWin = "Settings"

func newNumRig(t *testing.T) *numRig {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r := &numRig{t: t, p: p, e: handsfree.NewNumbersEngine(), yes: true, now: time.Unix(1_000_000, 0), refs: map[string]platform.ElementRef{}}
	r.env = handsfree.NumbersEnv{
		A11y: p, Overlay: p, Pointer: p,
		Confirm: func(_ context.Context, c handsfree.ClickConfirmation) (bool, error) {
			r.ask = append(r.ask, c)
			return r.yes, nil
		},
		Now: func() time.Time { return r.now },
	}
	p.A11y.ActivateWindow(numWin, "settings")
	return r
}

func (r *numRig) add(role platform.Role, name string, caps platform.Capability, actions ...string) platform.ElementRef {
	r.n++
	ref := r.p.A11y.Add(fake.ElementSpec{App: "settings", Window: numWin, Role: role, Name: name, States: shown, Caps: caps,
		Bounds: platform.Rect{X: 10, Y: r.n * 40, W: 120, H: 30}, WindowBounds: platform.Rect{X: 300, Y: 200, W: 800, H: 600}, Actions: actions})
	r.refs[name] = ref
	return ref
}

func (r *numRig) button(name string) platform.ElementRef {
	return r.add(platform.RoleButton, name, platform.CapAction|platform.CapComponent, "click")
}

func (r *numRig) run(cmd string, open bool) handsfree.EditReply {
	r.t.Helper()
	c, ok := handsfree.ParseNumbers(cmd, open)
	if !ok {
		r.t.Fatalf("%q is not a numbers command", cmd)
	}
	rep, err := r.e.Do(context.Background(), r.env, c)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep
}

func (r *numRig) did() []string {
	var out []string
	for _, c := range r.p.A11y.Calls() {
		if strings.HasPrefix(c, "Do ") || strings.HasPrefix(c, "Focus ") || strings.HasPrefix(c, "Click ") {
			out = append(out, c)
		}
	}
	return out
}

func TestNumbersShowDrawsBadgesAndOpensContext(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	r.button("Cancel")
	r.add(platform.RoleTextField, "Search", platform.CapComponent|platform.CapText)
	rep := r.run("show numbers", false)
	if rep.Refused || rep.Matches != 3 || !strings.Contains(rep.Say, "click") {
		t.Fatalf("reply %+v", rep)
	}
	set, ok := r.p.Overlay().Last()
	if !ok || len(set.Badges) != 3 {
		t.Fatalf("overlay %+v %v", set, ok)
	}
	// The window rectangle from the elements, and no names anywhere.
	if set.Window != (platform.Rect{X: 300, Y: 200, W: 800, H: 600}) {
		t.Errorf("window %+v", set.Window)
	}
	for _, s := range []string{rep.Say, rep.Safe} {
		if strings.Contains(s, "Apply") || strings.Contains(s, "Search") {
			t.Errorf("reply leaks a name: %q", s)
		}
	}
	ctx := r.e.ContextAt(r.now)
	if ctx == nil || ctx.Name() != "numbers" {
		t.Fatalf("context %v", ctx)
	}
	for _, say := range []string{"click 2", "2", "number two", "hide numbers", "cancel", "show numbers"} {
		if !ctx.Accepts(say) {
			t.Errorf("context rejects %q", say)
		}
	}
	for _, say := range []string{"open firefox", "yes", "the second one"} {
		if ctx.Accepts(say) {
			t.Errorf("context accepts %q", say)
		}
	}
	if !ctx.Expires().Equal(r.now.Add(handsfree.DefaultNumbersTTL)) {
		t.Errorf("expires %v", ctx.Expires())
	}
	if r.e.ContextAt(r.now.Add(handsfree.DefaultNumbersTTL+time.Second)) != nil {
		t.Error("context outlives the timeout")
	}
}

func TestNumbersClickUsesActionAndHides(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	cancel := r.button("Cancel")
	r.run("show numbers", false)
	rep := r.run("click 2", true)
	if rep.Refused || rep.Say != "Clicked 2." || rep.Safe != "Clicked a button." {
		t.Errorf("reply %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(cancel) + " click"}) {
		t.Errorf("calls %v", got)
	}
	if _, up := r.p.Overlay().Last(); up || r.showing() {
		t.Error("numbers still showing after the click")
	}
}

func TestNumbersOutOfRangeKeepsShowing(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	r.run("show numbers", false)
	rep := r.run("click 9", true)
	if !rep.Refused || !strings.Contains(rep.Say, "no number 9") || len(r.did()) != 0 {
		t.Errorf("reply %+v calls %v", rep, r.did())
	}
	if !r.showing() {
		t.Error("an out-of-range number hid the overlay")
	}
}

func TestNumbersClickNothingShowing(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	rep := r.run("click 1", false)
	if !rep.Refused || len(r.did()) != 0 {
		t.Errorf("reply %+v", rep)
	}
}

func TestNumbersRiskyLabelAsks(t *testing.T) {
	r := newNumRig(t)
	r.button("Save")
	send := r.button("Send")
	r.run("show numbers", false)
	r.yes = false
	if rep := r.run("click 2", true); rep.Say != "OK, I didn't click it." || len(r.did()) != 0 {
		t.Errorf("declined: %+v calls %v", rep, r.did())
	}
	if len(r.ask) != 1 || r.ask[0].Number != 2 || r.ask[0].Risk != handsfree.RiskOutward || r.ask[0].Label != "Send" {
		t.Fatalf("asked %+v", r.ask)
	}
	// Say yes this time.
	r.yes = true
	r.run("show numbers", false)
	if rep := r.run("click 2", true); rep.Refused {
		t.Errorf("approved: %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Do " + string(send) + " click"}) {
		t.Errorf("calls %v", got)
	}
	// Destructive is asked as Destructive.
	r.button("Delete all")
	r.run("show numbers", false)
	r.run("7", true) // out of range, nothing asked
	r.run("click 3", true)
	if last := r.ask[len(r.ask)-1]; last.Risk != handsfree.RiskDestructive || last.Number != 3 {
		t.Errorf("last ask %+v", last)
	}
	// With no way to ask, a risky click is refused.
	r.env.Confirm = nil
	r.run("show numbers", false)
	if rep := r.run("click 3", true); !rep.Refused || !strings.Contains(rep.Say, "ask first") {
		t.Errorf("no confirm: %+v", rep)
	}
}

func TestNumbersSensitiveNeverNumbered(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	r.add(platform.RoleTextField, "Password", platform.CapComponent|platform.CapText)
	r.p.A11y.Add(fake.ElementSpec{App: "settings", Window: numWin, Role: platform.RolePassword, Name: "Pin", States: shown,
		Caps: platform.CapComponent, Bounds: platform.Rect{X: 1, Y: 1, W: 10, H: 10}})
	r.env.Guard = secretGuard{}
	r.run("show numbers", false)
	set, _ := r.p.Overlay().Last()
	if len(set.Badges) != 1 {
		t.Fatalf("badges %+v: the password field or the secret-named field was numbered", set.Badges)
	}
	// A window the guard denies gets no numbers at all.
	r.env.Guard = denyAll{}
	r.e.Reset()
	rep := r.run("show numbers", false)
	if !rep.Refused {
		t.Errorf("denied window: %+v", rep)
	}
	if _, up := r.p.Overlay().Last(); up {
		t.Error("overlay up over a denied window")
	}
}

type secretGuard struct{}

func (secretGuard) SensitiveElement(_, _, name string) bool {
	return strings.Contains(name, "Password")
}
func (secretGuard) SensitiveWindow(_, _ string) bool { return false }

type denyAll struct{}

func (denyAll) SensitiveElement(_, _, _ string) bool { return true }
func (denyAll) SensitiveWindow(_, _ string) bool     { return true }

func TestNumbersRevalidateRenumbers(t *testing.T) {
	r := newNumRig(t)
	apply := r.button("Apply")
	r.button("Cancel")
	r.run("show numbers", false)
	// The element moved: the screen changed, and the numbers are redrawn.
	r.p.A11y.SetBounds(apply, platform.Rect{X: 10, Y: 500, W: 120, H: 30})
	rep := r.run("click 1", true)
	if !strings.HasPrefix(rep.Say, "The screen changed.") || len(r.did()) != 0 {
		t.Errorf("moved: %+v calls %v", rep, r.did())
	}
	if len(r.p.Overlay().Shown()) != 2 || !r.showing() {
		t.Error("the numbers were not redrawn")
	}
	set, _ := r.p.Overlay().Last()
	if set.Badges[0].Box.Y < 500 && set.Badges[1].Box.Y < 500 {
		t.Errorf("redrawn badges are stale: %+v", set.Badges)
	}
	// The element went away.
	r.p.A11y.Remove(r.refs["Cancel"])
	rep = r.run("click 2", true)
	if !strings.HasPrefix(rep.Say, "The screen changed.") || len(r.did()) != 0 {
		t.Errorf("gone: %+v calls %v", rep, r.did())
	}
}

func TestNumbersPointerFallback(t *testing.T) {
	r := newNumRig(t)
	// No action, not a text field: only a pointer can click it.
	icon := r.add(platform.RoleListItem, "Photos", platform.CapComponent)
	r.run("show numbers", false)
	rep := r.run("click 1", true)
	if rep.Refused || rep.Say != "Clicked 1." {
		t.Errorf("reply %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Click " + string(icon)}) {
		t.Errorf("calls %v", got)
	}

	// Without the grant the fake says unsupported, and so does the reply.
	r.p.A11y.NoPointer = true
	r.run("show numbers", false)
	rep = r.run("click 1", true)
	if !rep.Refused || !strings.Contains(rep.Say, "only be clicked with a pointer") {
		t.Errorf("no pointer: %+v", rep)
	}
	// And with no pointer device at all.
	r.env.Pointer = nil
	r.run("show numbers", false)
	if rep = r.run("click 1", true); !rep.Refused || !strings.Contains(rep.Say, "pointer") {
		t.Errorf("nil pointer: %+v", rep)
	}
	if r.showing() {
		t.Error("still showing after a refused pointer click")
	}
}

func TestNumbersTextFieldFocused(t *testing.T) {
	r := newNumRig(t)
	field := r.add(platform.RoleTextField, "Search", platform.CapComponent|platform.CapText)
	r.run("show numbers", false)
	rep := r.run("click 1", true)
	if rep.Refused || rep.Say != "Focused 1." {
		t.Errorf("reply %+v", rep)
	}
	if got := r.did(); !slices.Equal(got, []string{"Focus " + string(field)}) {
		t.Errorf("calls %v (a field is focused, never pointer-clicked)", got)
	}
}

func TestNumbersHideAndReset(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	r.run("show numbers", false)
	if rep := r.run("hide numbers", true); rep.Say != "Numbers hidden." || r.showing() || r.p.Overlay().Hides() == 0 {
		t.Errorf("hide: %+v", rep)
	}
	if rep := r.run("hide numbers", false); rep.Say != "No numbers are showing." {
		t.Errorf("hide twice: %+v", rep)
	}
	r.run("show numbers", false)
	hides := r.p.Overlay().Hides()
	r.e.Reset() // break-glass stop
	if r.showing() || r.p.Overlay().Hides() != hides+1 {
		t.Error("Reset did not hide the overlay")
	}
}

func TestNumbersAutoHide(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	var fire func()
	var gotTTL time.Duration
	r.e = handsfree.NewNumbersEngineWithTimer(func(d time.Duration, f func()) handsfree.NumbersTimer {
		gotTTL, fire = d, f
		return r.stopper()
	})
	r.env.Config.TTL = 20 * time.Second
	r.run("show numbers", false)
	if gotTTL != 20*time.Second {
		t.Errorf("timer %v", gotTTL)
	}
	fire()
	if r.showing() {
		t.Error("still showing after the timeout")
	}
	if _, up := r.p.Overlay().Last(); up {
		t.Error("overlay still up after the timeout")
	}
	// A timer that fires late for an old numbering does not hide a new one.
	r.run("show numbers", false)
	old := fire
	r.run("show numbers", false)
	old()
	if !r.showing() {
		t.Error("an old timer hid the new numbering")
	}
}

func (r *numRig) stopper() handsfree.NumbersTimer { return &fakeTimer{} }

func (r *numRig) showing() bool { return r.e.ContextAt(r.now) != nil }

// waitFor polls cond for up to two seconds.
func waitFor(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

func TestNumbersWindowChangeHides(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	r.run("show numbers", false)
	r.p.A11y.ActivateWindow("Other", "other")
	if !waitFor(func() bool { _, up := r.p.Overlay().Last(); return !up }) {
		t.Error("overlay survives a window change")
	}
	if r.showing() {
		t.Error("numbers survive a window change")
	}
}

func TestNumbersUnsupportedPlatforms(t *testing.T) {
	r := newNumRig(t)
	r.button("Apply")
	// No overlay at all.
	env := r.env
	env.Overlay = nil
	rep, err := r.e.Do(context.Background(), env, handsfree.NumbersCommand{Kind: handsfree.NumbersShow})
	if err != nil || !rep.Refused || !strings.Contains(rep.Say, "can't show numbers") {
		t.Errorf("nil overlay: %+v %v", rep, err)
	}
	// An overlay that says it is unsupported (Windows, macOS, no layer shell).
	r.p.Overlay().Err = fmt.Errorf("layer shell: %w", platform.ErrUnsupported)
	rep, err = r.e.Do(context.Background(), r.env, handsfree.NumbersCommand{Kind: handsfree.NumbersShow})
	if err != nil || !rep.Refused || r.showing() {
		t.Errorf("unsupported: %+v %v", rep, err)
	}
	// Any other overlay failure is an error.
	r.p.Overlay().Err = errors.New("boom")
	if _, err = r.e.Do(context.Background(), r.env, handsfree.NumbersCommand{Kind: handsfree.NumbersShow}); err == nil {
		t.Error("a drawing failure was swallowed")
	}
}

func TestNumbersEmptyWindow(t *testing.T) {
	r := newNumRig(t)
	rep := r.run("show numbers", false)
	if !rep.Refused || !strings.Contains(rep.Say, "anything to number") {
		t.Errorf("reply %+v", rep)
	}
}

func TestNumbersLimitFromConfig(t *testing.T) {
	r := newNumRig(t)
	for i := range 120 {
		r.button(fmt.Sprintf("b%d", i))
	}
	r.env.Config.Max = 99
	r.run("show numbers", false)
	if set, _ := r.p.Overlay().Last(); len(set.Badges) != 99 {
		t.Errorf("badges %d", len(set.Badges))
	}
	r.env.Config.Max = 10
	r.run("show numbers", false)
	if set, _ := r.p.Overlay().Last(); len(set.Badges) != 10 {
		t.Errorf("badges %d", len(set.Badges))
	}
}
