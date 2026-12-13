package speaker

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/speech/fake"
)

// An adaptation computed before `footman voice forget` (or a new
// enrollment) must not write the old profile back after it: the save is
// dropped because the profile changed meanwhile. The hook runs Forget, or
// the enrollment, exactly between the adaptation and its save.
func TestAdaptationSaveLosesToForgetAndReEnroll(t *testing.T) {
	for _, what := range []string{"forget", "enroll"} {
		e := fake.NewSpeakerEmbedder()
		e.Set(0.3, oneHot(0))
		e.Set(0.5, oneHot(1))
		r := &Recognizer{Embedder: e, Path: ProfilePath(t.TempDir()), Model: "fake"}
		r.Configure(Settings{Mode: ModeLimit, Threshold: 0.5, Adapt: true})
		enrollAs(t, r, 0.3)
		c := r.Identify(context.Background(), fake.Voice(0.3, 3*time.Second))
		if c.Who != Owner {
			t.Fatalf("%s: owner = %+v", what, c)
		}
		ran := false
		r.beforeSave = func() {
			ran = true
			if what == "forget" {
				if _, err := r.Forget(); err != nil {
					t.Error(err)
				}
				return
			}
			enrollAs(t, r, 0.5)
		}
		if !r.Adapt(c) {
			t.Fatalf("%s: not adapted", what)
		}
		r.beforeSave = nil
		if !ran {
			t.Fatalf("%s: the hook did not run", what)
		}
		p, err := LoadProfile(r.Path)
		switch what {
		case "forget":
			if p != nil || err != nil {
				t.Errorf("forget: the adaptation brought the profile back: %+v, %v", p, err)
			}
			if r.Enrolled() {
				t.Error("forget: enrolled again in memory")
			}
		case "enroll":
			if err != nil || p == nil || p.AdaptCount != 0 || Cosine(p.Centroid, oneHot(1)) < 0.999 {
				t.Errorf("enroll: the adaptation overwrote the new enrollment: %+v, %v", p, err)
			}
		}
	}
}

func oneHot(i int) []float32 {
	v := make([]float32, fake.SpeakerDim)
	v[i] = 1
	return v
}

func enrollAs(t *testing.T, r *Recognizer, level float32) {
	t.Helper()
	en := r.Enroll()
	for range MinReadings {
		if rd, err := en.Add(context.Background(), fake.Voice(level, 2*time.Second)); err != nil || !rd.Accepted {
			t.Fatal(rd, err)
		}
	}
	if _, err := en.Finish(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.Path); err != nil {
		t.Fatal(err)
	}
}
