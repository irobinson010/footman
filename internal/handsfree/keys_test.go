package handsfree

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

// steps writes a Sequence compactly: "Ctrl+T" or "Down*5".
func steps(s Sequence) []string {
	var out []string
	for _, st := range s {
		if st.Count == 1 {
			out = append(out, st.Combo)
		} else {
			out = append(out, st.Combo+"*"+string(rune('0'+st.Count%10)))
		}
	}
	return out
}

func TestParseCommand(t *testing.T) {
	for _, c := range []struct {
		say  string
		want []string
	}{
		{"press control T", []string{"Ctrl+T"}},
		{"Press Control T.", []string{"Ctrl+T"}},
		{"press ctrl t", []string{"Ctrl+T"}},
		{"press control tee", []string{"Ctrl+T"}},
		{"press control plus t", []string{"Ctrl+T"}},
		{"hit control s", []string{"Ctrl+S"}},
		{"please press control c", []string{"Ctrl+C"}},
		{"press alt tab", []string{"Alt+Tab"}},
		{"press alt-tab", []string{"Alt+Tab"}},
		{"press control shift T then escape", []string{"Ctrl+Shift+T", "Escape"}},
		{"press shift control t", []string{"Ctrl+Shift+T"}},
		{"press control and shift t", []string{"Ctrl+Shift+T"}},
		{"press control shift T and then escape.", []string{"Ctrl+Shift+T", "Escape"}},
		{"press tab then tab then enter", []string{"Tab", "Tab", "Enter"}},
		{"press super space", []string{"Super+Space"}},
		{"press windows d", []string{"Super+D"}},
		{"press alt f four", []string{"Alt+F4"}},
		{"press f five", []string{"F5"}},
		{"press f5", []string{"F5"}},
		{"press f 12", []string{"F12"}},
		{"press function eleven", []string{"F11"}},
		{"press escape", []string{"Escape"}},
		{"press the escape key", []string{"Escape"}},
		{"press escape key", []string{"Escape"}},
		{"press return", []string{"Enter"}},
		{"press enter", []string{"Enter"}},
		{"press page down", []string{"PageDown"}},
		{"press shift page up", []string{"Shift+PageUp"}},
		{"press control home", []string{"Ctrl+Home"}},
		{"press control end", []string{"Ctrl+End"}},
		{"press up arrow", []string{"Up"}},
		{"press control shift left", []string{"Ctrl+Shift+Left"}},
		{"press space bar", []string{"Space"}},
		{"press back space", []string{"Backspace"}},
		{"press delete", []string{"Delete"}},
		{"press control minus", []string{"Ctrl+Minus"}},
		{"press control forward slash", []string{"Ctrl+Slash"}},
		{"press control double you", []string{"Ctrl+W"}},
		{"press control zero", []string{"Ctrl+0"}},
		{"press control 5", []string{"Ctrl+5"}},
		{"press alt five", []string{"Alt+5"}},
		{"press down five times", []string{"Down*5"}},
		{"press down 5 times", []string{"Down*5"}},
		{"press down arrow twice", []string{"Down*2"}},
		{"press tab three times then enter", []string{"Tab*3", "Enter"}},
	} {
		got, err := ParseCommand(c.say)
		if err != nil {
			t.Errorf("ParseCommand(%q): %v", c.say, err)
			continue
		}
		if g := steps(got); !slices.Equal(g, c.want) {
			t.Errorf("ParseCommand(%q) = %v, want %v", c.say, g, c.want)
		}
	}
}

func TestParseRepeatCounts(t *testing.T) {
	for say, want := range map[string]int{
		"down ten times": 10, "down twenty one times": 21, "down fifty times": 50, "down once": 1, "down thrice": 3,
	} {
		s, err := Parse(say)
		if err != nil || len(s) != 1 || s[0].Count != want {
			t.Errorf("Parse(%q) = %+v, %v; want count %d", say, s, err, want)
		}
	}
}

func TestParseCommandNotAPress(t *testing.T) {
	for _, say := range []string{
		"", "press", "what is the weather", "pressure is rising", "open youtube",
		"how do I press control T", "express yourself", "control t", "the press said",
	} {
		if _, err := ParseCommand(say); !errors.Is(err, ErrNotPress) {
			t.Errorf("ParseCommand(%q) err = %v, want ErrNotPress", say, err)
		}
	}
}

func TestParseCommandRejects(t *testing.T) {
	for say, why := range map[string]string{
		"press the save button":         "not a key",
		"press play":                    "not a key",
		"press control":                 "needs a key",
		"press shift alt":               "needs a key",
		"press down zero times":         "zero",
		"press down a hundred times":    "too many",
		"press down 51 times":           "too many",
		"press down times":              "no number",
		"press f thirteen":              "no F13",
		"press f 0":                     "no F0",
		"press control foo":             "unknown key",
		"press tab then":                "",
		"press control t then banana":   "unknown key",
		"press are you sure about that": "a sentence",
	} {
		if s, err := ParseCommand(say); err == nil && why != "" {
			t.Errorf("ParseCommand(%q) = %v, want an error (%s)", say, steps(s), why)
		} else if err != nil {
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Errorf("ParseCommand(%q) err = %T, want *ParseError", say, err)
			}
		}
	}
	long := "press " + strings.Repeat("tab then ", MaxSteps) + "tab"
	if _, err := ParseCommand(long); err == nil {
		t.Error("an over-long sequence was accepted")
	}
	if _, err := ParseCommand("press tab fifty times then tab fifty times then tab"); err == nil {
		t.Error("more than MaxPresses accepted")
	}
}

func TestSequenceHelpers(t *testing.T) {
	s, err := ParseCommand("press control shift T then down twice then escape")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Combos(); !slices.Equal(got, []string{"Ctrl+Shift+T", "Down", "Down", "Escape"}) {
		t.Errorf("Combos = %v", got)
	}
	if s.Presses() != 4 || s.HasEnter() {
		t.Errorf("Presses = %d, HasEnter = %v", s.Presses(), s.HasEnter())
	}
	if got, want := s.Spoken(), "Control Shift T, then Down twice, then Escape"; got != want {
		t.Errorf("Spoken = %q, want %q", got, want)
	}
	e, _ := ParseCommand("press control enter")
	if !e.HasEnter() {
		t.Error("Ctrl+Enter is not Enter")
	}
}

func TestDenyList(t *testing.T) {
	d := NewDenyList(DefaultDeny)
	for combo, want := range map[string]bool{
		"Ctrl+Alt+Delete":       true,
		"Ctrl+Alt+Shift+Delete": true,
		"Ctrl+Alt+F1":           true,
		"Ctrl+Alt+F12":          true,
		"Ctrl+Alt+T":            false,
		"Alt+F4":                false,
		"Ctrl+F5":               false,
		"Delete":                false,
		"Ctrl+Delete":           false,
		"Super+Space":           true,
		"Super+Shift+Space":     true,
		"Super+D":               false,
		"Space":                 false,
	} {
		if got := d.Denied(combo); got != want {
			t.Errorf("Denied(%q) = %v, want %v", combo, got, want)
		}
	}
	custom := NewDenyList([]string{"super+*", " ", "control+f4", "Win+L"})
	for combo, want := range map[string]bool{"Super+D": true, "Super+L": true, "Ctrl+F4": true, "Ctrl+F5": false, "D": false} {
		if got := custom.Denied(combo); got != want {
			t.Errorf("custom Denied(%q) = %v, want %v", combo, got, want)
		}
	}
	if NewDenyList(nil).Denied("Ctrl+Alt+Delete") {
		t.Error("an empty list denied something")
	}
	s, _ := ParseCommand("press control t then control alt f two")
	if c, ok := d.FirstDenied(s); !ok || c != "Ctrl+Alt+F2" {
		t.Errorf("FirstDenied = %q, %v", c, ok)
	}
}

func TestSend(t *testing.T) {
	StepGap = 0
	t.Cleanup(func() { StepGap = 25 * time.Millisecond })
	in, err := pfake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	input := in.Input().(*pfake.Input)
	s, _ := ParseCommand("press control shift T then down twice then escape")
	if err := Send(context.Background(), input, s); err != nil {
		t.Fatal(err)
	}
	if got := input.Keys(); !slices.Equal(got, []string{"Ctrl+Shift+T", "Down", "Down", "Escape"}) {
		t.Errorf("sent %v", got)
	}
	input.Err = errors.New("boom")
	if err := Send(context.Background(), input, s); err == nil {
		t.Error("an input error was swallowed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	input.Err = nil
	if err := Send(ctx, input, s); !errors.Is(err, context.Canceled) {
		t.Errorf("Send on a cancelled context = %v", err)
	}
}
