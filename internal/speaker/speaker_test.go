package speaker_test

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
	"github.com/irobinson010/footman/internal/speech/fake"
)

// The voices in these tests: the fake embedder tells them apart by level.
const (
	kate = 0.3 // the owner
	noah = 0.5 // a stranger
	sam  = 0.7 // another stranger
)

func newRecognizer(t *testing.T) (*speaker.Recognizer, *fake.SpeakerEmbedder) {
	t.Helper()
	e := fake.NewSpeakerEmbedder()
	r := &speaker.Recognizer{Embedder: e, Path: speaker.ProfilePath(t.TempDir()), Model: "fake-model"}
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, GuestFor: time.Hour})
	return r, e
}

// enroll reads every sentence as Kate.
func enroll(t *testing.T, r *speaker.Recognizer) *speaker.Profile {
	t.Helper()
	en := r.Enroll()
	for range speaker.Sentences {
		rd, err := en.Add(context.Background(), fake.Voice(kate, 3*time.Second))
		if err != nil || !rd.Accepted {
			t.Fatalf("Add = %+v, %v", rd, err)
		}
	}
	p, err := en.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// unit makes a vector of the fake's length from the first values given.
func unit(vals ...float32) []float32 {
	v := make([]float32, fake.SpeakerDim)
	copy(v, vals)
	return v
}

func TestCosine(t *testing.T) {
	for _, c := range []struct {
		a, b []float32
		want float64
	}{
		{[]float32{1, 0}, []float32{1, 0}, 1},
		{[]float32{1, 0}, []float32{0, 2}, 0},
		{[]float32{1, 1}, []float32{-1, -1}, -1},
		{[]float32{3, 4}, []float32{4, 3}, 24.0 / 25},
		{[]float32{0, 0}, []float32{1, 0}, 0},
		{[]float32{1}, []float32{1, 0}, 0},
	} {
		if got := speaker.Cosine(c.a, c.b); math.Abs(got-c.want) > 1e-6 {
			t.Errorf("Cosine(%v, %v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestEnrollmentAveragesAndStoresOnlyTheEmbedding(t *testing.T) {
	r, e := newRecognizer(t)
	// Two slightly different readings of Kate's voice average to the
	// direction between them.
	e.Set(0.3, unit(1, 0.2))
	e.Set(0.4, unit(1, -0.2))
	en := r.Enroll()
	for i := range 6 {
		lvl := float32(0.3)
		if i%2 == 1 {
			lvl = 0.4
		}
		if rd, err := en.Add(context.Background(), fake.Voice(lvl, 2*time.Second)); err != nil || !rd.Accepted || rd.Count != i+1 || rd.Needed != 6 {
			t.Fatalf("reading %d: %+v, %v", i, rd, err)
		}
	}
	p, err := en.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if p.Count != 6 || p.Dim != fake.SpeakerDim || p.Model != "fake-model" || p.AdaptCount != 0 {
		t.Errorf("profile = %+v", p)
	}
	if got := speaker.Cosine(p.Centroid, unit(1)); math.Abs(got-1) > 1e-6 {
		t.Errorf("centroid %v is not the average direction (cosine %v)", p.Centroid, got)
	}

	// The file holds the embedding and the count, and nothing like audio.
	fi, err := os.Stat(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("profile mode = %v, want 0600", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(r.Path)
	for _, k := range []string{`"centroid"`, `"count":6`, `"model":"fake-model"`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("profile file lacks %s: %s", k, raw)
		}
	}
	if strings.Contains(string(raw), "samples") || len(raw) > 4096 {
		t.Errorf("profile file looks like it holds more than an embedding (%d bytes)", len(raw))
	}

	// Round trip: a new recognizer reads the same profile.
	r2 := &speaker.Recognizer{Embedder: e, Path: r.Path, Model: "fake-model"}
	if err := r2.Load(); err != nil || !r2.Enrolled() {
		t.Fatalf("Load = %v, enrolled %v", err, r2.Enrolled())
	}
	back, err := speaker.LoadProfile(r.Path)
	if err != nil || back.Count != 6 || speaker.Cosine(back.Centroid, p.Centroid) < 0.999999 {
		t.Fatalf("LoadProfile = %+v, %v", back, err)
	}
}

func TestEnrollmentRejectsShortAndOddReadings(t *testing.T) {
	r, _ := newRecognizer(t)
	en := r.Enroll()
	ctx := context.Background()
	if rd, _ := en.Add(ctx, fake.Voice(kate, time.Second)); rd.Accepted || !strings.Contains(rd.Problem, "too short") {
		t.Errorf("short reading = %+v", rd)
	}
	if rd, _ := en.Add(ctx, fake.Voice(kate, 2*time.Second)); !rd.Accepted {
		t.Fatalf("first reading = %+v", rd)
	}
	// Noah reading in the middle is someone else.
	if rd, _ := en.Add(ctx, fake.Voice(noah, 2*time.Second)); rd.Accepted || rd.Count != 1 || rd.Problem == "" {
		t.Errorf("odd reading = %+v", rd)
	}
	if _, err := en.Finish(); !errors.Is(err, speaker.ErrNotEnough) {
		t.Errorf("Finish with one reading = %v, want ErrNotEnough", err)
	}
	if r.Enrolled() {
		t.Error("a failed enrollment left a profile")
	}
}

// A first reading by someone else does not lock the owner out: once the
// owner's readings outnumber it, it is dropped (leave one out).
func TestEnrollmentDropsAnOddFirstReading(t *testing.T) {
	r, _ := newRecognizer(t)
	en := r.Enroll()
	ctx := context.Background()
	if rd, _ := en.Add(ctx, fake.Voice(noah, 2*time.Second)); !rd.Accepted {
		t.Fatalf("first reading = %+v", rd)
	}
	if rd, _ := en.Add(ctx, fake.Voice(kate, 2*time.Second)); rd.Accepted || rd.Count != 1 {
		t.Errorf("second reading = %+v, want it set aside", rd)
	}
	rd, _ := en.Add(ctx, fake.Voice(kate, 2*time.Second))
	if !rd.Accepted || rd.Count != 2 {
		t.Fatalf("third reading = %+v, want Noah's dropped and Kate's two kept", rd)
	}
	for range 3 {
		if rd, _ := en.Add(ctx, fake.Voice(kate, 2*time.Second)); !rd.Accepted {
			t.Fatalf("reading = %+v", rd)
		}
	}
	if _, err := en.Finish(); err != nil {
		t.Fatal(err)
	}
	if c := r.Identify(ctx, fake.Voice(kate, 3*time.Second)); c.Who != speaker.Owner {
		t.Errorf("Kate = %+v", c)
	}
	if c := r.Identify(ctx, fake.Voice(noah, 3*time.Second)); c.Who != speaker.Unknown {
		t.Errorf("Noah = %+v", c)
	}
}

// A reading that scores like a different speaker (0.2 to 0.45 measured,
// ADR-0077) is dropped.
func TestEnrollmentOutlierScoreIsAboveDifferentSpeakers(t *testing.T) {
	if speaker.OutlierScore < 0.45 {
		t.Fatalf("OutlierScore %v lets in readings that score like a different speaker", speaker.OutlierScore)
	}
	r, e := newRecognizer(t)
	e.Set(kate, unit(1))
	e.Set(0.9, unit(0.4, float32(math.Sqrt(1-0.16))))
	en := r.Enroll()
	ctx := context.Background()
	for range 3 {
		if rd, _ := en.Add(ctx, fake.Voice(kate, 2*time.Second)); !rd.Accepted {
			t.Fatalf("reading = %+v", rd)
		}
	}
	if rd, _ := en.Add(ctx, fake.Voice(0.9, 2*time.Second)); rd.Accepted {
		t.Errorf("a reading at cosine 0.4 was kept: %+v", rd)
	}
}

func TestReEnrollReplacesAndForgetRemoves(t *testing.T) {
	r, e := newRecognizer(t)
	enroll(t, r)
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Owner {
		t.Fatalf("Kate after enrolling = %+v", c)
	}
	// Noah enrolls over it: now he is the owner and Kate is not.
	e.Set(kate, unit(0, 0, 1))
	en := r.Enroll()
	for range 5 {
		if rd, err := en.Add(context.Background(), fake.Voice(noah, 2*time.Second)); err != nil || !rd.Accepted {
			t.Fatal(rd, err)
		}
	}
	if _, err := en.Finish(); err != nil {
		t.Fatal(err)
	}
	if c := r.Identify(context.Background(), fake.Voice(noah, 3*time.Second)); c.Who != speaker.Owner {
		t.Errorf("Noah after re-enrolling = %+v", c)
	}
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Unknown {
		t.Errorf("Kate after Noah re-enrolled = %+v", c)
	}
	had, err := r.Forget()
	if err != nil || !had {
		t.Fatalf("Forget = %v, %v", had, err)
	}
	if _, err := os.Stat(r.Path); !os.IsNotExist(err) {
		t.Errorf("profile still on disk: %v", err)
	}
	if r.Enrolled() || r.Mode() != speaker.ModeOff {
		t.Errorf("after Forget: enrolled %v, mode %v", r.Enrolled(), r.Mode())
	}
	if c := r.Identify(context.Background(), fake.Voice(noah, 3*time.Second)); c.Who != speaker.Unverified {
		t.Errorf("without a profile = %+v, want unverified", c)
	}
	if had, _ := r.Forget(); had {
		t.Error("Forget twice reported a profile the second time")
	}
}

func TestScoringThresholds(t *testing.T) {
	r, e := newRecognizer(t)
	// The owner's centroid is the first axis; other voices are set at
	// chosen angles to it.
	e.Set(kate, unit(1))
	enroll(t, r)
	at := func(cos float64) []float32 {
		return unit(float32(cos), float32(math.Sqrt(1-cos*cos)))
	}
	e.Set(0.6, at(0.62))
	e.Set(0.8, at(0.48))
	for _, c := range []struct {
		threshold float64
		level     float32
		want      speaker.Who
	}{
		{0.5, 0.6, speaker.Owner},
		{0.5, 0.8, speaker.Unknown},
		{0.45, 0.8, speaker.Owner},
		{0.7, 0.6, speaker.Unknown},
		{0.5, noah, speaker.Unknown},
	} {
		r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: c.threshold})
		got := r.Identify(context.Background(), fake.Voice(c.level, 3*time.Second))
		if got.Who != c.want {
			t.Errorf("threshold %v, level %v: %+v, want %s", c.threshold, c.level, got, c.want)
		}
	}
	// The default threshold applies when the setting is out of range.
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0})
	if s := r.Settings(); s.Threshold != speaker.DefaultThreshold || s.GuestFor != speaker.DefaultGuestFor {
		t.Errorf("defaults = %+v", s)
	}
}

// Speech too short to score is unverified and gets a guest's rights at most:
// everyday acts, never outward, destructive or sensitive ones.
func TestShortUtterancesGetAGuestsRights(t *testing.T) {
	r, e := newRecognizer(t)
	enroll(t, r)
	before := e.Calls()
	c := r.Identify(context.Background(), fake.Voice(noah, 900*time.Millisecond))
	if c.Who != speaker.Unverified || c.Score != 0 {
		t.Errorf("short stranger = %+v, want unverified", c)
	}
	if e.Calls() != before {
		t.Error("a short utterance was embedded")
	}
	for _, mode := range []speaker.Mode{speaker.ModeLimit, speaker.ModeOwnerOnly} {
		if v := speaker.Decide(mode, c.Who, plugins.Act, false); v != speaker.Allow {
			t.Errorf("%s: an unverified everyday act is %v", mode, v)
		}
		for _, l := range []plugins.Permission{plugins.Outward, plugins.Destructive} {
			if v := speaker.Decide(mode, c.Who, l, false); v != speaker.Refuse {
				t.Errorf("%s: an unverified %v request is %v, want refused", mode, l, v)
			}
		}
		if v := speaker.Decide(mode, c.Who, plugins.Act, true); v != speaker.Refuse {
			t.Errorf("%s: an unverified sensitive request is %v, want refused", mode, v)
		}
	}
}

// Scoring fails closed: speech long enough to score that cannot be scored
// is Failed, which the policy treats as an unknown voice.
func TestScoringFailureFailsClosed(t *testing.T) {
	r, e := newRecognizer(t)
	enroll(t, r)
	e.Fail(errors.New("model gone"))
	c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second))
	if c.Who != speaker.Failed || c.Err == nil || !c.Voice.Empty() {
		t.Errorf("failed embedding = %+v, want failed", c)
	}
	if v := speaker.Decide(speaker.ModeLimit, c.Who, plugins.Act, false); v != speaker.Refuse {
		t.Errorf("limit: a failed check may act: %v", v)
	}
	if v := speaker.Decide(speaker.ModeOwnerOnly, c.Who, plugins.Read, false); v != speaker.Ignore {
		t.Errorf("owner-only: a failed check is %v, want ignored", v)
	}
	e.Fail(nil)
	// A cancelled context fails too, as does a recognizer that is not
	// ready (the model is not downloaded), without embedding anything.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c := r.Identify(ctx, fake.Voice(kate, 3*time.Second)); c.Who != speaker.Failed {
		t.Errorf("cancelled = %+v", c)
	}
	r.Ready = func() error { return errors.New("the speaker model is not downloaded") }
	before := e.Calls()
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Failed || e.Calls() != before {
		t.Errorf("not ready = %+v, embedded %d", c, e.Calls()-before)
	}
	if st := r.Status(); !strings.Contains(st.Problem, "not downloaded") || st.Mode != speaker.ModeLimit {
		t.Errorf("Status = %+v", st)
	}
	r.Ready = nil
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Owner {
		t.Errorf("ready again = %+v", c)
	}
}

func TestPolicyEveryModeAndLevel(t *testing.T) {
	levels := []plugins.Permission{plugins.Read, plugins.Act, plugins.Outward, plugins.Destructive}
	A, R, I := speaker.Allow, speaker.Refuse, speaker.Ignore
	for _, c := range []struct {
		mode speaker.Mode
		who  speaker.Who
		want [4]speaker.Verdict // Read, Act, Outward, Destructive, not sensitive
		sens [4]speaker.Verdict // the same, security-sensitive
	}{
		{speaker.ModeOff, speaker.Unknown, [4]speaker.Verdict{A, A, A, A}, [4]speaker.Verdict{A, A, A, A}},
		{speaker.ModeOff, speaker.Guest, [4]speaker.Verdict{A, A, A, A}, [4]speaker.Verdict{A, A, A, A}},
		{speaker.ModeLimit, speaker.Owner, [4]speaker.Verdict{A, A, A, A}, [4]speaker.Verdict{A, A, A, A}},
		{speaker.ModeLimit, speaker.Unverified, [4]speaker.Verdict{A, A, R, R}, [4]speaker.Verdict{A, R, R, R}},
		{speaker.ModeLimit, speaker.Failed, [4]speaker.Verdict{A, R, R, R}, [4]speaker.Verdict{R, R, R, R}},
		{speaker.ModeLimit, speaker.Guest, [4]speaker.Verdict{A, A, R, R}, [4]speaker.Verdict{A, R, R, R}},
		{speaker.ModeLimit, speaker.Unknown, [4]speaker.Verdict{A, R, R, R}, [4]speaker.Verdict{R, R, R, R}},
		{speaker.ModeOwnerOnly, speaker.Owner, [4]speaker.Verdict{A, A, A, A}, [4]speaker.Verdict{A, A, A, A}},
		{speaker.ModeOwnerOnly, speaker.Unverified, [4]speaker.Verdict{A, A, R, R}, [4]speaker.Verdict{A, R, R, R}},
		{speaker.ModeOwnerOnly, speaker.Failed, [4]speaker.Verdict{I, I, I, I}, [4]speaker.Verdict{I, I, I, I}},
		{speaker.ModeOwnerOnly, speaker.Guest, [4]speaker.Verdict{A, A, R, R}, [4]speaker.Verdict{A, R, R, R}},
		{speaker.ModeOwnerOnly, speaker.Unknown, [4]speaker.Verdict{I, I, I, I}, [4]speaker.Verdict{I, I, I, I}},
	} {
		for i, l := range levels {
			if got := speaker.Decide(c.mode, c.who, l, false); got != c.want[i] {
				t.Errorf("%s, %s, %v: %v, want %v", c.mode, c.who, l, got, c.want[i])
			}
			if got := speaker.Decide(c.mode, c.who, l, true); got != c.sens[i] {
				t.Errorf("%s, %s, %v, sensitive: %v, want %v", c.mode, c.who, l, got, c.sens[i])
			}
		}
	}
}

func TestGuestsAreKeptInMemoryForAWhile(t *testing.T) {
	r, _ := newRecognizer(t)
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	enroll(t, r)
	c := r.Identify(context.Background(), fake.Voice(noah, 3*time.Second))
	if c.Who != speaker.Unknown {
		t.Fatalf("Noah = %+v", c)
	}
	until, err := r.AllowGuest(c.Voice)
	if err != nil || !until.Equal(now.Add(time.Hour)) {
		t.Fatalf("AllowGuest = %v, %v", until, err)
	}
	if c := r.Identify(context.Background(), fake.Voice(noah, 3*time.Second)); c.Who != speaker.Guest || c.Score < 0.99 {
		t.Errorf("Noah as a guest = %+v", c)
	}
	if c := r.Identify(context.Background(), fake.Voice(sam, 3*time.Second)); c.Who != speaker.Unknown {
		t.Errorf("Sam is not the guest: %+v", c)
	}
	// Nothing about the guest reaches the disk.
	raw, _ := os.ReadFile(r.Path)
	before := string(raw)
	if g := r.Guests(); len(g) != 1 {
		t.Errorf("Guests = %v", g)
	}
	now = now.Add(time.Hour)
	if c := r.Identify(context.Background(), fake.Voice(noah, 3*time.Second)); c.Who != speaker.Unknown {
		t.Errorf("Noah after his hour = %+v", c)
	}
	if raw, _ := os.ReadFile(r.Path); string(raw) != before {
		t.Error("the profile file changed because of a guest")
	}
	if _, err := r.AllowGuest(speaker.Voice{}); err == nil {
		t.Error("AllowGuest of an empty voice succeeded")
	}
	_, _ = r.AllowGuest(c.Voice)
	if n := r.EndGuests(); n != 1 || len(r.Guests()) != 0 {
		t.Errorf("EndGuests = %d, guests %v", n, r.Guests())
	}
	// Last never carries the voice out.
	if last, _ := r.Last(); !last.Voice.Empty() {
		t.Error("Last returned a voice")
	}
}

func TestAdaptationDriftIsCapped(t *testing.T) {
	r, e := newRecognizer(t)
	e.Set(kate, unit(1))
	enroll(t, r)
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, Adapt: true})
	// Kate with a cold: still clearly her, a little off the enrolled axis.
	cold := float32(0.9)
	e.Set(cold, unit(0.85, 0.53))
	for range 200 {
		c := r.Identify(context.Background(), fake.Voice(cold, 3*time.Second))
		if c.Who != speaker.Owner || !r.Adapt(c) {
			t.Fatalf("Kate with a cold = %+v, not adapted", c)
		}
	}
	p, err := speaker.LoadProfile(r.Path)
	if err != nil || p.AdaptCount != 200 {
		t.Fatalf("adapted profile = %+v, %v", p, err)
	}
	// Now the adaptation vector points at right angles to the enrolled
	// voice, the worst case: whatever is folded in, what a voice is
	// scored against stays within cosine 0.9 of the enrolled centroid.
	p.Adapted = unit(0, 1)
	if err := speaker.SaveProfile(r.Path, p); err != nil {
		t.Fatal(err)
	}
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	e.Set(0.6, unit(0, 1))
	got := r.Identify(context.Background(), fake.Voice(0.6, 3*time.Second))
	if got.Score > 0.45 {
		t.Errorf("a voice at right angles to the owner scores %v after drift; the cap should hold it near 0.39", got.Score)
	}
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Owner || c.Score < 0.9 {
		t.Errorf("enrolled voice after maximum drift = %+v, want owner with score ≥ 0.9", c)
	}
}

func TestAdaptationNeedsAMarginALengthAndTheSetting(t *testing.T) {
	r, e := newRecognizer(t)
	e.Set(kate, unit(1))
	enroll(t, r)
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, Adapt: true})
	e.Set(0.6, unit(0.6, 0.8)) // owner, but only 0.1 above the threshold
	if c := r.Identify(context.Background(), fake.Voice(0.6, 3*time.Second)); c.Who != speaker.Owner || r.Adapt(c) {
		t.Errorf("barely the owner = %+v, want no adaptation", c)
	}
	if c := r.Identify(context.Background(), fake.Voice(kate, 1500*time.Millisecond)); r.Adapt(c) {
		t.Error("a 1.5 s utterance was folded in")
	}
	// Identify alone never adapts: only an accepted turn does (Adapt).
	for range 5 {
		r.Identify(context.Background(), fake.Voice(kate, 3*time.Second))
	}
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, Adapt: false})
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); r.Adapt(c) {
		t.Error("adapted with speaker.adapt off")
	}
	p, _ := speaker.LoadProfile(r.Path)
	if p.AdaptCount != 0 {
		t.Errorf("AdaptCount = %d", p.AdaptCount)
	}
	if st := r.Status(); st.Adapted != 0 {
		t.Errorf("Status.Adapted = %d", st.Adapted)
	}
}

// Adaptation is gated on the enrolled centroid as well as on what is
// scored now, so the adapted profile cannot ratchet towards a voice that
// is only close to the adaptation.
func TestAdaptationIsGatedOnTheEnrolledVoice(t *testing.T) {
	r, e := newRecognizer(t)
	e.Set(kate, unit(1))
	enroll(t, r)
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, Adapt: true})
	// Pull the adaptation as far as it goes towards the second axis.
	p, err := speaker.LoadProfile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	p.Adapted, p.AdaptCount = unit(0, 1), speaker.AdaptRamp
	if err := speaker.SaveProfile(r.Path, p); err != nil {
		t.Fatal(err)
	}
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	// A voice between the enrolled one and the adaptation scores well
	// above the gate against the blend, but not against the enrollment.
	e.Set(0.6, unit(0.62, 0.78))
	c := r.Identify(context.Background(), fake.Voice(0.6, 3*time.Second))
	if c.Who != speaker.Owner || c.Score < 0.65 {
		t.Fatalf("voice near the adaptation = %+v", c)
	}
	if r.Adapt(c) {
		t.Error("adapted from a voice that is not clearly the enrolled one")
	}
	// The enrolled voice itself still adapts.
	if c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); !r.Adapt(c) {
		t.Errorf("the enrolled voice = %+v, not adapted", c)
	}
}

// An adaptation scored against a profile that was forgotten or replaced
// meanwhile is not applied.
func TestAdaptAfterForgetOrReEnrollIsDropped(t *testing.T) {
	r, e := newRecognizer(t)
	e.Set(kate, unit(1))
	enroll(t, r)
	r.Configure(speaker.Settings{Mode: speaker.ModeLimit, Threshold: 0.5, Adapt: true})
	c := r.Identify(context.Background(), fake.Voice(kate, 3*time.Second))
	enroll(t, r)
	if r.Adapt(c) {
		t.Error("adapted a re-enrolled profile with an utterance scored against the old one")
	}
	c = r.Identify(context.Background(), fake.Voice(kate, 3*time.Second))
	if _, err := r.Forget(); err != nil {
		t.Fatal(err)
	}
	if r.Adapt(c) {
		t.Error("adapted after Forget")
	}
	if _, err := os.Stat(r.Path); !os.IsNotExist(err) {
		t.Errorf("a forgotten profile is back on disk: %v", err)
	}
}

func TestProfileFromAnotherModelIsNotUsed(t *testing.T) {
	r, e := newRecognizer(t)
	enroll(t, r)
	r2 := &speaker.Recognizer{Embedder: e, Path: r.Path, Model: "other-model"}
	r2.Configure(speaker.Settings{Mode: speaker.ModeLimit})
	if err := r2.Load(); err == nil || r2.Enrolled() {
		t.Fatalf("Load = %v, enrolled %v", err, r2.Enrolled())
	}
	if st := r2.Status(); st.Mismatch != "fake-model" || st.Enrolled || st.Problem == "" {
		t.Errorf("Status = %+v", st)
	}
	// It fails closed: the mode stays, and every voice is Failed, the
	// owner's too, until the owner enrolls again or forgets it.
	if m := r2.Mode(); m != speaker.ModeLimit {
		t.Errorf("Mode with an unusable profile = %v, want limit", m)
	}
	if c := r2.Identify(context.Background(), fake.Voice(kate, 3*time.Second)); c.Who != speaker.Failed {
		t.Errorf("Kate with an unusable profile = %+v, want failed", c)
	}
	// A broken file is an error, not a profile.
	if err := os.WriteFile(r.Path, []byte(`{"version":1,"dim":3,"centroid":[0,0,0]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := speaker.LoadProfile(r.Path); err == nil {
		t.Error("an empty centroid loaded")
	}
	if err := r2.Load(); err == nil || r2.Mode() != speaker.ModeLimit {
		t.Errorf("a broken file: Load = %v, mode %v", err, r2.Mode())
	}
	if had, err := r2.Forget(); err != nil || !had || r2.Mode() != speaker.ModeOff {
		t.Errorf("Forget of a broken profile = %v, %v, mode %v", had, err, r2.Mode())
	}
	if p, err := speaker.LoadProfile(filepath.Join(t.TempDir(), "none.json")); p != nil || err != nil {
		t.Errorf("missing file = %v, %v", p, err)
	}
}

// A command scored alone as well as behind a wake word said on its own: the
// less trusted verdict counts when the command is long enough to score, and
// the whole decides when it is not.
func TestIdentifyPartsTakesTheLowerVerdict(t *testing.T) {
	r, e := newRecognizer(t)
	enroll(t, r)
	ctx := context.Background()
	mixed := fake.Voice(kate, 2*time.Second) // scores as Kate
	for _, c := range []struct {
		name  string
		alone speech.Audio
		want  speaker.Who
	}{
		{"none", speech.Audio{}, speaker.Owner},
		{"the owner", fake.Voice(kate, 1200*time.Millisecond), speaker.Owner},
		{"a stranger", fake.Voice(noah, 1200*time.Millisecond), speaker.Unknown},
		{"too short to score", fake.Voice(noah, 600*time.Millisecond), speaker.Owner},
	} {
		got := r.IdentifyParts(ctx, mixed, c.alone)
		if got.Who != c.want {
			t.Errorf("%s: %+v, want %s", c.name, got, c.want)
		}
		if last, _ := r.Last(); last.Who != got.Who {
			t.Errorf("%s: Last = %s, want the verdict returned (%s)", c.name, last.Who, got.Who)
		}
	}
	// A failed check of the whole fails closed without scoring more.
	e.Fail(errors.New("no model"))
	before := e.Calls()
	if got := r.IdentifyParts(ctx, mixed, fake.Voice(kate, 1200*time.Millisecond)); got.Who != speaker.Failed {
		t.Errorf("failed: %+v", got)
	}
	if n := e.Calls() - before; n != 1 {
		t.Errorf("embedded %d clips after a failure, want 1", n)
	}
}
