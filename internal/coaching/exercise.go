package coaching

import (
	"fmt"
	"math"

	"github.com/irobinson010/footman/internal/dictation"
)

// Exercises are the sentences offered to read aloud: plain, about twenty
// words, with a comma or two to pause at.
var Exercises = []string{
	"The morning train was late again, so Kate opened her notebook and wrote down three ideas for the weekend.",
	"Please send the updated report to Noah before Friday, and remind him that the meeting moved to Tuesday.",
	"A good sentence says one thing clearly, then stops, and leaves the next idea for the sentence after it.",
	"Sam Lee planted tomatoes along the fence this spring, and by August the whole garden smelled of summer.",
	"When the power went out, we lit two candles, found the old radio, and listened to the storm pass.",
	"The library closes early on Sundays, so return the books on Saturday if you want to avoid the fine.",
	"Our team will review the budget next week, decide which projects to keep, and share the plan with everyone.",
	"Speaking slowly and steadily gives the listener time to follow, and it gives the speaker time to think.",
}

// Exercise returns the exercise for n, cycling through Exercises.
func Exercise(n int) string {
	if n < 0 {
		n = -n
	}
	return Exercises[n%len(Exercises)]
}

// Pace an exercise is read at to score full marks, in words per minute.
const (
	goodSlowWPM = 110
	goodFastWPM = 160
)

// Result is how an exercise was read.
type Result struct {
	// Words is how many words the sentence has, and Matched how many of
	// them were heard, in order.
	Words, Matched int
	WPM            float64
	Fillers        int
	// Score is out of 10: pace and fillers, and words missed.
	Score int
}

// Score scores a reading of sentence: heard is what was transcribed and s its
// stats. heard is compared in memory and not kept.
func Score(sentence, heard string, s Stats) Result {
	want := dictation.NormWords(sentence)
	got := dictation.NormWords(heard)
	r := Result{Words: len(want), Matched: lcs(want, got), WPM: s.WPM(), Fillers: s.Fillers}
	score := 10.0
	switch {
	case r.WPM == 0:
	case r.WPM < goodSlowWPM:
		score -= math.Min(3, (goodSlowWPM-r.WPM)/10)
	case r.WPM > goodFastWPM:
		score -= math.Min(3, (r.WPM-goodFastWPM)/10)
	}
	score -= math.Min(4, float64(2*r.Fillers))
	if r.Words > 0 {
		score -= 3 * float64(r.Words-r.Matched) / float64(r.Words)
	}
	r.Score = int(math.Max(0, math.Round(score)))
	return r
}

// Spoken says how the exercise went, in a sentence or two.
func (r Result) Spoken() string {
	pace := "a good pace"
	switch {
	case r.WPM == 0:
		pace = "a pace I couldn't measure"
	case r.WPM < goodSlowWPM:
		pace = "a slow pace"
	case r.WPM > goodFastWPM:
		pace = "a fast pace"
	}
	fill := "no fillers"
	if r.Fillers > 0 {
		fill = count(r.Fillers, "filler")
	}
	s := fmt.Sprintf("%d out of 10. You read it at %s", r.Score, pace)
	if r.WPM > 0 {
		s += fmt.Sprintf(", %d words a minute,", int(math.Round(r.WPM)))
	}
	s += " with " + fill
	if r.Matched < r.Words {
		s += fmt.Sprintf(", and I heard %d of the %d words", r.Matched, r.Words)
	}
	return s + "."
}

// lcs is the length of the longest common subsequence of a and b: the words
// of a heard in order.
func lcs(a, b []string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == b[j-1]:
				cur[j] = prev[j-1] + 1
			case prev[j] >= cur[j-1]:
				cur[j] = prev[j]
			default:
				cur[j] = cur[j-1]
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
