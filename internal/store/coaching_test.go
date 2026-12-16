package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCoachingRows(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	base := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	s.now = func() time.Time { return base.Add(-100 * day) }
	oldID, err := s.AddCoaching(ctx, CoachingRow{Words: 5, Speaking: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return base }
	id, err := s.AddCoaching(ctx, CoachingRow{
		Words: 12, Speaking: 4500 * time.Millisecond, Fillers: 3, FillerCount: map[string]int{"um": 2, "you know": 1},
		LongPauses: 1, PausesKnown: true, Sentences: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCoaching(ctx, CoachingRow{Words: 18, Speaking: 6 * time.Second, Exercise: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCoachingCorrection(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCoachingCorrection(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("correction of a missing row: %v", err)
	}

	rows, err := s.CoachingSince(ctx, base.Add(-7*day))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.ID != id || !r.Time.Equal(base) || r.Words != 12 || r.Speaking != 4500*time.Millisecond || r.Fillers != 3 ||
		r.FillerCount["um"] != 2 || r.FillerCount["you know"] != 1 || r.Corrections != 1 || r.LongPauses != 1 ||
		!r.PausesKnown || r.Sentences != 2 || r.Exercise {
		t.Errorf("row = %+v", r)
	}
	if !rows[1].Exercise || rows[1].FillerCount != nil {
		t.Errorf("exercise row = %+v", rows[1])
	}

	// Retention drops only what is older than the age; zero keeps all.
	if n, err := s.PruneCoaching(ctx, 0); err != nil || n != 0 {
		t.Errorf("prune 0 = %d %v", n, err)
	}
	if n, err := s.PruneCoaching(ctx, 90*day); err != nil || n != 1 {
		t.Errorf("prune 90 days = %d %v", n, err)
	}
	if err := s.AddCoachingCorrection(ctx, oldID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the pruned row is still there: %v", err)
	}
	all, _ := s.CoachingSince(ctx, time.Time{})
	if len(all) != 2 {
		t.Errorf("after pruning: %d rows", len(all))
	}

	// Forget deletes everything.
	if n, err := s.ForgetCoaching(ctx); err != nil || n != 2 {
		t.Errorf("forget = %d %v", n, err)
	}
	if all, _ := s.CoachingSince(ctx, time.Time{}); len(all) != 0 {
		t.Errorf("after forget: %+v", all)
	}
}

// Forget leaves no trace of the rows in the database file or its log.
func TestForgetCoachingLeavesNoTrace(t *testing.T) {
	ctx := context.Background()
	s, path := open(t)
	if _, err := s.AddCoaching(ctx, CoachingRow{Words: 3, Fillers: 1, FillerCount: map[string]int{"zxqmarkerfiller": 1}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ForgetCoaching(ctx); err != nil || n != 1 {
		t.Fatalf("forget = %d %v", n, err)
	}
	for _, f := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("zxqmarkerfiller")) {
			t.Errorf("%s still holds a deleted row", filepath.Base(f))
		}
	}
}
