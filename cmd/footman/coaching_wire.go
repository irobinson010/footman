package main

import (
	"context"
	"errors"

	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
)

// coachingConfig is the pipeline's coaching settings from cfg (ADR-0086).
func coachingConfig(cfg *config.Config, coach *coaching.Coach) core.CoachingConfig {
	s := coaching.SettingsFrom(cfg)
	return core.CoachingConfig{Enabled: s.Enabled, Fillers: s.Fillers, Coach: coach}
}

// recordCoaching keeps one coaching sample: a dictation's numbers, or a
// correction of the last dictation. Samples that arrive after coaching was
// switched off are dropped.
func recordCoaching(ctx context.Context, coach *coaching.Coach, s core.CoachingSample) error {
	if s.Stats != nil {
		if err := coach.Record(ctx, *s.Stats, s.Exercise); err != nil && !errors.Is(err, coaching.ErrOff) {
			return err
		}
		return nil
	}
	if s.Correction != "" {
		_, err := coach.Correct(ctx)
		return err
	}
	return nil
}
