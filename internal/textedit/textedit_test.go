package textedit

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/platform"
)

func rng(s, e int) platform.TextRange { return platform.TextRange{Start: s, End: e} }

func texts(b *Buffer, rs []platform.TextRange) []string {
	var out []string
	for _, r := range rs {
		s, _ := b.Slice(r)
		out = append(out, s)
	}
	return out
}

// threeParas is the "replace brown with red" fixture: three paragraphs, one
// element each, with "brown" in each and "cat"/"category" mixed in.
const (
	p1 = "The quick brown fox jumps over the lazy dog."
	p2 = "A cat saw a category of brown things."
	p3 = "Nothing here but brown."
)

func threeParas() *Buffer { return NewBuffer([]string{p1, p2, p3}, BufferOpts{}) }

func TestReplaceBrownNearestCaret(t *testing.T) {
	buf := threeParas()
	res := Find(buf, "brown", Opts{})
	if res.Tier != TierExact || len(res.Hits) != 3 {
		t.Fatalf("tier %d hits %d", res.Tier, len(res.Hits))
	}
	// caret in the second paragraph, just after "A cat"
	caret := len([]rune(p1)) + 1 + 5
	c := NewCandidates(res.Hits, caret)
	cur, _ := c.Current()
	if cur.Range.Start != len([]rune(p1))+1+len([]rune("A cat saw a category of ")) {
		t.Fatalf("nearest = %v", cur.Range)
	}
	plan, err := Plan(buf, Intent{Op: OpReplace, Target: cur.Range, Text: "red"}, PlanOpts{})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := Apply(buf.Text(), plan)
	want := strings.Join([]string{p1, "A cat saw a category of red things.", p3}, "\n")
	if got != want {
		t.Errorf("got %q", got)
	}
	if plan.Destructive {
		t.Error("small replace must not be destructive")
	}
	if sp := plan.Edits[0].Spans; len(sp) != 1 || sp[0].Element != 1 {
		t.Errorf("spans = %+v", sp)
	}

	// "the second one" is the second nearest: paragraph 3's "brown" is 2
	// paragraphs... distances decide.
	second, ok := c.Nth(2)
	if !ok {
		t.Fatal("no second")
	}
	d := func(h Hit) int { return abs(h.Range.Start - caret) }
	nearest, _ := NewCandidates(res.Hits, caret).Nth(1)
	if d(second) < d(nearest) {
		t.Errorf("second %v nearer than first %v", second.Range, nearest.Range)
	}
	if third, _ := c.Nth(3); third == second || third == nearest {
		t.Errorf("Nth not distinct")
	}
	if _, ok := c.Nth(4); ok {
		t.Error("Nth(4) should fail")
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func TestCatSkipsCategory(t *testing.T) {
	buf := FromString("The category has a cat. Cats like the Category.")
	res := Find(buf, "cat", Opts{})
	if res.Tier != TierExact || len(res.Hits) != 1 || res.Hits[0].Text != "cat" {
		t.Fatalf("%+v", res)
	}
	sub := Find(buf, "cat", Opts{Substring: true})
	if len(sub.Hits) != 4 {
		t.Errorf("substring hits = %d, want 4: %+v", len(sub.Hits), sub.Hits)
	}
}

func TestFindTiers(t *testing.T) {
	tests := []struct {
		name, text, query string
		tier              Tier
		want              []string
	}{
		{"exact case and punctuation", "Say Hello, World! now", "hello world", TierExact, []string{"Hello, World"}},
		{"smart quote", "it’s done", "it's done", TierExact, []string{"it’s done"}},
		{"hyphen", "a well-known fact", "well known", TierExact, []string{"well-known"}},
		{"whitespace", "a  big\n dog", "big dog", TierExact, []string{"big\n dog"}},
		{"number words to digits", "Call me at 21 today", "twenty one", TierSpeech, []string{"21"}},
		{"digits to number words", "twenty one apples", "21", TierSpeech, []string{"twenty one"}},
		{"thousands", "it cost 2,500 dollars", "two thousand five hundred", TierSpeech, []string{"2,500"}},
		{"hundred and", "room one hundred and five", "105", TierSpeech, []string{"one hundred and five"}},
		{"ordinal", "the 2nd floor", "second", TierSpeech, []string{"2nd"}},
		{"homophone", "turn right here", "write", TierSpeech, []string{"right"}},
		{"accent", "a café menu", "cafe", TierSpeech, []string{"café"}},
		{"typo caught phonetically", "I did not recieve it", "receive", TierSpeech, []string{"recieve"}}, //nolint:misspell // deliberate typo
		{"fuzzy transposition", "a paragrpah here", "paragraph", TierFuzzy, []string{"paragrpah"}},       //nolint:misspell // deliberate typo
		{"fuzzy phrase", "the quikc brown fox", "quick brown", TierFuzzy, []string{"quikc brown"}},
		{"too short for fuzzy", "a cap", "cat", 0, nil},
		{"no hit", "hello", "zebra stripes", 0, nil},
		{"only punctuation query", "hello", "...", 0, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := FromString(tc.text)
			res := Find(buf, tc.query, Opts{})
			var got []string
			for _, h := range res.Hits {
				got = append(got, h.Text)
				if h.Tier != tc.tier {
					t.Errorf("hit tier %d", h.Tier)
				}
			}
			if res.Tier != tc.tier || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("tier %d hits %q, want tier %d %q", res.Tier, got, tc.tier, tc.want)
			}
		})
	}
}

func TestFindStopsAtFirstTier(t *testing.T) {
	// "right" is an exact hit; "write" in the same text must not appear.
	res := Find(FromString("write it right"), "right", Opts{})
	if res.Tier != TierExact || len(res.Hits) != 1 {
		t.Fatalf("%+v", res)
	}
	if got := Find(FromString("a paragrpah here"), "paragraph", Opts{MaxTier: TierSpeech}); len(got.Hits) != 0 { //nolint:misspell // deliberate typo
		t.Errorf("MaxTier ignored: %+v", got)
	}
	if got := Find(FromString("a a a a"), "a", Opts{Limit: 2}); len(got.Hits) != 2 {
		t.Errorf("Limit ignored: %d", len(got.Hits))
	}
}

func TestFindAcrossElements(t *testing.T) {
	buf := NewBuffer([]string{"first the quick", "brown fox"}, BufferOpts{})
	res := Find(buf, "quick brown", Opts{})
	if len(res.Hits) != 1 {
		t.Fatalf("%+v", res)
	}
	spans, err := buf.Spans(res.Hits[0].Range)
	if err != nil {
		t.Fatal(err)
	}
	want := []Span{{0, rng(10, 15)}, {1, rng(0, 5)}}
	if !reflect.DeepEqual(spans, want) {
		t.Errorf("spans = %+v", spans)
	}
}

func TestNumbers(t *testing.T) {
	for in, want := range map[string]string{
		"twenty one": "21", "twenty-one": "21", "one hundred and five": "105",
		"two thousand twenty six": "2026", "twenty first": "21st", "second": "2nd",
		"eleventh": "11th", "one million two thousand": "1002000", "a hundred": "a 100",
		"forty two": "42", "ten five": "10 5", "one one": "1 1", "zero": "0",
		"hundred": "100", "twelfth": "12th", "three hundred": "300", "22nd": "22nd",
	} {
		var parts []string
		for _, tk := range mergeNumbers(Tokenize(in)) {
			parts = append(parts, tk.Text)
		}
		if got := strings.Join(parts, " "); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]int{"second": 2, "2nd": 2, "twenty second": 22, "third": 3, "11th": 11, "100th": 100} {
		if got, ok := ParseOrdinal(in); !ok || got != want {
			t.Errorf("ParseOrdinal(%q) = %d, %v", in, got, ok)
		}
	}
	for _, in := range []string{"two", "banana", "12nd", "1st 2nd", ""} {
		if n, ok := ParseOrdinal(in); ok {
			t.Errorf("ParseOrdinal(%q) = %d", in, n)
		}
	}
	if n, ok := ParseNumber("twenty one"); !ok || n != 21 {
		t.Errorf("ParseNumber = %d %v", n, ok)
	}
}

func TestPhoneticKey(t *testing.T) {
	same := [][2]string{{"write", "right"}, {"their", "there"}, {"knight", "night"}, {"phone", "fone"},
		{"to", "too"}, {"whether", "weather"}, {"wrap", "rap"}}
	for _, p := range same {
		if a, b := PhoneticKey(p[0]), PhoneticKey(p[1]); a != b || a == "" {
			t.Errorf("%s=%q %s=%q", p[0], a, p[1], b)
		}
	}
	for _, p := range [][2]string{{"cat", "dog"}, {"brown", "red"}, {"sentence", "paragraph"}} {
		if PhoneticKey(p[0]) == PhoneticKey(p[1]) {
			t.Errorf("%s and %s collide", p[0], p[1])
		}
	}
	if PhoneticKey("123") != "" || PhoneticKey("") != "" {
		t.Error("non-letters should give empty key")
	}
}

func TestCandidatesCursor(t *testing.T) {
	buf := FromString("x a x b x c x d x")
	res := Find(buf, "x", Opts{})
	// x at 0,4,8,12,16; caret 8 on the middle one.
	c := NewCandidates(res.Hits, 8)
	if h, _ := c.Current(); h.Range.Start != 8 {
		t.Fatalf("start %v", h.Range)
	}
	var order []int
	for _, h := range c.Announced() {
		order = append(order, h.Range.Start)
	}
	// ties go forward: 12 before 4, 16 before 0
	if want := []int{8, 4, 12, 0, 16}; !reflect.DeepEqual(order, want) {
		t.Errorf("announced %v, want %v", order, want)
	}
	if h, _ := c.Nth(2); h.Range.Start != 4 || c.Position() != 2 {
		t.Errorf("Nth(2) = %v pos %d", h.Range, c.Position())
	}
	if h, _ := c.Next(); h.Range.Start != 8 {
		t.Errorf("Next = %v", h.Range)
	}
	if h, _ := c.Prev(); h.Range.Start != 4 {
		t.Errorf("Prev = %v", h.Range)
	}
	c.LastInDocument()
	if _, ok := c.Next(); ok {
		t.Error("Next past the end should fail")
	}
	if h, _ := c.Last(); h.Range.Start != 16 {
		t.Errorf("Last (announced) = %v", h.Range)
	}
	if h, _ := c.LastInDocument(); h.Range.Start != 16 {
		t.Errorf("LastInDocument = %v", h.Range)
	}
	if h, _ := c.FirstInDocument(); h.Range.Start != 0 {
		t.Errorf("FirstInDocument = %v", h.Range)
	}
	// equal distance: the later one is announced first
	tie := NewCandidates(Find(FromString("x  x"), "x", Opts{}).Hits, 2)
	if h, _ := tie.Current(); h.Range.Start != 3 {
		t.Errorf("tie should go forward, got %v", h.Range)
	}
	empty := NewCandidates(nil, 0)
	if _, ok := empty.Current(); ok || empty.Len() != 0 {
		t.Error("empty candidates")
	}
	if _, ok := empty.Next(); ok {
		t.Error("empty Next")
	}
}

func TestBufferTruncationAndLocate(t *testing.T) {
	b := NewBuffer([]string{"abc", "def", "ghi"}, BufferOpts{MaxRunes: 6})
	if !b.Truncated || b.Text() != "abc\nde" {
		t.Errorf("truncated=%v text=%q", b.Truncated, b.Text())
	}
	b = NewBuffer([]string{"abc", "", "ghi"}, BufferOpts{})
	for off, want := range map[int][2]int{0: {0, 0}, 3: {0, 3}, 4: {1, 0}, 5: {2, 0}, 8: {2, 3}} {
		e, rel, ok := b.Locate(off)
		if !ok || e != want[0] || rel != want[1] {
			t.Errorf("Locate(%d) = %d,%d,%v", off, e, rel, ok)
		}
	}
	if _, _, ok := b.Locate(9); ok {
		t.Error("Locate past the end")
	}
	if _, err := b.Spans(rng(0, 99)); !errors.Is(err, platform.ErrRange) {
		t.Errorf("err = %v", err)
	}
	e := NewBuffer(nil, BufferOpts{})
	if _, _, ok := e.Locate(0); ok {
		t.Error("empty buffer has no element")
	}
}

func TestEmbeddedPlaceholder(t *testing.T) {
	b := NewBuffer([]string{"see \uFFFC here"}, BufferOpts{})
	if res := Find(b, "see here", Opts{}); len(res.Hits) != 1 {
		t.Errorf("placeholder should be skipped as punctuation: %+v", res)
	}
	p, err := Plan(b, Intent{Op: OpDelete, Target: rng(3, 6)}, PlanOpts{NoTidy: true})
	if err != nil || !p.Destructive || !strings.Contains(p.Reason, "embedded") {
		t.Errorf("plan = %+v err %v", p, err)
	}
}

func TestSegments(t *testing.T) {
	text := "Dr. Smith went home. He said, \"No way!\" Then e.g. Bob arrived at 5 p.m. Everyone cheered. " +
		"Pi is 3.14 today. See https://example.com/a.b for J. R. R. Tolkien... Then it ended?! Yes."
	b := FromString(text)
	got := texts(b, b.Sentences())
	want := []string{
		"Dr. Smith went home.",
		"He said, \"No way!\"",
		"Then e.g. Bob arrived at 5 p.m.",
		"Everyone cheered.",
		"Pi is 3.14 today.",
		"See https://example.com/a.b for J. R. R. Tolkien...",
		"Then it ended?!",
		"Yes.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sentences:\n got %q\nwant %q", got, want)
	}
}

func TestSentenceAtCaret(t *testing.T) {
	b := FromString("One two.  Three four. Five.")
	// sentences: [0,8) [10,21) [22,27)
	tests := map[int]string{
		0: "One two.", 4: "One two.", 8: "One two.", // end of first
		9:  "One two.", // in the gap
		10: "Three four.", 15: "Three four.", 21: "Three four.",
		22: "Five.", 27: "Five.",
	}
	for off, want := range tests {
		r, ok := b.Segment(Sentence, off)
		if s, _ := b.Slice(r); !ok || s != want {
			t.Errorf("Sentence at %d = %q, want %q", off, s, want)
		}
	}
	if _, ok := b.Segment(Sentence, 99); ok {
		t.Error("offset past the end")
	}
}

func TestWordLineParagraph(t *testing.T) {
	b := FromString("hello wor\u0301ld  foo\r\nline two\n\n\npara two here")
	word := func(off int) string {
		r, ok := b.Segment(Word, off)
		s, _ := b.Slice(r)
		if !ok {
			return "<none>"
		}
		return s
	}
	for off, want := range map[int]string{0: "hello", 5: "hello", 6: "wor\u0301ld", 11: "wor\u0301ld", 12: "wor\u0301ld", 13: "foo", 14: "foo"} {
		if got := word(off); got != want {
			t.Errorf("Word at %d = %q, want %q", off, got, want)
		}
	}
	if got := word(b.Len()); got != "here" {
		t.Errorf("Word at end = %q", got)
	}
	line := func(off int) string {
		r, _ := b.Segment(Line, off)
		s, _ := b.Slice(r)
		return s
	}
	if got := line(2); got != "hello wor\u0301ld  foo" {
		t.Errorf("line = %q", got)
	}
	if got := line(20); got != "line two" {
		t.Errorf("line = %q", got)
	}
	para := func(off int) string {
		r, _ := b.Segment(Paragraph, off)
		s, _ := b.Slice(r)
		return s
	}
	if got := para(2); got != "hello wor\u0301ld  foo\r\nline two" {
		t.Errorf("para = %q", got)
	}
	if got := para(b.Len() - 1); got != "para two here" {
		t.Errorf("para = %q", got)
	}
	// element boundaries are paragraph boundaries
	e := NewBuffer([]string{"one line", "second line"}, BufferOpts{})
	if got := texts(e, e.Paragraphs()); !reflect.DeepEqual(got, []string{"one line", "second line"}) {
		t.Errorf("paragraphs = %q", got)
	}
	if _, ok := FromString("").Segment(Sentence, 0); ok {
		t.Error("empty buffer has no sentence")
	}
	if r, ok := FromString("").Segment(Line, 0); !ok || r != rng(0, 0) {
		t.Error("empty buffer has one empty line")
	}
	if _, ok := b.Segment(Unit(99), 0); ok {
		t.Error("bad unit")
	}
}

func TestPlan(t *testing.T) {
	text := "the quick brown fox jumps. The end"
	buf := FromString(text)
	at := func(s string) platform.TextRange {
		i := strings.Index(text, s)
		return rng(i, i+len(s))
	}
	tests := []struct {
		name string
		in   Intent
		opts PlanOpts
		want string
	}{
		{"replace", Intent{Op: OpReplace, Target: at("brown"), Text: "red"}, PlanOpts{}, "the quick red fox jumps. The end"},
		{"delete middle word eats one space", Intent{Op: OpDelete, Target: at("brown")}, PlanOpts{}, "the quick fox jumps. The end"},
		{"delete before punctuation", Intent{Op: OpDelete, Target: at("jumps")}, PlanOpts{}, "the quick brown fox. The end"},
		{"delete exact", Intent{Op: OpDelete, Target: at("brown")}, PlanOpts{NoTidy: true}, "the quick  fox jumps. The end"},
		{"insert after adds space", Intent{Op: OpInsertAfter, Target: at("quick"), Text: "and fast"}, PlanOpts{}, "the quick and fast brown fox jumps. The end"},
		{"insert before adds space", Intent{Op: OpInsertBefore, Target: at("brown"), Text: "very"}, PlanOpts{}, "the quick very brown fox jumps. The end"},
		{"insert punctuation no space", Intent{Op: OpInsertAfter, Target: at("jumps"), Text: ","}, PlanOpts{}, "the quick brown fox jumps,. The end"},
		{"insert after exact", Intent{Op: OpInsertAfter, Target: at("quick"), Text: "!"}, PlanOpts{NoTidy: true}, "the quick! brown fox jumps. The end"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Plan(buf, tc.in, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := Apply(text, p)
			if got != tc.want {
				t.Errorf("got %q want %q", got, tc.want)
			}
			if p.Destructive {
				t.Error("unexpectedly destructive")
			}
		})
	}

	p, _ := Plan(buf, Intent{Op: OpSelect, Target: at("fox")}, PlanOpts{})
	if p.Select != at("fox") || len(p.Edits) != 0 {
		t.Errorf("select plan %+v", p)
	}
	p, _ = Plan(buf, Intent{Op: OpMoveTo, Target: at("fox")}, PlanOpts{})
	if p.Select != rng(at("fox").End, at("fox").End) {
		t.Errorf("move plan %+v", p)
	}
	p, _ = Plan(buf, Intent{Op: OpMoveTo, Target: at("fox"), AtStart: true}, PlanOpts{})
	if p.Select != rng(at("fox").Start, at("fox").Start) {
		t.Errorf("move at start %+v", p)
	}
	if _, err := Plan(buf, Intent{Op: OpDelete, Target: rng(3, 3)}, PlanOpts{}); !errors.Is(err, ErrEmptyTarget) {
		t.Errorf("empty delete err = %v", err)
	}
	if _, err := Plan(buf, Intent{Op: OpDelete, Target: rng(0, 999)}, PlanOpts{}); !errors.Is(err, platform.ErrRange) {
		t.Errorf("range err = %v", err)
	}
	if _, err := Plan(buf, Intent{Op: 99, Target: rng(0, 1)}, PlanOpts{}); err == nil {
		t.Error("unknown op accepted")
	}
}

func TestPlanDestructive(t *testing.T) {
	long := strings.Repeat("word ", 60) // 300 runes
	buf := FromString("keep this. " + long)
	p, _ := Plan(buf, Intent{Op: OpDelete, Target: rng(11, buf.Len())}, PlanOpts{})
	if !p.Destructive || !strings.Contains(p.Reason, "characters") {
		t.Errorf("long delete: %+v", p)
	}
	p, _ = Plan(buf, Intent{Op: OpDelete, Target: rng(11, buf.Len())}, PlanOpts{LargeEdit: 1000})
	if p.Destructive {
		t.Errorf("limit not honored: %+v", p)
	}
	small := FromString("  hello there ")
	p, _ = Plan(small, Intent{Op: OpDelete, Target: rng(2, 13)}, PlanOpts{})
	if !p.Destructive || !strings.Contains(p.Reason, "all the text") {
		t.Errorf("delete all: %+v", p)
	}
	p, _ = Plan(small, Intent{Op: OpReplace, Target: rng(2, 13), Text: "bye"}, PlanOpts{})
	if !p.Destructive {
		t.Errorf("replace all should be destructive: %+v", p)
	}
	p, _ = Plan(small, Intent{Op: OpInsertAfter, Target: rng(2, 7), Text: "x"}, PlanOpts{})
	if p.Destructive {
		t.Errorf("insert is not destructive: %+v", p)
	}
}

func TestNormalizeMap(t *testing.T) {
	n := Normalize("  It’s a Well-Known ÉCOLE!  ")
	if n.Text != "its a well known école" {
		t.Errorf("text = %q", n.Text)
	}
	src := []rune("  It’s a Well-Known ÉCOLE!  ")
	if s, e, ok := n.Source(0, 3); !ok || string(src[s:e]) != "It’s" {
		t.Errorf("source = %q", string(src[s:e]))
	}
	if _, _, ok := n.Source(3, 3); ok {
		t.Error("empty range should fail")
	}
}
