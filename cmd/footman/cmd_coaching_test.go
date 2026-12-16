package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/store"
)

// Without a daemon, forget deletes the numbers from footman.db itself.
func TestCoachingForgetWithoutDaemon(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	socket := filepath.Join(dir, "none.sock")
	if n, err := coachingForget(ctx, socket, dir); err != nil || n != 0 {
		t.Fatalf("no database: %d %v", n, err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "footman.db"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := st.AddCoaching(ctx, store.CoachingRow{Words: 10, Speaking: 5 * time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := coachingForget(ctx, socket, dir); err != nil || n != 2 {
		t.Fatalf("forget: %d %v", n, err)
	}
}

func TestCoachingText(t *testing.T) {
	s := coaching.Summary{Dictations: 4, Exercises: 1, Words: 480, SpeakingSeconds: 240, WPM: 120, Fillers: 12, FillersPer100: 2.5, TopFiller: "um",
		Corrections: 2, LongPauses: 1, Timed: 2, SentenceWords: 14.2, Tip: "Keep going."}
	got := coachingText(api.CoachingResult{Enabled: true, RetentionDays: 90, Days: 7, Summary: s})
	for _, want := range []string{
		"Speech coaching is on; stats are kept 90 days.",
		"Dictations      4 (and 1 exercise)",
		"Words           480 in 4m0s of speech",
		"Pace            120 words a minute",
		`Fillers         12 (2.5 per 100 words), mostly "um"`,
		"Long pauses     1 (in 2 dictations that could be timed)",
		"Tip: Keep going.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	off := coachingText(api.CoachingResult{RetentionDays: 90, Days: 7})
	if !strings.Contains(off, "No dictation measured in the last 7 days.") || !strings.Contains(off, "coaching.enabled = true") {
		t.Errorf("off:\n%s", off)
	}
}
