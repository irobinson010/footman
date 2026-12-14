package coaching_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/store"
)

var monday = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func entry(daysAgo int, s coaching.Stats) coaching.Entry {
	return coaching.Entry{At: monday.Add(-time.Duration(daysAgo) * 24 * time.Hour), Stats: s}
}

func TestSummarize(t *testing.T) {
	entries := []coaching.Entry{
		entry(1, coaching.Stats{Words: 120, Speaking: time.Minute, Fillers: 2, FillerCounts: map[string]int{"um": 2}, Sentences: 8, Corrections: 1}),
		entry(2, coaching.Stats{Words: 60, Speaking: 30 * time.Second, Fillers: 1, FillerCounts: map[string]int{"like": 1}, Sentences: 4, LongPauses: 2, PausesKnown: true}),
		entry(10, coaching.Stats{Words: 500, Speaking: time.Minute}), // before the week
		{At: monday.Add(-time.Hour), Exercise: true, Stats: coaching.Stats{Words: 18, Speaking: 6 * time.Second, Fillers: 4}},
	}
	s := coaching.Summarize(entries, monday.Add(-coaching.Week), monday)
	if s.Dictations != 2 || s.Exercises != 1 || s.Words != 180 || s.SpeakingSeconds != 90 || s.Fillers != 3 ||
		s.TopFiller != "um" || s.Corrections != 1 || s.LongPauses != 2 || s.Timed != 1 || s.Sentences != 12 {
		t.Fatalf("%+v", s)
	}
	if s.WPM != 120 || s.FillersPer100 != 1.7 || s.SentenceWords != 15 {
		t.Errorf("rates: %+v", s)
	}
	want := `This week you dictated 180 words at about 120 words a minute, with 3 fillers, mostly "um", and 1 correction. `
	if !strings.HasPrefix(s.Spoken, want) || !strings.HasSuffix(s.Spoken, s.Tip) {
		t.Errorf("spoken = %q", s.Spoken)
	}
	if s.Tip != "Long pauses break your sentences up; try finishing the thought before you stop." {
		t.Errorf("tip = %q", s.Tip)
	}
}

func TestSummaryTips(t *testing.T) {
	week := func(s coaching.Stats) coaching.Summary {
		return coaching.Summarize([]coaching.Entry{entry(1, s)}, monday.Add(-coaching.Week), monday)
	}
	for _, tc := range []struct {
		name string
		s    coaching.Stats
		tip  string
	}{
		{"too little", coaching.Stats{Words: 20, Speaking: 10 * time.Second, Sentences: 2}, "Dictate a little more"},
		{"fillers", coaching.Stats{Words: 100, Speaking: time.Minute, Fillers: 5, FillerCounts: map[string]int{"you know": 5}, Sentences: 6}, `"you know"`},
		{"fast", coaching.Stats{Words: 200, Speaking: time.Minute, Sentences: 12}, "You speak quickly"},
		{"slow", coaching.Stats{Words: 80, Speaking: time.Minute, Sentences: 6}, "in one breath"},
		{"corrections", coaching.Stats{Words: 130, Speaking: time.Minute, Sentences: 9, Corrections: 1}, "correct yourself often"},
		{"long sentences", coaching.Stats{Words: 130, Speaking: time.Minute, Sentences: 2}, "sentences run long"},
		{"good", coaching.Stats{Words: 130, Speaking: time.Minute, Sentences: 9}, "good range"},
	} {
		if s := week(tc.s); !strings.Contains(s.Tip, tc.tip) {
			t.Errorf("%s: tip %q, want %q", tc.name, s.Tip, tc.tip)
		}
	}
}

func TestSummarySpokenWithoutDictation(t *testing.T) {
	s := coaching.Summarize(nil, monday.Add(-coaching.Week), monday)
	if s.Spoken != "I have no dictation from you this week yet." {
		t.Errorf("%q", s.Spoken)
	}
	big := coaching.Summarize([]coaching.Entry{entry(1, coaching.Stats{Words: 1240, Speaking: 10 * time.Minute, Sentences: 90})}, monday.Add(-coaching.Week), monday)
	if !strings.HasPrefix(big.Spoken, "This week you dictated 1,240 words at about 124 words a minute, with no fillers. ") {
		t.Errorf("%q", big.Spoken)
	}
}

func TestExerciseScore(t *testing.T) {
	sentence := coaching.Exercise(0)
	if coaching.Exercise(len(coaching.Exercises)) != sentence || coaching.Exercise(1) == sentence {
		t.Error("exercises do not cycle")
	}
	words := len(strings.Fields(sentence))
	// Read word for word at 140 words a minute without fillers: full marks.
	s := coaching.Stats{Words: words, Speaking: time.Duration(float64(words) / 140 * float64(time.Minute))}
	r := coaching.Score(sentence, sentence, s)
	if r.Score != 10 || r.Matched != words || r.Words != words {
		t.Errorf("%+v", r)
	}
	if got := r.Spoken(); got != "10 out of 10. You read it at a good pace, 140 words a minute, with no fillers." {
		t.Errorf("%q", got)
	}
	// Fast, two fillers, and the last words missed.
	heard := strings.Join(strings.Fields(sentence)[:words-4], " ")
	s = coaching.Stats{Words: words - 4, Fillers: 2, Speaking: time.Duration(float64(words-4) / 200 * float64(time.Minute))}
	r = coaching.Score(sentence, heard, s)
	if r.Score != 2 || r.Matched != words-4 {
		t.Errorf("%+v", r)
	}
	if got := r.Spoken(); !strings.Contains(got, "a fast pace, 200 words a minute, with 2 fillers, and I heard") {
		t.Errorf("%q", got)
	}
}

func TestCoachRecordsPrunesAndForgets(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "footman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	set := coaching.Settings{Enabled: false, RetentionDays: 30}
	now := time.Now()
	c := &coaching.Coach{Store: st, Settings: func() coaching.Settings { return set }, Now: func() time.Time { return now }}
	stats := coaching.Stats{Words: 120, Speaking: time.Minute, Sentences: 8}

	// Off: nothing is kept, and corrections do not count.
	if err := c.Record(ctx, stats, false); !errors.Is(err, coaching.ErrOff) {
		t.Errorf("record while off: %v", err)
	}
	if ok, err := c.Correct(ctx); ok || err != nil {
		t.Errorf("correct while off: %v %v", ok, err)
	}

	set.Enabled = true
	if err := c.Record(ctx, stats, false); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Correct(ctx); !ok || err != nil {
		t.Errorf("correct: %v %v", ok, err)
	}
	now = now.Add(coaching.CorrectionWindow + time.Second)
	if ok, _ := c.Correct(ctx); ok {
		t.Error("a correction after the window counted")
	}
	s, err := c.Summary(ctx, coaching.Week)
	if err != nil {
		t.Fatal(err)
	}
	if s.Dictations != 1 || s.Words != 120 || s.Corrections != 1 {
		t.Errorf("%+v", s)
	}

	n, err := c.Forget(ctx)
	if err != nil || n != 1 {
		t.Fatalf("forget = %d %v", n, err)
	}
	if ok, _ := c.Correct(ctx); ok {
		t.Error("a correction after forget counted")
	}
	if s, _ := c.Summary(ctx, coaching.Week); s.Dictations != 0 {
		t.Errorf("after forget: %+v", s)
	}
}

// pruneStore records the age Prune asks for.
type pruneStore struct {
	coaching.Store
	age    time.Duration
	pruned chan struct{} // if set, told of each prune
}

func (p *pruneStore) PruneCoaching(_ context.Context, olderThan time.Duration) (int64, error) {
	p.age = olderThan
	if p.pruned != nil {
		p.pruned <- struct{}{}
	}
	return 3, nil
}

func TestCoachRetention(t *testing.T) {
	ps := &pruneStore{}
	days := 30
	c := &coaching.Coach{Store: ps, Settings: func() coaching.Settings { return coaching.Settings{RetentionDays: days} }}
	if n, err := c.Prune(context.Background()); n != 3 || err != nil || ps.age != 30*24*time.Hour {
		t.Errorf("prune = %d %v, age %v", n, err, ps.age)
	}
	days = 0 // unset: the default
	if _, err := c.Prune(context.Background()); err != nil || ps.age != coaching.DefaultRetentionDays*24*time.Hour {
		t.Errorf("default age %v %v", ps.age, err)
	}
	// Retain prunes at once and stops with its context.
	ps.pruned = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan []string)
	go func() {
		var logged []string
		c.Retain(ctx, time.Hour, func(f string, a ...any) { logged = append(logged, f) })
		done <- logged
	}()
	select {
	case <-ps.pruned:
	case <-time.After(5 * time.Second):
		t.Fatal("Retain did not prune")
	}
	cancel()
	if logged := <-done; len(logged) != 1 {
		t.Errorf("logged %v", logged)
	}
}
