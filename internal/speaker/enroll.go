package speaker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/speech"
)

// Sentences are what the owner reads to enroll (English). They are short,
// mix the sounds of English, and sound like things said to an assistant.
var Sentences = []string{
	"Please open my calendar and tell me what is planned for tomorrow.",
	"The quick brown fox jumps over the lazy dog by the river.",
	"Turn the music down a little and remind me at half past six.",
	"A warm cup of tea on a cold morning is hard to beat.",
	"How far is it from here to the nearest train station?",
	"She sells sea shells by the sea shore every summer.",
}

// Reading is the outcome of one enrollment sentence.
type Reading struct {
	// Seconds is how much speech was heard.
	Seconds float64 `json:"seconds"`
	// Accepted is true when the reading was kept.
	Accepted bool `json:"accepted"`
	// Problem says, in a sentence, why it was not.
	Problem string `json:"problem,omitempty"`
	// Count is how many readings are kept so far, and Needed how many
	// the enrollment asks for.
	Count  int `json:"count"`
	Needed int `json:"needed"`
}

// Enrollment collects the owner's readings. Make one with
// Recognizer.Enroll; it is safe for concurrent use.
type Enrollment struct {
	r    *Recognizer
	mu   sync.Mutex
	embs [][]float32
}

// ErrNotEnough is returned by Finish without MinReadings consistent readings.
var ErrNotEnough = errors.New("not enough readings that sound alike to learn a voice from")

// Enroll starts an enrollment. Nothing changes until Finish.
func (r *Recognizer) Enroll() *Enrollment { return &Enrollment{r: r} }

// Count is how many readings are kept so far.
func (e *Enrollment) Count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.embs)
}

// Add embeds one reading and keeps it, unless it is too short or does not
// sound like the readings already kept.
func (e *Enrollment) Add(ctx context.Context, a speech.Audio) (Reading, error) {
	d := a.Duration()
	rd := Reading{Seconds: d.Seconds(), Needed: len(Sentences)}
	if d < MinReading {
		rd.Count, rd.Problem = e.Count(), "That was too short. Please read the whole sentence."
		return rd, nil
	}
	emb, err := e.r.Embedder.Embed(ctx, a)
	if err != nil {
		return rd, fmt.Errorf("voice: %w", err)
	}
	if normalized(emb) == nil {
		return rd, errors.New("voice: the model returned an empty embedding")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.embs) > 0 && len(emb) != len(e.embs[0]) {
		return rd, errors.New("voice: the model changed during enrollment")
	}
	if len(e.embs) > 0 && Cosine(emb, mean(e.embs)) < OutlierScore {
		rd.Count = len(e.embs)
		rd.Problem = "That did not sound like the other readings. Please read it again, close to the microphone, with no one else talking."
		return rd, nil
	}
	e.embs = append(e.embs, emb)
	rd.Accepted, rd.Count = true, len(e.embs)
	return rd, nil
}

// Finish averages the readings into the owner's profile, saves it (replacing
// any earlier one, and its adaptation) and starts using it. Readings that do
// not sound like the rest are left out; it fails without MinReadings.
func (e *Enrollment) Finish() (*Profile, error) {
	e.mu.Lock()
	embs := keepConsistent(e.embs)
	e.mu.Unlock()
	if len(embs) < MinReadings {
		return nil, ErrNotEnough
	}
	c := mean(embs)
	if c == nil {
		return nil, ErrNotEnough
	}
	p := &Profile{Version: ProfileVersion, Model: e.r.Model, Dim: len(c), Count: len(embs), Enrolled: e.r.now().UTC().Truncate(time.Second), Centroid: c}
	if err := e.r.setProfile(p); err != nil {
		return nil, err
	}
	return p, nil
}

// keepConsistent drops each reading that scores below OutlierScore against
// the average of the others.
func keepConsistent(embs [][]float32) [][]float32 {
	if len(embs) < 3 {
		return embs
	}
	var out [][]float32
	for i, v := range embs {
		rest := make([][]float32, 0, len(embs)-1)
		rest = append(rest, embs[:i]...)
		rest = append(rest, embs[i+1:]...)
		if Cosine(v, mean(rest)) >= OutlierScore {
			out = append(out, v)
		}
	}
	return out
}
