package coaching_test

import (
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/speech"
)

func TestAnalyzeFillers(t *testing.T) {
	for _, tc := range []struct {
		text    string
		words   int
		fillers map[string]int
	}{
		{"Um, I think we should, uh, send it to Kate.", 8, map[string]int{"um": 1, "uh": 1}},
		{"Ummm the report is uhh done.", 4, map[string]int{"um": 1, "uh": 1}},
		{"It was, like, really big.", 4, map[string]int{"like": 1}},
		{"I like this plan.", 4, nil},
		{"Things like this, you know, take time.", 5, map[string]int{"you know": 1}},
		{"You know the answer.", 4, nil},
		{"Noah is sort of done with it.", 5, map[string]int{"sort of": 1}},
		{"What sort of day was it?", 6, nil},
		{"Sort of. Like I said.", 3, map[string]int{"sort of": 1}},
		{"So \u2014 like \u2014 we wait.", 3, map[string]int{"like": 1}},
		{"", 0, nil},
	} {
		s := coaching.Analyze(tc.text, 0, nil, coaching.Options{})
		n := 0
		for _, v := range tc.fillers {
			n += v
		}
		if s.Words != tc.words || s.Fillers != n || len(s.FillerCounts) != len(tc.fillers) {
			t.Errorf("%q: words %d fillers %d %v; want %d, %v", tc.text, s.Words, s.Fillers, s.FillerCounts, tc.words, tc.fillers)
			continue
		}
		for k, v := range tc.fillers {
			if s.FillerCounts[k] != v {
				t.Errorf("%q: %s = %d, want %d", tc.text, k, s.FillerCounts[k], v)
			}
		}
	}
}

func TestAnalyzeOwnFillerList(t *testing.T) {
	s := coaching.Analyze("Basically, um, we ship it, basically.", 0, nil, coaching.Options{Fillers: []string{"basically"}})
	// "um" is not on this list, so it is a word.
	if s.Fillers != 2 || s.FillerCounts["basically"] != 2 || s.Words != 4 {
		t.Errorf("%+v", s)
	}
	if s := coaching.Analyze("Um, yes.", 0, nil, coaching.Options{Fillers: []string{}}); s.Fillers != 0 || s.Words != 2 {
		t.Errorf("an empty list counts nothing: %+v", s)
	}
}

func TestAnalyzeCommandsAndCorrections(t *testing.T) {
	s := coaching.Analyze("Dear Sam Lee new paragraph thanks for the call scratch that thanks for calling.", 0, nil, coaching.Options{})
	if s.Words != 10 || s.Corrections != 1 {
		t.Errorf("%+v", s)
	}
	if s := coaching.Analyze("Scratch that.", 0, nil, coaching.Options{}); s.Words != 0 || s.Corrections != 1 || s.Sentences != 0 {
		t.Errorf("scratch alone: %+v", s)
	}
}

func TestAnalyzeSentences(t *testing.T) {
	for _, tc := range []struct {
		text string
		want int
	}{
		{"One. Two words! Three words here?", 3},
		{"No end", 1},
		{"First one. And then", 2},
		{"Well... it went fine.", 1},
	} {
		if s := coaching.Analyze(tc.text, 0, nil, coaching.Options{}); s.Sentences != tc.want {
			t.Errorf("%q: %d sentences, want %d", tc.text, s.Sentences, tc.want)
		}
	}
}

func TestAnalyzePaceAndPauses(t *testing.T) {
	// 20 words in 10 s of audio: 120 words a minute.
	text := "one two three four five six seven eight nine ten one two three four five six seven eight nine ten"
	s := coaching.Analyze(text, 10*time.Second, nil, coaching.Options{})
	if s.Words != 20 || s.Speaking != 10*time.Second || s.WPM() != 120 || s.PausesKnown || s.LongPauses != 0 {
		t.Errorf("%+v wpm %v", s, s.WPM())
	}
	// Word timings give the speaking time and the pauses: a 2.5 s gap is
	// long, a 1 s gap is not, and a 40 s gap is a break.
	at := func(start, end float64) speech.Word {
		return speech.Word{Start: time.Duration(start * float64(time.Second)), End: time.Duration(end * float64(time.Second))}
	}
	words := []speech.Word{at(0.5, 1), at(3.5, 4), at(5, 5.5), at(45.5, 46)}
	s = coaching.Analyze("Kate called. Noah too.", 60*time.Second, words, coaching.Options{})
	if s.Speaking != 45500*time.Millisecond || !s.PausesKnown || s.LongPauses != 1 {
		t.Errorf("%+v", s)
	}
	if (coaching.Stats{Words: 5}).WPM() != 0 {
		t.Error("pace without time")
	}
}
