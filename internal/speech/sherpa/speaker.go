//go:build native && cgo

package sherpa

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/v2/sherpa_onnx"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speech"
	"github.com/irobinson010/footman/internal/speech/models"
)

func init() {
	speech.SpeakerEmbedders.Register(SpeakerName, func(cfg registry.Config) (speech.SpeakerEmbedder, error) { return NewSpeaker(cfg) })
}

// Speaker is the speaker-embedding extractor (ADR-0077). It is safe for
// concurrent use; embeddings are computed one at a time.
type Speaker struct {
	mu     sync.Mutex
	ex     *sherpa.SpeakerEmbeddingExtractor
	dim    int
	info   string
	closed bool
}

// NewSpeaker loads the model named in cfg (see SpeakerOptions).
func NewSpeaker(cfg registry.Config) (*Speaker, error) {
	var o SpeakerOptions
	if err := cfg.Decode(&o); err != nil {
		return nil, err
	}
	return OpenSpeaker(o)
}

// OpenSpeaker loads the speaker-embedding model.
func OpenSpeaker(o SpeakerOptions) (*Speaker, error) {
	o = o.withDefaults()
	path, _, err := models.Resolve(o.Model, o.ModelsDir, models.Sherpa)
	if err != nil {
		return nil, err
	}
	c := sherpa.SpeakerEmbeddingExtractorConfig{Model: path, NumThreads: o.Threads, Provider: o.Provider}
	if o.Debug {
		c.Debug = 1
	}
	ex := sherpa.NewSpeakerEmbeddingExtractor(&c)
	if ex == nil {
		return nil, fmt.Errorf("%s: sherpa-onnx could not load %s (see its log above)", SpeakerName, path)
	}
	s := &Speaker{ex: ex, dim: ex.Dim()}
	s.info = fmt.Sprintf("%s, %s on %s, %d dimensions", Version(), filepath.Base(path), o.Provider, s.dim)
	return s, nil
}

// Info describes the engine, for logs and status.
func (s *Speaker) Info() string { return s.info }

// Embed implements speech.SpeakerEmbedder. The audio must be 16 kHz mono.
func (s *Speaker) Embed(ctx context.Context, a speech.Audio) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.Format.SampleRate != 0 && a.Format != audio.Speech {
		return nil, fmt.Errorf("%s: audio must be %v, not %v", SpeakerName, audio.Speech, a.Format)
	}
	if len(a.Samples) == 0 {
		return nil, errors.New(SpeakerName + ": no audio")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New(SpeakerName + ": closed")
	}
	st := s.ex.CreateStream()
	defer sherpa.DeleteOnlineStream(st)
	st.AcceptWaveform(audio.Speech.SampleRate, a.Samples)
	st.InputFinished()
	if !s.ex.IsReady(st) {
		return nil, errors.New(SpeakerName + ": too little audio for an embedding")
	}
	return s.ex.Compute(st), nil
}

// Close frees the model. It is safe to call more than once.
func (s *Speaker) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		sherpa.DeleteSpeakerEmbeddingExtractor(s.ex)
	}
	return nil
}
