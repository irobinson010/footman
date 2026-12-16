package coaching

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Entry is one measured dictation as stored.
type Entry struct {
	ID int64
	At time.Time
	Stats
	// Exercise is true for the reading of an exercise: it is scored on
	// its own and left out of the totals.
	Exercise bool
}

// Summary is the coaching summary of a period, usually the last week.
type Summary struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Dictations counts the dictations measured, and Exercises the
	// exercises read (not in the other totals).
	Dictations int `json:"dictations"`
	Exercises  int `json:"exercises"`
	Words      int `json:"words"`
	// SpeakingSeconds is the time spent speaking.
	SpeakingSeconds float64 `json:"speaking_seconds"`
	Fillers         int     `json:"fillers"`
	// TopFiller is the filler said most, if any.
	TopFiller   string `json:"top_filler,omitempty"`
	Corrections int    `json:"corrections"`
	LongPauses  int    `json:"long_pauses"`
	// Timed counts the dictations whose pauses could be measured.
	Timed     int `json:"timed"`
	Sentences int `json:"sentences"`
	// WPM is the pace in words per minute; FillersPer100 the fillers per
	// 100 words; SentenceWords the average sentence length in words.
	WPM           float64 `json:"wpm"`
	FillersPer100 float64 `json:"fillers_per_100_words"`
	SentenceWords float64 `json:"sentence_words"`
	// Tip is one suggestion, picked from the numbers.
	Tip string `json:"tip"`
	// Spoken is the short summary Footman says.
	Spoken string `json:"spoken"`
}

// Summarize totals the entries made in [from, to).
func Summarize(entries []Entry, from, to time.Time) Summary {
	s := Summary{From: from, To: to}
	var speaking time.Duration
	fillers := map[string]int{}
	for _, e := range entries {
		if e.At.Before(from) || !e.At.Before(to) {
			continue
		}
		if e.Exercise {
			s.Exercises++
			continue
		}
		s.Dictations++
		s.Words += e.Words
		speaking += e.Speaking
		s.Fillers += e.Fillers
		for k, v := range e.FillerCounts {
			fillers[k] += v
		}
		s.Corrections += e.Corrections
		s.Sentences += e.Sentences
		if e.PausesKnown {
			s.Timed++
			s.LongPauses += e.LongPauses
		}
	}
	s.SpeakingSeconds = round1(speaking.Seconds())
	if speaking > 0 {
		s.WPM = round1(float64(s.Words) / speaking.Minutes())
	}
	if s.Words > 0 {
		s.FillersPer100 = round1(float64(s.Fillers) * 100 / float64(s.Words))
	}
	if s.Sentences > 0 {
		s.SentenceWords = round1(float64(s.Words) / float64(s.Sentences))
	}
	s.TopFiller = top(fillers)
	s.Tip = tip(s)
	s.Spoken = spoken(s)
	return s
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// top returns the most frequent key, the first by name on a tie.
func top(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	best, n := "", 0
	for _, k := range keys {
		if m[k] > n {
			best, n = k, m[k]
		}
	}
	return best
}

// Thresholds the tip is chosen by.
const (
	// minWords is how much dictation a summary needs before it judges.
	minWords = 50
	// Pace in words per minute: comfortable dictation is between these.
	slowWPM = 100
	fastWPM = 170
	// manyFillers is fillers per 100 words worth working on.
	manyFillers = 3
	// longSentence is an average sentence length worth shortening.
	longSentence = 25
	// manyCorrections is corrections per dictation worth a tip.
	manyCorrections = 0.3
	// manyPauses is long pauses per timed dictation worth a tip.
	manyPauses = 1
)

// tip picks the one suggestion that matters most for s.
func tip(s Summary) string {
	switch {
	case s.Words < minWords:
		return "Dictate a little more this week and I'll have something useful to tell you."
	case s.FillersPer100 >= manyFillers:
		f := "fillers"
		if s.TopFiller != "" {
			f = `"` + s.TopFiller + `"`
		}
		return "When you reach for " + f + ", try a silent pause instead: it reads better and the text comes out cleaner."
	case s.WPM > fastWPM:
		return "You speak quickly; slowing down a little helps the transcription keep up."
	case s.WPM > 0 && s.WPM < slowWPM:
		return "Try thinking the sentence through first, then saying it in one breath."
	case s.Timed > 0 && float64(s.LongPauses)/float64(s.Timed) >= manyPauses:
		return "Long pauses break your sentences up; try finishing the thought before you stop."
	case s.Dictations > 0 && float64(s.Corrections)/float64(s.Dictations) >= manyCorrections:
		return "You correct yourself often right after dictating; saying the sentence in your head first can save the undo."
	case s.SentenceWords > longSentence:
		return "Your sentences run long; try ending one with a full stop sooner."
	}
	return "Your pace and fillers are in a good range. A dictation exercise now and then keeps them there."
}

// spoken is the short summary Footman says: what was dictated, the pace and
// fillers, then the tip.
func spoken(s Summary) string {
	if s.Dictations == 0 {
		if s.Exercises > 0 {
			return "You did " + count(s.Exercises, "exercise") + " this week but no other dictation, so there's nothing to sum up yet."
		}
		return "I have no dictation from you this week yet."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "This week you dictated %s", count(s.Words, "word"))
	if s.WPM > 0 {
		fmt.Fprintf(&b, " at about %d words a minute", int(math.Round(s.WPM)))
	}
	b.WriteString(", with ")
	switch {
	case s.Fillers == 0:
		b.WriteString("no fillers")
	case s.TopFiller != "":
		fmt.Fprintf(&b, "%s, mostly \"%s\"", count(s.Fillers, "filler"), s.TopFiller)
	default:
		b.WriteString(count(s.Fillers, "filler"))
	}
	if s.Corrections > 0 {
		fmt.Fprintf(&b, ", and %s", count(s.Corrections, "correction"))
	}
	b.WriteString(". ")
	b.WriteString(s.Tip)
	return b.String()
}

// count says n things: "1 word", "1,240 words".
func count(n int, thing string) string {
	if n != 1 {
		thing += "s"
	}
	return thousands(n) + " " + thing
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	if n < 0 || len(s) <= 3 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
