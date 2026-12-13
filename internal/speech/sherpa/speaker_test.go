//go:build native && cgo

package sherpa

import (
	"context"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech/models"
	"github.com/irobinson010/footman/internal/speech/speechtest"
)

// The real speaker model on the wake-word clips (six voices of one Piper
// LibriTTS-R model, testdata/wake): one voice is enrolled from some of its
// clips; its other clips must mostly score as the owner at the default
// threshold, it must stand out from every other voice on average, and the
// clearly different voices must never pass (ADR-0077). Voices of one TTS
// model are more alike than real people, so this is a floor, not the
// expected accuracy.
func TestSpeakerEmbeddingsTellVoicesApart(t *testing.T) {
	dir := speechtest.ModelsDir(t, models.SpeakerModel)
	e, err := NewSpeaker(registry.Map{"models_dir": dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	all, _ := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "wake", "*_s*_*.wav"))
	voiceOf := regexp.MustCompile(`_(s\d+)_[\d.]+\.wav$`)
	slow := regexp.MustCompile(`_0\.9\.wav$`)
	const owner = "s150"
	rec := &speaker.Recognizer{Embedder: e, Path: speaker.ProfilePath(t.TempDir()), Model: models.SpeakerModel}
	rec.Configure(speaker.Settings{Mode: speaker.ModeLimit})
	en := rec.Enroll()
	var tests []string
	enrolled := 0
	for _, p := range all {
		m := voiceOf.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		c := loadClip(t, p)
		if c.Duration() < speaker.MinSpeech {
			continue
		}
		// Enroll from the slower readings of the owner's longer clips;
		// test on everything else.
		if m[1] == owner && slow.MatchString(p) && c.Duration() >= speaker.MinReading && enrolled < 6 {
			rd, err := en.Add(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if rd.Accepted {
				enrolled++
			}
			continue
		}
		tests = append(tests, p)
	}
	if enrolled < speaker.MinReadings {
		t.Skipf("only %d clips long enough to enroll from", enrolled)
	}
	if _, err := en.Finish(); err != nil {
		t.Fatal(err)
	}
	// Per voice: the scores of its clips against the owner.
	scores := map[string][]float64{}
	var took time.Duration
	var heard time.Duration
	for _, p := range tests {
		start := time.Now()
		c := rec.Identify(context.Background(), loadClip(t, p))
		took += time.Since(start)
		heard += c.Audio
		if c.Err != nil {
			t.Fatalf("%s: %v", p, c.Err)
		}
		v := voiceOf.FindStringSubmatch(p)[1]
		if c.Who == speaker.Unknown || c.Who == speaker.Owner {
			scores[v] = append(scores[v], c.Score)
		}
		t.Logf("%-32s %-8s %.3f", filepath.Base(p), c.Who, c.Score)
	}
	t.Logf("%d clips, %.1f s of speech, embedded in %v (%.0f ms per second of speech)", len(tests), heard.Seconds(), took.Round(time.Millisecond), float64(took.Milliseconds())/heard.Seconds())
	mean := func(xs []float64) float64 {
		sum := 0.0
		for _, x := range xs {
			sum += x
		}
		return sum / float64(len(xs))
	}
	own := scores[owner]
	if len(own) == 0 {
		t.Fatal("no owner clips to test")
	}
	missed := 0
	for _, x := range own {
		if x < speaker.DefaultThreshold {
			missed++
		}
	}
	t.Logf("owner %s: mean %.3f, %d of %d below the threshold %.2f", owner, mean(own), missed, len(own), speaker.DefaultThreshold)
	if missed*4 > len(own) {
		t.Errorf("%d of %d owner clips missed", missed, len(own))
	}
	for v, xs := range scores {
		if v == owner {
			continue
		}
		over := 0
		for _, x := range xs {
			if x >= speaker.DefaultThreshold {
				over++
			}
		}
		t.Logf("voice %s: mean %.3f, %d of %d taken for the owner", v, mean(xs), over, len(xs))
		// These voices come from one TTS model and are more alike than
		// real people; still, the owner must stand out from each.
		if mean(xs) > mean(own)-0.1 {
			t.Errorf("voice %s scores %.3f on average against the owner's %.3f", v, mean(xs), mean(own))
		}
	}
	// Voices that sound clearly different are never taken for the owner.
	for _, v := range []string{"s3", "s330", "s420"} {
		for _, x := range scores[v] {
			if x >= speaker.DefaultThreshold {
				t.Errorf("voice %s scored %.3f", v, x)
			}
		}
	}
}
