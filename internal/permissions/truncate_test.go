package permissions

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The action log caps each field, never cutting a character in half.
func TestTruncateKeepsRunesWhole(t *testing.T) {
	if got := truncate("short"); got != "short" {
		t.Errorf("short = %q", got)
	}
	exact := strings.Repeat("a", maxField)
	if got := truncate(exact); got != exact {
		t.Error("a field exactly at the cap was changed")
	}
	// "é" is two bytes, so the cap falls in the middle of one.
	in := strings.Repeat("a", maxField-1) + "é" + "tail"
	got := truncate(in)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("not cut on a rune boundary: %q", got[len(got)-8:])
	}
	if len(got) > maxField+len("…") {
		t.Errorf("len = %d", len(got))
	}
}
