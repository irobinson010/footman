package handsfree_test

import (
	"context"
	"testing"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestParseScroll(t *testing.T) {
	sc := func(d handsfree.ScrollDir, a handsfree.ScrollAmount, keep bool) handsfree.ScrollCommand {
		return handsfree.ScrollCommand{Dir: d, Amount: a, Keep: keep}
	}
	const n = handsfree.AmountNormal
	for text, want := range map[string]handsfree.ScrollCommand{
		"scroll down":                   sc(handsfree.ScrollDown, n, false),
		"Scroll up.":                    sc(handsfree.ScrollUp, n, false),
		"please scroll down":            sc(handsfree.ScrollDown, n, false),
		"scroll down a bit":             sc(handsfree.ScrollDown, handsfree.AmountLittle, false),
		"scroll up a little":            sc(handsfree.ScrollUp, handsfree.AmountLittle, false),
		"scroll down a little bit":      sc(handsfree.ScrollDown, handsfree.AmountLittle, false),
		"scroll down a lot":             sc(handsfree.ScrollDown, handsfree.AmountLot, false),
		"scroll down a long way":        sc(handsfree.ScrollDown, handsfree.AmountLot, false),
		"scroll the list down":          sc(handsfree.ScrollDown, n, false),
		"scroll back up":                sc(handsfree.ScrollUp, n, false),
		"scroll to the top":             sc(handsfree.ScrollTop, n, false),
		"scroll to the very top":        sc(handsfree.ScrollTop, n, false),
		"scroll to the bottom":          sc(handsfree.ScrollBottom, n, false),
		"scroll to the end of the page": sc(handsfree.ScrollBottom, n, false),
		"scroll all the way down":       sc(handsfree.ScrollBottom, n, false),
		"scroll all the way up":         sc(handsfree.ScrollTop, n, false),
		"scroll down a page":            sc(handsfree.ScrollPageDown, n, false),
		"scroll up one page":            sc(handsfree.ScrollPageUp, n, false),
		"go down a page":                sc(handsfree.ScrollPageDown, n, false),
		"page down":                     sc(handsfree.ScrollPageDown, n, false),
		"Page up":                       sc(handsfree.ScrollPageUp, n, false),
		"next field":                    sc(handsfree.ScrollNextField, n, false),
		"go to the next field":          sc(handsfree.ScrollNextField, n, false),
		"previous field":                sc(handsfree.ScrollPrevField, n, false),
		"keep scrolling":                sc(handsfree.ScrollDown, n, true),
		"keep scrolling down":           sc(handsfree.ScrollDown, n, true),
		"keep scrolling up":             sc(handsfree.ScrollUp, n, true),
		"start scrolling":               sc(handsfree.ScrollDown, n, true),
		"scroll continuously":           sc(handsfree.ScrollDown, n, true),
		"continue scrolling":            sc(handsfree.ScrollDown, n, true),
		"scroll the page down":          sc(handsfree.ScrollDown, n, false),
		"scroll down a bit more please": sc(handsfree.ScrollDown, handsfree.AmountLittle, false),
		"scroll up a lot please":        sc(handsfree.ScrollUp, handsfree.AmountLot, false),
	} {
		got, ok := handsfree.ParseScroll(text)
		if !ok || got != want {
			t.Errorf("ParseScroll(%q) = %+v, %v; want %+v", text, got, ok, want)
		}
	}
}

func TestParseScrollRejects(t *testing.T) {
	for _, text := range []string{
		"", "scroll", "scroll through the news", "scroll up and down", "scroll to the top and bottom",
		"how do I scroll down", "scrolling is fun", "next", "stop", "previous", "last", "page", "page down the hall",
		"press page down", "next page of results", "field", "the next field is empty", "keep going", "keep scrolling the news",
		"scroll down in vim", "scroll the thing",
	} {
		if got, ok := handsfree.ParseScroll(text); ok {
			t.Errorf("ParseScroll(%q) = %+v, want no match", text, got)
		}
	}
}

func TestParseScrollStop(t *testing.T) {
	for text, bare := range map[string]bool{
		"stop": true, "Stop.": true, "that's enough": true, "stop scrolling": false, "please stop scrolling": false,
	} {
		b, ok := handsfree.ParseScrollStop(text)
		if !ok || b != bare {
			t.Errorf("ParseScrollStop(%q) = %v, %v; want %v, true", text, b, ok, bare)
		}
	}
	for _, text := range []string{"", "stop the music", "next", "scroll down"} {
		if _, ok := handsfree.ParseScrollStop(text); ok {
			t.Errorf("ParseScrollStop(%q) matched", text)
		}
	}
}

func TestScrollStepsAmounts(t *testing.T) {
	cfg := handsfree.ScrollConfig{Lines: 8}
	for _, c := range []struct {
		cmd  handsfree.ScrollCommand
		n    int
		note string
	}{
		{handsfree.ScrollCommand{Dir: handsfree.ScrollDown}, 8, "normal"},
		{handsfree.ScrollCommand{Dir: handsfree.ScrollDown, Amount: handsfree.AmountLittle}, 4, "little"},
		{handsfree.ScrollCommand{Dir: handsfree.ScrollUp, Amount: handsfree.AmountLot}, 24, "lot"},
	} {
		seq, why := handsfree.ScrollSteps(c.cmd, false, cfg)
		if why != "" || seq.Presses() != c.n {
			t.Errorf("%s: %d presses (%q), want %d", c.note, seq.Presses(), why, c.n)
		}
		if seq.Presses() > handsfree.MaxPresses {
			t.Errorf("%s: %d presses is over the key limit", c.note, seq.Presses())
		}
	}
	// A huge setting is capped, never a key flood.
	seq, _ := handsfree.ScrollSteps(handsfree.ScrollCommand{Dir: handsfree.ScrollDown, Amount: handsfree.AmountLot}, false, handsfree.ScrollConfig{Lines: 1000})
	if seq.Presses() > handsfree.MaxPresses {
		t.Errorf("%d presses", seq.Presses())
	}
}

// Each rung is picked on the fake: text scrolls by accessibility, a terminal
// by scrollback keys, and the pointer is never touched.
func TestScrollEngineRungs(t *testing.T) {
	p, err := pfake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	in := p.Input().(platform.InputKeys)
	env := handsfree.ScrollEnv{A11y: p.A11y, Keys: in, Deny: handsfree.NewDenyList(handsfree.DefaultDeny)}
	ctx := context.Background()

	ref := p.A11y.Add(pfake.ElementSpec{App: "kate", Window: "w", Role: platform.RoleDocument, Name: "Doc", Caps: platform.CapText, Text: "abc",
		States: platform.StateEnabled | platform.StateShowing})
	p.A11y.SetFocus(ref)
	rep, err := env.Do(ctx, handsfree.ScrollCommand{Dir: handsfree.ScrollBottom})
	if err != nil || rep.Rung != handsfree.RungA11y || rep.Say != "" {
		t.Fatalf("bottom = %+v, %v", rep, err)
	}
	rep, err = env.Do(ctx, handsfree.ScrollCommand{Dir: handsfree.ScrollDown})
	if err != nil || rep.Rung != handsfree.RungKeys {
		t.Fatalf("down = %+v, %v", rep, err)
	}
	env.Terminal = func(context.Context) bool { return true }
	rep, _ = env.Do(ctx, handsfree.ScrollCommand{Dir: handsfree.ScrollNextField})
	if !rep.Refused || rep.Rung != handsfree.RungNone {
		t.Errorf("next field in a terminal = %+v", rep)
	}
	for _, c := range p.A11y.Calls() {
		if len(c) >= 5 && c[:5] == "Click" {
			t.Errorf("pointer call %q", c)
		}
	}
	env.Keys = nil
	rep, _ = env.Do(ctx, handsfree.ScrollCommand{Dir: handsfree.ScrollDown})
	if !rep.Refused {
		t.Errorf("no key sender: %+v", rep)
	}
}
