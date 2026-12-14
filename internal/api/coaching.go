package api

import (
	"context"
	"encoding/json"
	"time"

	"github.com/irobinson010/footman/internal/coaching"
)

// Coach is speech coaching (ADR-0086), for coaching.*. *coaching.Coach
// implements it.
type Coach interface {
	Summary(ctx context.Context, d time.Duration) (coaching.Summary, error)
	Forget(ctx context.Context) (int64, error)
}

// Limits of coaching.summary.
const (
	DefaultCoachingDays = 7
	MaxCoachingDays     = 3650
)

// CoachingParams are the params of coaching.summary.
type CoachingParams struct {
	// Days is the period, ending now (default DefaultCoachingDays).
	Days int `json:"days,omitempty"`
}

// CoachingResult is the result of coaching.summary: whether coaching is on,
// how long numbers are kept, and the summary of the period.
type CoachingResult struct {
	Enabled       bool             `json:"enabled"`
	RetentionDays int              `json:"retention_days"`
	Days          int              `json:"days"`
	Summary       coaching.Summary `json:"summary"`
}

// CoachingForgetResult is the result of coaching.forget.
type CoachingForgetResult struct {
	// Deleted is how many dictations' numbers were deleted.
	Deleted int64 `json:"deleted"`
}

func (m *methods) coachingSummary(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p CoachingParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	if m.d.Coach == nil {
		return nil, Errorf(CodeUnavailable, "speech coaching is not available")
	}
	switch {
	case p.Days < 0:
		return nil, Errorf(CodeInvalidParams, "days must not be negative")
	case p.Days == 0:
		p.Days = DefaultCoachingDays
	case p.Days > MaxCoachingDays:
		p.Days = MaxCoachingDays
	}
	s, err := m.d.Coach.Summary(ctx, time.Duration(p.Days)*24*time.Hour)
	if err != nil {
		return nil, err
	}
	res := CoachingResult{Days: p.Days, Summary: s, RetentionDays: coaching.DefaultRetentionDays}
	if m.d.Config != nil {
		st := coaching.SettingsFrom(m.d.Config.Current())
		res.Enabled, res.RetentionDays = st.Enabled, st.RetentionDays
	}
	return res, nil
}

// coachingForget deletes every coaching number. A socket client is the owner
// at the keyboard (ADR-0025), so it does not ask.
func (m *methods) coachingForget(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	if err := DecodeParams(params, &struct{}{}); err != nil {
		return nil, err
	}
	if m.d.Coach == nil {
		return nil, Errorf(CodeUnavailable, "speech coaching is not available")
	}
	n, err := m.d.Coach.Forget(ctx)
	if err != nil {
		return nil, err
	}
	return CoachingForgetResult{Deleted: n}, nil
}
