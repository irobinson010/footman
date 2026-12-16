package store

import (
	"context"
	"encoding/json"
	"time"
)

// ---- Coaching (ADR-0086) ----

// CoachingRow is one measured dictation: numbers only, never text or audio.
type CoachingRow struct {
	ID          int64
	Time        time.Time // set by the store on add
	Words       int
	Speaking    time.Duration
	Fillers     int
	FillerCount map[string]int
	Corrections int
	LongPauses  int
	PausesKnown bool
	Sentences   int
	Exercise    bool
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// AddCoaching stores a measured dictation and returns its ID.
func (s *Store) AddCoaching(ctx context.Context, r CoachingRow) (int64, error) {
	counts := r.FillerCount
	if counts == nil {
		counts = map[string]int{}
	}
	fc, err := json.Marshal(counts)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO coaching (ts, words, speaking_ms, fillers, filler_counts, corrections, long_pauses, pauses_known, sentences, exercise)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		ms(s.now()), r.Words, r.Speaking.Milliseconds(), r.Fillers, string(fc), r.Corrections, r.LongPauses,
		boolInt(r.PausesKnown), r.Sentences, boolInt(r.Exercise))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AddCoachingCorrection counts one more correction on the dictation id. It
// returns ErrNotFound when the row is gone (forgotten or pruned).
func (s *Store) AddCoachingCorrection(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, `UPDATE coaching SET corrections = corrections + 1 WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CoachingSince returns the dictations measured at or after since, oldest
// first.
func (s *Store) CoachingSince(ctx context.Context, since time.Time) ([]CoachingRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ts, words, speaking_ms, fillers, filler_counts, corrections, long_pauses, pauses_known, sentences, exercise
		 FROM coaching WHERE ts >= ? ORDER BY ts, id`, ms(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CoachingRow
	for rows.Next() {
		var r CoachingRow
		var t, speaking int64
		var fc string
		var known, ex int
		if err := rows.Scan(&r.ID, &t, &r.Words, &speaking, &r.Fillers, &fc, &r.Corrections, &r.LongPauses, &known, &r.Sentences, &ex); err != nil {
			return nil, err
		}
		r.Time, r.Speaking = fromMS(t), time.Duration(speaking)*time.Millisecond
		r.PausesKnown, r.Exercise = known != 0, ex != 0
		if fc != "" && fc != "{}" {
			if err := json.Unmarshal([]byte(fc), &r.FillerCount); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneCoaching deletes the dictations measured more than olderThan ago and
// returns how many went. A zero or negative age deletes nothing.
func (s *Store) PruneCoaching(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	r, err := s.db.ExecContext(ctx, `DELETE FROM coaching WHERE ts < ?`, ms(s.now().Add(-olderThan)))
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// ForgetCoaching deletes every coaching row and returns how many there were.
func (s *Store) ForgetCoaching(ctx context.Context) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM coaching`)
	if err != nil {
		return 0, err
	}
	// Fold the write-ahead log back in and empty it, so no copy of the
	// deleted rows stays in footman.db-wal. A busy log is not an error.
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return r.RowsAffected()
}
