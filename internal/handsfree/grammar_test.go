package handsfree

import (
	"reflect"
	"testing"

	"github.com/irobinson010/footman/internal/textedit"
)

func ph(s string) Target { return Target{Kind: TargetPhrase, Phrase: s} }
func unit(u textedit.Unit, w Which) Target {
	return Target{Kind: TargetUnit, Unit: u, Which: w}
}

func TestParseEdit(t *testing.T) {
	cases := []struct {
		in   string
		want Command
	}{
		{"find brown", Command{Op: OpFind, Target: ph("brown")}},
		{"Find the word brown.", Command{Op: OpFind, Target: ph("brown")}},
		{"please find budget report", Command{Op: OpFind, Target: ph("budget report")}},
		{"go to brown", Command{Op: OpFind, Target: ph("brown")}},
		{"select brown", Command{Op: OpSelect, Target: ph("brown")}},
		{"select the last sentence", Command{Op: OpSelect, Target: unit(textedit.Sentence, WhichLast)}},
		{"select this paragraph", Command{Op: OpSelect, Target: unit(textedit.Paragraph, WhichThis)}},
		{"select this line", Command{Op: OpSelect, Target: unit(textedit.Line, WhichThis)}},
		{"select this word", Command{Op: OpSelect, Target: unit(textedit.Word, WhichThis)}},
		{"select the second paragraph", Command{Op: OpSelect, Target: Target{Kind: TargetUnit, Unit: textedit.Paragraph, Which: WhichNth, N: 2}}},
		{"select the next sentence", Command{Op: OpSelect, Target: unit(textedit.Sentence, WhichNext)}},
		{"select all", Command{Op: OpSelect, Target: Target{Kind: TargetAll}}},
		{"select from hello to goodbye", Command{Op: OpSelect, Target: Target{Kind: TargetRange, Phrase: "hello", To: "goodbye"}}},
		{"replace brown with red", Command{Op: OpReplace, Target: ph("brown"), Text: "red"}},
		{"Replace brown with red.", Command{Op: OpReplace, Target: ph("brown"), Text: "red"}},
		{"replace all brown with red", Command{Op: OpReplace, Target: ph("brown"), Text: "red", All: true}},
		{"replace this with red", Command{Op: OpReplace, Target: Target{Kind: TargetSelection}, Text: "red"}},
		{"replace that with Kind Regards", Command{Op: OpReplace, Target: Target{Kind: TargetSelection}, Text: "Kind Regards"}},
		{"replace this sentence with it works", Command{Op: OpReplace, Target: unit(textedit.Sentence, WhichThis), Text: "it works"}},
		{"replace play with fire with water", Command{Op: OpReplace, Target: ph("play"), Text: "fire with water"}},
		{"delete brown", Command{Op: OpDelete, Target: ph("brown")}},
		{"delete that", Command{Op: OpDelete, Target: Target{Kind: TargetSelection}}},
		{"delete this sentence", Command{Op: OpDelete, Target: unit(textedit.Sentence, WhichThis)}},
		{"delete everything", Command{Op: OpDelete, Target: Target{Kind: TargetAll}}},
		{"after thanks write see you soon", Command{Op: OpInsertAfter, Target: ph("thanks"), Text: "see you soon"}},
		{"before hello write oh", Command{Op: OpInsertBefore, Target: ph("hello"), Text: "oh"}},
		{"after this sentence write thanks for reading", Command{Op: OpInsertAfter, Target: unit(textedit.Sentence, WhichThis), Text: "thanks for reading"}},
		{"insert 'kind regards' after thanks", Command{Op: OpInsertAfter, Target: ph("thanks"), Text: "kind regards"}},
		{"insert kind regards before thanks", Command{Op: OpInsertBefore, Target: ph("thanks"), Text: "kind regards"}},
		{"go to the end of the paragraph", Command{Op: OpGoto, Target: unit(textedit.Paragraph, WhichThis)}},
		{"go to the start of the line", Command{Op: OpGoto, Target: unit(textedit.Line, WhichThis), AtStart: true}},
		{"go to the end", Command{Op: OpGoto, Target: Target{Kind: TargetAll}}},
		{"go to the beginning of the document", Command{Op: OpGoto, Target: Target{Kind: TargetAll}, AtStart: true}},
		{"go to the end and write see you soon", Command{Op: OpGoto, Target: Target{Kind: TargetAll}, Text: "see you soon"}},
		{"go to the end of the paragraph and write more", Command{Op: OpGoto, Target: unit(textedit.Paragraph, WhichThis), Text: "more"}},
		{"move after thanks", Command{Op: OpGoto, Target: ph("thanks")}},
		{"move before thanks", Command{Op: OpGoto, Target: ph("thanks"), AtStart: true}},
		{"undo that", Command{Op: OpUndo}},
		{"undo", Command{Op: OpUndo}},
		{"put it back", Command{Op: OpPutBack}},
	}
	for _, c := range cases {
		got, ok := ParseEdit(c.in)
		if !ok {
			t.Errorf("ParseEdit(%q) = no match, want %+v", c.in, c.want)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseEdit(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestParseEditRejects(t *testing.T) {
	for _, in := range []string{
		"", "hello there", "replace", "replace brown", "replace with red", "replace brown with",
		"go back", "go up", "go to", "after", "after thanks", "insert", "insert hello",
		"what is the weather", "write hello world", "open notes", "press control t",
		"delete", "find", "select", "put the kettle on", "undo the changes to the repo",
	} {
		if c, ok := ParseEdit(in); ok {
			t.Errorf("ParseEdit(%q) = %+v, want no match", in, c)
		}
	}
}

func TestStrict(t *testing.T) {
	strict := map[string]bool{
		"replace brown with red": true, "after thanks write x": true, "go to the end and write x": true,
		"find a good pizza place": false, "go to youtube": false, "select all": false, "delete that": false, "undo that": false,
	}
	for in, want := range strict {
		c, ok := ParseEdit(in)
		if !ok {
			t.Fatalf("%q not parsed", in)
		}
		if c.Strict() != want {
			t.Errorf("Strict(%q) = %v, want %v", in, c.Strict(), want)
		}
	}
}

func TestParseReply(t *testing.T) {
	cases := map[string]Reply{
		"next":                          {Kind: ReplyNext},
		"Next one.":                     {Kind: ReplyNext},
		"previous":                      {Kind: ReplyPrevious},
		"the second one":                {Kind: ReplyNth, N: 2},
		"second one":                    {Kind: ReplyNth, N: 2},
		"the third one":                 {Kind: ReplyNth, N: 3},
		"the 2nd one":                   {Kind: ReplyNth, N: 2},
		"number two":                    {Kind: ReplyNth, N: 2},
		"the last one":                  {Kind: ReplyLast},
		"the first one in the document": {Kind: ReplyFirstInDoc},
		"the last one in the document":  {Kind: ReplyLastInDoc},
		"yes":                           {Kind: ReplyYes},
		"Yes, please.":                  {Kind: ReplyYes},
		"yeah":                          {Kind: ReplyYes},
		"go ahead":                      {Kind: ReplyYes},
		"no":                            {Kind: ReplyNo},
		"nope":                          {Kind: ReplyNo},
		"cancel":                        {Kind: ReplyCancel},
		"never mind":                    {Kind: ReplyCancel},
	}
	for in, want := range cases {
		got, ok := ParseReply(in)
		if !ok || got != want {
			t.Errorf("ParseReply(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "what time is it", "replace brown with red", "next track please now", "the weather"} {
		if r, ok := ParseReply(in); ok {
			t.Errorf("ParseReply(%q) = %+v, want no match", in, r)
		}
	}
}
