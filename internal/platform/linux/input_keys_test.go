//go:build linux

package linux

import (
	"context"
	"slices"
	"testing"
)

func TestParseCombo(t *testing.T) {
	for combo, want := range map[string][]uint32{
		"Enter":        {keysymReturn},
		"Ctrl+End":     {keysymControlL, keysymEnd},
		"ctrl+shift+Z": {keysymControlL, keysymShiftL, 'z'},
		"Ctrl+S":       {keysymControlL, 's'},
		"Escape":       {keysymEscape},
		"Alt+Tab":      {keysymAltL, keysymTab},
		"Super+Space":  {keysymSuperL, 0x20},
		"Ctrl+F5":      {keysymControlL, keysymF1 + 4},
		"F12":          {keysymF1 + 11},
		"Shift+PageUp": {keysymShiftL, keysymPageUp},
		"PageDown":     {keysymPageDn},
		"Ctrl+Minus":   {keysymControlL, '-'},
		"Ctrl+Slash":   {keysymControlL, '/'},
	} {
		got, err := parseCombo(combo)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("parseCombo(%q) = %#x, %v; want %#x", combo, got, err, want)
		}
	}
	for _, bad := range []string{"", "Ctrl+", "Hyper+A", "Ctrl+Foo", "Ctrl+é", "F13", "Ctrl+Plus"} {
		if got, err := parseCombo(bad); err == nil {
			t.Errorf("parseCombo(%q) = %#x, want an error", bad, got)
		}
	}
}

// Key sends the chord through the RemoteDesktop session: modifiers go down
// first, the key goes down and up, then the modifiers come up in reverse.
func TestKeySendsChordThroughPortal(t *testing.T) {
	r := newInputRig(t, "kate", false)
	if err := r.in.Key(context.Background(), "Ctrl+Shift+T"); err != nil {
		t.Fatal(err)
	}
	want := []keyEvent{
		{keysymControlL, true}, {keysymShiftL, true}, {'t', true},
		{'t', false}, {keysymShiftL, false}, {keysymControlL, false},
	}
	if got := r.portal.keyLog(); !slices.Equal(got, want) {
		t.Errorf("key events = %+v, want %+v", got, want)
	}
	// An unknown key presses nothing.
	if err := r.in.Key(context.Background(), "Ctrl+Hyper"); err == nil {
		t.Error("unknown key accepted")
	}
	if got := len(r.portal.keyLog()); got != len(want) {
		t.Errorf("an unknown key sent events: %d", got)
	}
}
