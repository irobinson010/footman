package readaloud

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain text is unchanged", "Kate said hello.", "Kate said hello."},
		{"ansi colours go", "\x1b[1;31merror\x1b[0m: no such file", "error: no such file"},
		{"ansi cursor moves and titles go", "\x1b[2K\x1b[1Gdone\x1b]0;Sam Lee@box\x07 ok", "done ok"},
		{"control characters go", "a\x00b\x07c\x08d", "abcd"},
		{"box drawing goes", "┌──────┐\n│ Noah │\n└──────┘", "Noah"},
		{"progress bar blocks go", "downloading ████████░░ 80%", "downloading 80%"},
		{"braille spinner goes", "⠋ building", "building"},
		{"icon font marks go", " main", "main"},
		{"a rule of dashes goes", "Title\n-----------\nBody", "Title\n\nBody"},
		{"a rule of equals mid line", "a ======== b", "a b"},
		{"three dots stay", "Wait... what", "Wait... what"},
		{"four dots go", "Wait.... what", "Wait what"},
		{"a line of only punctuation goes", "one\n*** ---\ntwo", "one\n\ntwo"},
		{"url becomes a link to the host", "see https://www.example.com/a/b?c=1 now", "see a link to example.com now"},
		{"url keeps the trailing full stop", "Go to https://docs.example.org/guide.", "Go to a link to docs.example.org."},
		{"url in brackets", "(see http://localhost:3000/x)", "(see a link to localhost)"},
		{"bare www address", "visit www.example.net/page today", "visit a link to example.net today"},
		{"two urls", "https://a.example.com and https://b.example.com", "a link to a.example.com and a link to b.example.com"},
		{"blank lines squeeze", "\n\none\n\n\n\ntwo\n\n", "one\n\ntwo"},
		{"spaces and tabs squeeze", "a \t  b", "a b"},
		{"crlf", "one\r\ntwo\r\n", "one\ntwo"},
		{"non breaking space", "a b", "a b"},
		{"empty", "", ""},
		{"nothing sayable", "┌─┐\n└─┘\n----", ""},
		{"wrapped sentence is joined",
			"This is a long line of prose that a narrow window wrapped\nin the middle of a sentence and goes on.",
			"This is a long line of prose that a narrow window wrapped in the middle of a sentence and goes on."},
		{"a sentence end is not joined",
			"This is a long line of prose that ends its sentence here.\nnext line starts in lower case",
			"This is a long line of prose that ends its sentence here.\nnext line starts in lower case"},
		{"a short list is not joined", "apples\nbananas\ncherries", "apples\nbananas\ncherries"},
		{"an upper case start is not joined",
			"This is a long line of prose without any full stop at its end\nNoah said so",
			"This is a long line of prose without any full stop at its end\nNoah said so"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Clean(c.in); got != c.want {
				t.Errorf("Clean(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestCleanOutputKeepsLinesApart(t *testing.T) {
	in := "npm warn deprecated inflight@1.0.6: this module is not supported and leaks memory\nnpm warn deprecated glob@7.2.3: old versions of glob are not supported"
	if got := CleanOutput(in); got != in {
		t.Errorf("CleanOutput joined lines: %q", got)
	}
}

func TestHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.Example.com/x": "example.com",
		"http://localhost:8080/":    "localhost",
		"example.org/path":          "example.org",
		"ftp://files.example.net/a": "files.example.net",
		"https:///nohost":           "",
	} {
		if got := Host(in); got != want {
			t.Errorf("Host(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLimit(t *testing.T) {
	short := "One two three."
	if got, n := Limit(short, 100); got != short || n != 0 {
		t.Errorf("under the limit changed: %q %d", got, n)
	}
	if got, n := Limit(short, 0); got != short || n != 0 {
		t.Errorf("no limit changed: %q %d", got, n)
	}

	// Cuts at a sentence end when one is in the last fifth.
	text := "Alpha beta gamma delta. Epsilon zeta eta theta. Iota kappa lambda mu nu xi."
	got, n := Limit(text, 50)
	if want := "Alpha beta gamma delta. Epsilon zeta eta theta."; got != want {
		t.Errorf("sentence cut = %q, want %q", got, want)
	}
	if n != 6 {
		t.Errorf("skipped = %d, want 6", n)
	}

	// Else at a word, never inside one.
	words := strings.Repeat("wordy ", 30)
	got, n = Limit(words, 32)
	if strings.HasSuffix(got, "wor") || strings.HasSuffix(got, "w") || len([]rune(got)) > 32 {
		t.Errorf("word cut = %q", got)
	}
	if n+len(strings.Fields(got)) != 30 {
		t.Errorf("kept %d + skipped %d words, want 30", len(strings.Fields(got)), n)
	}

	// One long word is cut where it is.
	got, _ = Limit(strings.Repeat("x", 100), 10)
	if got != strings.Repeat("x", 10) {
		t.Errorf("long word cut = %q", got)
	}
}
