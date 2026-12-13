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
	r  *Recognizer
	mu sync.Mutex
	// all is every reading long enough to embed, embs those kept: the ones
	// that sound like the rest (consistent).
	all, embs [][]float32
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
	if len(e.all) > 0 && len(emb) != len(e.all[0]) {
		return rd, errors.New("voice: the model changed during enrollment")
	}
	e.all = append(e.all, emb)
	keep := consistent(e.all)
	e.embs = e.embs[:0]
	for _, i := range keep {
		e.embs = append(e.embs, e.all[i])
	}
	rd.Count = len(e.embs)
	if len(keep) == 0 || keep[len(keep)-1] != len(e.all)-1 {
		rd.Problem = "That did not sound like the other readings. Please read it again, close to the microphone, with no one else talking."
		return rd, nil
	}
	rd.Accepted = true
	return rd, nil
}

// consistent returns the indices of the readings in all that sound alike,
// in order. The
// first is kept until there are two; a second that does not sound like it
// is left out; from three on, each reading, the first included, is checked
// against the average of all the others (leave one out), so a first reading
// by someone else, or a cough, is dropped once the owner's readings
// outnumber it.
func consistent(all [][]float32) []int {
	switch len(all) {
	case 0:
		return nil
	case 1:
		return []int{0}
	case 2:
		if Cosine(all[1], all[0]) < OutlierScore {
			return []int{0}
		}
		return []int{0, 1}
	}
	var out []int
	for i, v := range all {
		if Cosine(v, mean(others(all, i))) >= OutlierScore {
			out = append(out, i)
		}
	}
	return out
}

// others is vs without its i-th element.
func others(vs [][]float32, i int) [][]float32 {
	out := make([][]float32, 0, len(vs)-1)
	out = append(out, vs[:i]...)
	return append(out, vs[i+1:]...)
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
		if Cosine(v, mean(others(embs, i))) >= OutlierScore {
			out = append(out, v)
		}
	}
	return out
}
