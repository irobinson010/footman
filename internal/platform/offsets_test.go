package platform

import "testing"

// "a😀é!" is four runes: a (1 unit), the emoji (2 UTF-16 units, 4 bytes), é
// (1 unit, 2 bytes) and ! (1 unit).
const mixed = "a😀é!"

func TestOffsetConversions(t *testing.T) {
	type pt struct{ rune, u16, byt int }
	for _, p := range []pt{{0, 0, 0}, {1, 1, 1}, {2, 3, 5}, {3, 4, 7}, {4, 5, 8}} {
		if got, ok := RuneToUTF16(mixed, p.rune); !ok || got != p.u16 {
			t.Errorf("RuneToUTF16(%d) = %d, %v; want %d", p.rune, got, ok, p.u16)
		}
		if got, ok := UTF16ToRune(mixed, p.u16); !ok || got != p.rune {
			t.Errorf("UTF16ToRune(%d) = %d, %v; want %d", p.u16, got, ok, p.rune)
		}
		if got, ok := RuneToByte(mixed, p.rune); !ok || got != p.byt {
			t.Errorf("RuneToByte(%d) = %d, %v; want %d", p.rune, got, ok, p.byt)
		}
		if got, ok := ByteToRune(mixed, p.byt); !ok || got != p.rune {
			t.Errorf("ByteToRune(%d) = %d, %v; want %d", p.byt, got, ok, p.rune)
		}
	}
}

func TestOffsetsRejectBadInput(t *testing.T) {
	if _, ok := UTF16ToRune(mixed, 2); ok {
		t.Error("UTF-16 offset inside a surrogate pair was accepted")
	}
	if _, ok := ByteToRune(mixed, 2); ok {
		t.Error("byte offset inside a rune was accepted")
	}
	for _, n := range []int{-1, 5} {
		if _, ok := RuneToUTF16(mixed, n); ok {
			t.Errorf("RuneToUTF16(%d) accepted", n)
		}
		if _, ok := RuneToByte(mixed, n); ok {
			t.Errorf("RuneToByte(%d) accepted", n)
		}
	}
	if _, ok := UTF16ToRune(mixed, 6); ok {
		t.Error("UTF-16 offset past the end accepted")
	}
	if _, ok := UTF16ToRune(mixed, -1); ok {
		t.Error("negative UTF-16 offset accepted")
	}
	if _, ok := ByteToRune(mixed, 9); ok {
		t.Error("byte offset past the end accepted")
	}
}

func TestSliceRunes(t *testing.T) {
	for _, c := range []struct {
		r    TextRange
		want string
		ok   bool
	}{
		{TextRange{0, 4}, mixed, true},
		{TextRange{1, 3}, "😀é", true},
		{TextRange{2, 2}, "", true},
		{TextRange{4, 4}, "", true},
		{TextRange{3, 5}, "", false},
		{TextRange{3, 2}, "", false},
		{TextRange{-1, 2}, "", false},
	} {
		got, ok := SliceRunes(mixed, c.r)
		if got != c.want || ok != c.ok {
			t.Errorf("SliceRunes(%v) = %q, %v; want %q, %v", c.r, got, ok, c.want, c.ok)
		}
	}
}

func TestStateCapabilityRect(t *testing.T) {
	s := StateFocused | StateEditable
	if !s.Has(StateFocused) || s.Has(StateShowing) || !s.Has(StateFocused|StateEditable) || s.Has(StateFocused|StateShowing) {
		t.Error("State.Has")
	}
	c := CapText | CapAction
	if !c.Has(CapText) || c.Has(CapEditableText) {
		t.Error("Capability.Has")
	}
	if !(Rect{}).Empty() || (Rect{1, 2, 3, 4}).Empty() {
		t.Error("Rect.Empty")
	}
	if (TextRange{2, 5}).Len() != 3 || !(TextRange{3, 3}).Empty() {
		t.Error("TextRange")
	}
	if !RoleButton.IsActionable() || RoleText.IsActionable() || RolePassword.IsActionable() {
		t.Error("Role.IsActionable")
	}
}
