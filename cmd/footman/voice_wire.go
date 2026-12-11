package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
	"github.com/irobinson010/footman/internal/speech/models"
	"github.com/irobinson010/footman/internal/speech/sherpa"
)

// defaultSpeaker is the speaker-embedding engine (ADR-0077).
const defaultSpeaker = sherpa.SpeakerName

// newRecognizer sets up speaker recognition (ADR-0077) when an embedder is
// registered (or, with devFakes, its fake) and its model is downloaded. The
// model is loaded on first use, so a Footman that never enrolls never loads
// it. It returns nil and why not, when there is none.
func newRecognizer(engine string, dirs speechDirs, dataDir string, devFakes bool) (*speaker.Recognizer, string, string) {
	modelID := models.SpeakerModel
	switch {
	case engine != "" && speech.SpeakerEmbedders.Has(engine):
		if m, ok := models.Lookup(modelID); ok && !m.Installed(dirs.models) {
			return nil, "", fmt.Sprintf("the speaker model is not downloaded (footman models fetch %s)", modelID)
		}
	case devFakes && speech.SpeakerEmbedders.Has(fakeName):
		engine, modelID = fakeName, fakeName
	default:
		return nil, "", "this build has no speaker-embedding engine"
	}
	var opts registry.Config
	if engine != fakeName {
		opts = registry.Map{"models_dir": dirs.models, "model": modelID}
	}
	e := &lazyEmbedder{open: func() (speech.SpeakerEmbedder, error) { return speech.SpeakerEmbedders.New(engine, opts) }}
	return &speaker.Recognizer{Embedder: e, Path: speaker.ProfilePath(dataDir), Model: modelID}, engine, ""
}

// lazyEmbedder opens the embedder on first use.
type lazyEmbedder struct {
	open func() (speech.SpeakerEmbedder, error)
	mu   sync.Mutex
	e    speech.SpeakerEmbedder
}

func (l *lazyEmbedder) Embed(ctx context.Context, a speech.Audio) ([]float32, error) {
	l.mu.Lock()
	if l.e == nil {
		e, err := l.open()
		if err != nil {
			l.mu.Unlock()
			return nil, fmt.Errorf("speaker model: %w", err)
		}
		l.e = e
	}
	e := l.e
	l.mu.Unlock()
	return e.Embed(ctx, a)
}

// Close frees the model, if it was loaded.
func (l *lazyEmbedder) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.e != nil {
		closeIfCloser(l.e)
		l.e = nil
	}
	return nil
}

// speakerSettings maps the speaker.* keys.
func speakerSettings(cfg *config.Config) speaker.Settings {
	return speaker.Settings{
		Mode:      speaker.Mode(cfg.String("speaker.mode")),
		Threshold: cfg.Float("speaker.threshold"),
		GuestFor:  time.Duration(cfg.Int("speaker.guest_minutes")) * time.Minute,
		Adapt:     cfg.Bool("speaker.adapt"),
	}
}

// speakerLine is the journal line of a voice check: who and the score,
// never audio or an embedding.
func speakerLine(c core.SpeakerCheck) string {
	what := fmt.Sprintf("voice %s", c.Speaker)
	if c.Speaker != string(speaker.Unverified) {
		what += fmt.Sprintf(" (score %.2f)", c.Score)
	}
	if c.Err != "" {
		what += " (could not be checked: " + c.Err + ")"
	}
	if c.Answer {
		return "spoken answer from " + what + "; " + c.Action
	}
	return fmt.Sprintf("turn %d: %s, %.1f s; %s", c.Turn, what, c.Audio.Seconds(), c.Action)
}
