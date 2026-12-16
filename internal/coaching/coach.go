package coaching

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/store"
)

// Store is the part of the store coaching keeps its numbers in.
type Store interface {
	AddCoaching(ctx context.Context, r store.CoachingRow) (int64, error)
	AddCoachingCorrection(ctx context.Context, id int64) error
	CoachingSince(ctx context.Context, since time.Time) ([]store.CoachingRow, error)
	PruneCoaching(ctx context.Context, olderThan time.Duration) (int64, error)
	ForgetCoaching(ctx context.Context) (int64, error)
}

// Settings are the coaching.* settings.
type Settings struct {
	// Enabled is coaching.enabled: nothing is measured or kept while it
	// is off.
	Enabled bool
	// RetentionDays is coaching.retention_days: older numbers are
	// deleted.
	RetentionDays int
	// Fillers is coaching.fillers.
	Fillers []string
}

// DefaultRetentionDays is coaching.retention_days' default.
const DefaultRetentionDays = 90

// SettingsFrom reads the coaching settings from cfg.
func SettingsFrom(cfg *config.Config) Settings {
	return Settings{
		Enabled:       cfg.Bool("coaching.enabled"),
		RetentionDays: int(cfg.Int("coaching.retention_days")),
		Fillers:       cfg.Strings("coaching.fillers"),
	}
}

// Timing.
const (
	// CorrectionWindow is how soon after a dictation a correction counts
	// against it.
	CorrectionWindow = 2 * time.Minute
	// Week is the period of the summary.
	Week = 7 * 24 * time.Hour
	// PruneEvery is how often old numbers are deleted.
	PruneEvery = 24 * time.Hour
)

// ErrOff is returned by Record while coaching is off.
var ErrOff = errors.New("speech coaching is off (coaching.enabled)")

// Coach keeps the numbers and sums them up. It is safe for concurrent use.
type Coach struct {
	Store Store
	// Settings returns the settings in force (read live). Nil means
	// coaching is off.
	Settings func() Settings
	// Now is the clock (default time.Now).
	Now func() time.Time

	mu     sync.Mutex
	last   int64 // the row of the last dictation recorded
	lastAt time.Time
}

func (c *Coach) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Coach) settings() Settings {
	if c.Settings == nil {
		return Settings{}
	}
	return c.Settings()
}

// Record keeps the numbers of one dictation, unless coaching is off
// (ErrOff).
func (c *Coach) Record(ctx context.Context, s Stats, exercise bool) error {
	if !c.settings().Enabled {
		return ErrOff
	}
	id, err := c.Store.AddCoaching(ctx, store.CoachingRow{
		Words: s.Words, Speaking: s.Speaking, Fillers: s.Fillers, FillerCount: s.FillerCounts,
		Corrections: s.Corrections, LongPauses: s.LongPauses, PausesKnown: s.PausesKnown,
		Sentences: s.Sentences, Exercise: exercise,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.last, c.lastAt = id, c.now()
	c.mu.Unlock()
	return nil
}

// Correct counts a correction against the last dictation recorded, if it
// was within CorrectionWindow, and reports whether it did.
func (c *Coach) Correct(ctx context.Context) (bool, error) {
	if !c.settings().Enabled {
		return false, nil
	}
	c.mu.Lock()
	id, at := c.last, c.lastAt
	c.mu.Unlock()
	if id == 0 || c.now().Sub(at) > CorrectionWindow {
		return false, nil
	}
	if err := c.Store.AddCoachingCorrection(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil // forgotten meanwhile
		}
		return false, err
	}
	return true, nil
}

// Summary sums up the period that ends now and is d long.
func (c *Coach) Summary(ctx context.Context, d time.Duration) (Summary, error) {
	to := c.now()
	from := to.Add(-d)
	rows, err := c.Store.CoachingSince(ctx, from)
	if err != nil {
		return Summary{}, err
	}
	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, Entry{ID: r.ID, At: r.Time, Exercise: r.Exercise, Stats: Stats{
			Words: r.Words, Speaking: r.Speaking, Fillers: r.Fillers, FillerCounts: r.FillerCount,
			Corrections: r.Corrections, LongPauses: r.LongPauses, PausesKnown: r.PausesKnown, Sentences: r.Sentences,
		}})
	}
	// The end is inclusive of now.
	return Summarize(entries, from, to.Add(time.Millisecond)), nil
}

// Forget deletes every number kept and returns how many dictations they
// were.
func (c *Coach) Forget(ctx context.Context) (int64, error) {
	n, err := c.Store.ForgetCoaching(ctx)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.last, c.lastAt = 0, time.Time{}
	c.mu.Unlock()
	return n, nil
}

// Prune deletes the numbers older than coaching.retention_days.
func (c *Coach) Prune(ctx context.Context) (int64, error) {
	days := c.settings().RetentionDays
	if days <= 0 {
		days = DefaultRetentionDays
	}
	return c.Store.PruneCoaching(ctx, time.Duration(days)*24*time.Hour)
}

// Retain prunes at once and then every interval until ctx ends. Nil logf
// drops reports.
func (c *Coach) Retain(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	if every <= 0 {
		every = PruneEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := c.Prune(ctx)
		if logf != nil {
			switch {
			case err != nil && ctx.Err() == nil:
				logf("coaching retention: %v", err)
			case n > 0:
				logf("coaching retention: removed %d old dictation stats", n)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
