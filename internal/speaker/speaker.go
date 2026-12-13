package speaker

import (
	"math"
	"time"
)

// Who is what a voice was recognized as.
type Who string

// Kinds of voice, as the action log and the bus record them.
const (
	// Owner is the enrolled voice.
	Owner Who = "owner"
	// Guest is a voice the owner allowed with a click, for a while.
	Guest Who = "guest"
	// Unknown is a voice that was scored and matched no one.
	Unknown Who = "unknown"
	// Unverified is speech too short to score (under MinSpeech). With
	// recognition on it gets a guest's rights at most: reading and
	// everyday acts, never outward, destructive or security-sensitive
	// requests. It is never used for adaptation.
	Unverified Who = "unverified"
	// Failed is speech long enough to score that could not be scored: the
	// model would not load, the embedder failed, or the check took too
	// long. It is treated as an unknown voice: recognition fails closed.
	Failed Who = "failed"
)

// Mode is config speaker.mode.
type Mode string

// Values of speaker.mode, loosest first.
const (
	// ModeOff: every voice is the owner.
	ModeOff Mode = "off"
	// ModeLimit: an unknown voice may only read and ask questions.
	ModeLimit Mode = "limit"
	// ModeOwnerOnly: an unknown voice is ignored.
	ModeOwnerOnly Mode = "owner-only"
)

// Modes lists the values of speaker.mode, loosest first.
var Modes = []string{string(ModeOff), string(ModeLimit), string(ModeOwnerOnly)}

// Defaults and limits.
const (
	// DefaultThreshold is speaker.threshold: the cosine similarity at which
	// a voice counts as the owner (or as a guest). For TitaNet-small on one-
	// to two-second commands, the owner's clips scored 0.56 to 0.88 against
	// an averaged enrollment and clearly different voices 0.2 to 0.45; a
	// similar voice reached 0.7 (ADR-0077).
	DefaultThreshold = 0.6
	// DefaultGuestFor is speaker.guest_minutes.
	DefaultGuestFor = 60 * time.Minute
	// MinSpeech is the least audio that is scored; shorter is Unverified.
	MinSpeech = time.Second
	// MinReading is the least speech one enrollment sentence must have.
	MinReading = 1500 * time.Millisecond
	// MinReadings is how many consistent readings an enrollment needs.
	MinReadings = 4
	// OutlierScore is the score below which a reading is taken for someone
	// else, or for noise, and dropped. Clearly different voices measured
	// 0.2 to 0.45 against an enrolled voice (ADR-0077), so it sits above
	// them.
	OutlierScore = 0.5
	// AdaptMargin is how far above the threshold an owner utterance must
	// score to be folded into the profile, and AdaptMinSpeech how long it
	// must be.
	AdaptMargin    = 0.15
	AdaptMinSpeech = 2 * time.Second
	// AdaptRate is the weight of each new utterance in the adaptation
	// vector, AdaptMaxWeight the most the adaptation vector ever weighs
	// against the enrolled centroid, and AdaptRamp how many utterances it
	// takes to get there.
	AdaptRate      = 0.1
	AdaptMaxWeight = 0.3
	AdaptRamp      = 20
)

// Settings are the speaker.* settings.
type Settings struct {
	Mode      Mode
	Threshold float64
	// GuestFor is how long an allowed guest stays allowed.
	GuestFor time.Duration
	// Adapt folds confident owner utterances into the profile.
	Adapt bool
}

func (s Settings) withDefaults() Settings {
	if s.Mode == "" {
		s.Mode = ModeOff
	}
	if s.Threshold <= 0 || s.Threshold >= 1 {
		s.Threshold = DefaultThreshold
	}
	if s.GuestFor <= 0 {
		s.GuestFor = DefaultGuestFor
	}
	return s
}

// Cosine is the cosine similarity of a and b, in [-1, 1]; 0 when either is
// all zeros or their lengths differ.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// normalized returns v scaled to length 1 (a copy), or nil if it is all
// zeros or holds a NaN or an infinity.
func normalized(v []float32) []float32 {
	var n float64
	for _, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		n += f * f
	}
	if n == 0 {
		return nil
	}
	n = math.Sqrt(n)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out
}

// mean is the normalized average of the normalized vectors in vs, which
// must all have the same length.
func mean(vs [][]float32) []float32 {
	if len(vs) == 0 {
		return nil
	}
	sum := make([]float64, len(vs[0]))
	for _, v := range vs {
		for i, x := range normalized(v) {
			sum[i] += float64(x)
		}
	}
	out := make([]float32, len(sum))
	for i, x := range sum {
		out[i] = float32(x / float64(len(vs)))
	}
	return normalized(out)
}

// blend returns the normalized wa*a + wb*b.
func blend(a []float32, wa float64, b []float32, wb float64) []float32 {
	out := make([]float32, len(a))
	for i := range a {
		out[i] = float32(wa*float64(a[i]) + wb*float64(b[i]))
	}
	return normalized(out)
}
