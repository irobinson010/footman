package textedit

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/platform"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.txt")

// tricky is the corpus shared by the golden file and the fuzz seeds.
var tricky = []struct{ name, text string }{
	{"abbreviations", "Mr. and Mrs. Jones met Dr. Who at 5 p.m. on Main St. Then they left. It was etc. and more."},
	{"initials and urls", "J. R. R. Tolkien wrote it. See https://example.com/a.b?c=1. Version 3.14.2 is out."},
	{"ellipsis", "Well... maybe. Or not\u2026 Then again, who knows? Yes!"},
	{"quotes", "He said, \u201cStop!\u201d Then he left. \"Why?\" she asked. 'Fine.' It's over."},
	{"smart quotes inside words", "Don\u2019t go. It\u2019s Jane\u2019s book."},
	{"emoji", "I love it \U0001F600. Do you? \U0001F44D\U0001F3FD Yes!"},
	{"crlf", "Line one.\r\nLine two continues\r\nhere.\r\n\r\nNew paragraph."},
	{"rtl", "\u0645\u0631\u062D\u0628\u0627 \u0628\u0627\u0644\u0639\u0627\u0644\u0645. \u0643\u064A\u0641 \u062D\u0627\u0644\u0643\u061F \u0634\u0643\u0631\u0627."},
	{"combining marks", "Cafe\u0301 is open. Nai\u0308ve people e\u0301at there."},
	{"cjk", "\u4eca\u5929\u5929\u6c14\u5f88\u597d\u3002\u6211\u4eec\u53bb\u516c\u56ed\uff01\u4f60\u6765\u5417\uff1f"},
	{"numbers", "Call twenty one people. The 2nd floor costs 1,000 dollars or one thousand."},
	{"blank lines and spaces", "  leading space.   Two   spaces.  \n\n\n  Third paragraph  \n"},
	{"no terminator", "just a fragment with no end"},
	{"lowercase after period", "version 1.0 is out. then 2.0 follows. Finally 3.0."},
	{"embedded", "Image \uFFFC here. Next one \uFFFC\uFFFC there."},
	{"empty", ""},
	{"only punctuation", "?!... ..."},
}

func render(b *Buffer, name string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "== %s\ntext: %q\n", name, b.Text())
	n := Normalize(b.Text())
	fmt.Fprintf(&sb, "normalized: %q\n", n.Text)
	for _, u := range []struct {
		name string
		rs   []platform.TextRange
	}{{"sentences", b.Sentences()}, {"paragraphs", b.Paragraphs()}, {"words", b.Words()}} {
		fmt.Fprintf(&sb, "%s:\n", u.name)
		for _, r := range u.rs {
			s, _ := b.Slice(r)
			fmt.Fprintf(&sb, "  [%d,%d) %q\n", r.Start, r.End, s)
		}
	}
	return sb.String()
}

func TestGolden(t *testing.T) {
	var sb strings.Builder
	for _, c := range tricky {
		sb.WriteString(render(FromString(c.text), c.name))
	}
	got := sb.String()
	const path = "testdata/golden.txt"
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("golden mismatch; run go test -run Golden -update and review the diff\n%s", firstDiff(string(want), got))
	}
}

func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) && i < len(g); i++ {
		if w[i] != g[i] {
			return fmt.Sprintf("line %d:\n want %s\n  got %s", i+1, w[i], g[i])
		}
	}
	return fmt.Sprintf("length differs: want %d lines, got %d", len(w), len(g))
}

func TestLongLine(t *testing.T) {
	start := time.Now()
	long := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 4000) // ~180k runes
	b := FromString(long + "needle here")
	if res := Find(b, "needle", Opts{}); len(res.Hits) != 1 {
		t.Fatalf("hits = %d", len(res.Hits))
	}
	if n := len(b.Sentences()); n != 4000 {
		t.Errorf("sentences = %d", n)
	}
	if res := Find(b, "lazzy", Opts{}); res.Tier != TierSpeech && res.Tier != TierFuzzy {
		t.Errorf("tier = %d", res.Tier)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
}

func checkRanges(t *testing.T, b *Buffer, name string, rs []platform.TextRange, ordered bool) {
	t.Helper()
	prev := 0
	for _, r := range rs {
		if !b.Valid(r) {
			t.Fatalf("%s: range %v outside buffer of %d", name, r, b.Len())
		}
		if ordered && r.Start < prev {
			t.Fatalf("%s: range %v overlaps or precedes %d", name, r, prev)
		}
		prev = r.End
	}
}

func seed(f *testing.F) {
	for _, c := range tricky {
		f.Add(c.text, "the")
	}
	f.Add("The cat saw a category of cats.\nAnother cat.", "cat")
	f.Add("twenty one and 21 and twenty-first", "21")
	f.Add("recieve receive reciev", "receive") //nolint:misspell // deliberate typo
}

func FuzzNormalize(f *testing.F) {
	seed(f)
	f.Fuzz(func(t *testing.T, text, _ string) {
		src := []rune(text)
		n := Normalize(text)
		nr := []rune(n.Text)
		if len(n.Orig) != len(nr) {
			t.Fatalf("map has %d entries for %d runes", len(n.Orig), len(nr))
		}
		prev := 0
		for i, o := range n.Orig {
			if o < prev || o >= len(src) {
				t.Fatalf("Orig[%d] = %d (prev %d, source %d runes)", i, o, prev, len(src))
			}
			prev = o
			if nr[i] != ' ' && unicode.ToLower(src[o]) != nr[i] {
				t.Fatalf("rune %d is %q but maps to source %q", i, nr[i], src[o])
			}
		}
		if len(nr) > 0 {
			s, e, ok := n.Source(0, len(nr))
			if !ok || s < 0 || e > len(src) || s >= e {
				t.Fatalf("Source = %d,%d,%v", s, e, ok)
			}
			if again := Normalize(string(src[s:e])); again.Text != n.Text {
				t.Fatalf("round trip %q != %q", again.Text, n.Text)
			}
		}
	})
}

func FuzzFind(f *testing.F) {
	seed(f)
	f.Fuzz(func(t *testing.T, text, query string) {
		b := NewBuffer(strings.Split(text, "\n\n"), BufferOpts{})
		for _, opts := range []Opts{{}, {Substring: true}} {
			res := Find(b, query, opts)
			prev := -1
			for _, h := range res.Hits {
				if !b.Valid(h.Range) || h.Range.Start >= h.Range.End {
					t.Fatalf("hit %v outside buffer of %d", h.Range, b.Len())
				}
				if h.Range.Start < prev {
					t.Fatalf("hits out of order or overlapping: %v after %d", h.Range, prev)
				}
				prev = h.Range.End
				if s, _ := b.Slice(h.Range); s != h.Text || h.Tier != res.Tier {
					t.Fatalf("hit %+v inconsistent", h)
				}
			}
			c := NewCandidates(res.Hits, b.Len()/2)
			if c.Len() != len(res.Hits) || len(c.Announced()) != len(res.Hits) {
				t.Fatal("candidates lost hits")
			}
			if h, ok := c.Current(); ok {
				for _, op := range []Op{OpReplace, OpDelete, OpInsertAfter, OpInsertBefore, OpSelect, OpMoveTo} {
					p, err := Plan(b, Intent{Op: op, Target: h.Range, Text: "x"}, PlanOpts{})
					if err != nil {
						t.Fatalf("plan %v: %v", op, err)
					}
					if _, err := Apply(b.Text(), p); err != nil {
						t.Fatalf("apply %v: %v", op, err)
					}
				}
			}
		}
	})
}

func FuzzSegment(f *testing.F) {
	seed(f)
	f.Fuzz(func(t *testing.T, text, _ string) {
		b := NewBuffer(strings.Split(text, "\n\n"), BufferOpts{})
		checkRanges(t, b, "sentences", b.Sentences(), true)
		checkRanges(t, b, "paragraphs", b.Paragraphs(), true)
		checkRanges(t, b, "lines", b.Lines(), true)
		checkRanges(t, b, "words", b.Words(), true)
		for _, r := range b.Sentences() {
			if r.Start >= r.End {
				t.Fatalf("empty sentence %v", r)
			}
			if s, _ := b.Slice(r); strings.TrimSpace(s) != s {
				t.Fatalf("sentence %q has edge white space", s)
			}
		}
		step := max(1, b.Len()/200)
		for off := 0; off <= b.Len(); off += step {
			for _, u := range []Unit{Word, Line, Sentence, Paragraph} {
				if r, ok := b.Segment(u, off); ok && !b.Valid(r) {
					t.Fatalf("unit %d at %d = %v outside buffer of %d", u, off, r, b.Len())
				}
			}
			if e, rel, ok := b.Locate(off); !ok || e < 0 || rel < 0 {
				t.Fatalf("Locate(%d) = %d,%d,%v", off, e, rel, ok)
			}
		}
		if _, ok := b.Segment(Word, b.Len()+1); ok {
			t.Fatal("offset past the end accepted")
		}
		_ = utf8.RuneCountInString(text)
	})
}
