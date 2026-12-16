package speaker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/speech"
)

// Voice is the voice of one scored utterance. It carries the embedding so
// the owner can allow it as a guest, but keeps it unexported: nothing
// outside this package can log, publish or store it.
type Voice struct{ emb []float32 }

// Empty reports whether v holds no voice.
func (v Voice) Empty() bool { return len(v.emb) == 0 }

// Check is the result of scoring one utterance.
type Check struct {
	Who Who
	// Score is the best cosine similarity found: against the owner, or
	// against the matching guest. 0 for Unverified and Failed.
	Score float64
	// Audio is how long the scored audio was.
	Audio time.Duration
	// Voice is the utterance's voice, for AllowGuest and Adapt. Empty for
	// Unverified and Failed.
	Voice Voice
	// Err is why an utterance long enough to score was not scored (Failed).
	Err error

	// adapt is true when the utterance may be folded into the profile
	// (Adapt), and epoch the profile it was scored against.
	adapt bool
	epoch uint64
}

// Recognizer scores utterances against the owner's profile and the allowed
// guests (ADR-0077). Set Embedder, Path and Model, then call Load. It is
// safe for concurrent use.
type Recognizer struct {
	// Embedder computes the embeddings. Required.
	Embedder speech.SpeakerEmbedder
	// Path is the profile file (ProfilePath).
	Path string
	// Model is the catalog ID of the embedder's model; a profile made with
	// another model is not used.
	Model string
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Logf reports failures to save the adapted profile. May be nil.
	Logf func(format string, args ...any)
	// Ready, if set, says why voices cannot be scored now (the model is not
	// downloaded, say), or nil. While it fails, every utterance long
	// enough to score is Failed, and Status reports the problem.
	Ready func() error
	// Live, if set, returns the current speaker.* settings on every use, so
	// a config change applies at once; Configure is then ignored.
	Live func() Settings

	// saveMu orders the writes of the profile file: enrolling, forgetting,
	// loading and saving an adaptation.
	saveMu sync.Mutex
	// beforeSave, if set, runs before an adaptation is saved (tests).
	beforeSave func()

	mu       sync.Mutex
	set      Settings
	prof     *Profile
	mismatch string // the model of a profile that was not used
	// broken says why a profile file exists but cannot be used (another
	// model, or unreadable): voices are then Failed, not waved through.
	broken string
	// gen counts every change of the profile, and epoch every enrollment,
	// forgetting and load: a save of an older gen is dropped, and an
	// utterance scored against an older epoch is not adapted from.
	gen, epoch uint64
	guests     []guest
	last       Check
	lastAt     time.Time
}

type guest struct {
	emb   []float32
	until time.Time
}

func (r *Recognizer) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Load reads the profile from Path. A missing file means not enrolled. A
// profile made with another model, or one that cannot be read, is kept on
// disk but not used, and recognition fails closed: every voice long enough
// to score is Failed until the owner enrolls again or forgets it.
func (r *Recognizer) Load() error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	p, err := LoadProfile(r.Path)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prof, r.mismatch, r.broken = nil, "", ""
	r.gen++
	r.epoch++
	if err != nil {
		r.broken = fmt.Sprintf("the voice profile could not be read (%v): enroll again with footman voice enroll", err)
		return err
	}
	if p != nil && p.Model != r.Model {
		r.mismatch = p.Model
		r.broken = fmt.Sprintf("the voice profile was made with %s, not %s: enroll again with footman voice enroll", p.Model, r.Model)
		return errors.New(r.broken)
	}
	r.prof = p
	return nil
}

// Configure applies the speaker.* settings.
func (r *Recognizer) Configure(s Settings) {
	r.mu.Lock()
	r.set = s.withDefaults()
	r.mu.Unlock()
}

// Settings returns the settings in use.
func (r *Recognizer) Settings() Settings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settingsLocked()
}

func (r *Recognizer) settingsLocked() Settings {
	if r.Live != nil {
		return r.Live().withDefaults()
	}
	return r.set.withDefaults()
}

// Enrolled reports whether there is a usable profile.
func (r *Recognizer) Enrolled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.prof != nil
}

// Mode is the mode in effect: the setting, or ModeOff without a profile.
// A profile file that exists but cannot be used keeps the setting, so
// recognition fails closed.
func (r *Recognizer) Mode() Mode {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.prof == nil && r.broken == "" {
		return ModeOff
	}
	return r.settingsLocked().Mode
}

func (r *Recognizer) setProfile(p *Profile) error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	if err := SaveProfile(r.Path, p); err != nil {
		return fmt.Errorf("save voice profile: %w", err)
	}
	r.mu.Lock()
	r.prof, r.mismatch, r.broken = p, "", ""
	r.gen++
	r.epoch++
	r.mu.Unlock()
	return nil
}

// Forget deletes the profile and reports whether there was one. Guests stay
// until they expire, but without a profile no voice is checked.
func (r *Recognizer) Forget() (bool, error) {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	ok, err := RemoveProfile(r.Path)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	had := r.prof != nil || r.broken != ""
	r.prof, r.mismatch, r.broken = nil, "", ""
	r.gen++
	r.epoch++
	r.last, r.lastAt = Check{}, time.Time{}
	r.mu.Unlock()
	return ok || had, nil
}

// Identify scores the voice in a. Audio shorter than MinSpeech is
// Unverified; audio long enough that cannot be scored (Ready fails, the
// embedder fails or ctx ends) is Failed, as is every voice while the profile
// file cannot be used. Without a profile it returns Unverified without
// embedding anything. A confident owner utterance is marked for Adapt,
// which the caller calls once the turn is accepted.
func (r *Recognizer) Identify(ctx context.Context, a speech.Audio) Check {
	c := Check{Who: Unverified, Audio: a.Duration()}
	r.mu.Lock()
	enrolled, broken := r.prof != nil, r.broken
	r.mu.Unlock()
	switch {
	case broken != "":
		c.Who, c.Err = Failed, errors.New(broken)
		return r.remember(c)
	case !enrolled || c.Audio < MinSpeech:
		return r.remember(c)
	}
	var emb []float32
	err := ctx.Err()
	if err == nil && r.Ready != nil {
		err = r.Ready()
	}
	if err == nil {
		emb, err = r.Embedder.Embed(ctx, a)
	}
	if err == nil && normalized(emb) == nil {
		err = errors.New("empty embedding")
	}
	if err != nil {
		c.Who, c.Err = Failed, err
		return r.remember(c)
	}
	c.Voice = Voice{emb: emb}
	now := r.now()
	r.mu.Lock()
	p, s := r.prof, r.settingsLocked()
	if p == nil { // forgotten meanwhile
		r.mu.Unlock()
		return r.remember(Check{Who: Unverified, Audio: c.Audio})
	}
	c.Score = Cosine(emb, p.current())
	switch {
	case c.Score >= s.Threshold:
		c.Who = Owner
		// Only an utterance that is clearly the owner against both what is
		// scored now and what was enrolled may move the profile, so it
		// cannot ratchet away from the enrollment.
		gate := s.Threshold + AdaptMargin
		c.adapt = c.Audio >= AdaptMinSpeech && c.Score >= gate && Cosine(emb, p.Centroid) >= gate
		c.epoch = r.epoch
	default:
		c.Who = Unknown
		r.pruneLocked(now)
		best := -1.0
		for _, g := range r.guests {
			if sc := Cosine(emb, g.emb); sc > best {
				best = sc
			}
		}
		if best >= s.Threshold {
			c.Who, c.Score = Guest, best
		}
	}
	r.mu.Unlock()
	return r.remember(c)
}

// rank orders verdicts from the least trusted up, for IdentifyParts.
var rank = map[Who]int{Failed: 0, Unknown: 1, Unverified: 2, Guest: 3, Owner: 4}

// IdentifyParts scores whole, the audio a command is checked on, and also
// alone, the command's own segment, when whole put a wake word said on its
// own in front of it (ADR-0077). Mixed audio can score as the owner when a
// stranger speaks right after the owner's lone wake word, so when alone is
// long enough to score (MinSpeech) the less trusted of the two verdicts is
// returned. A shorter alone cannot be scored on its own, and whole decides.
// With alone empty it is Identify.
func (r *Recognizer) IdentifyParts(ctx context.Context, whole, alone speech.Audio) Check {
	c := r.Identify(ctx, whole)
	if alone.Duration() < MinSpeech || c.Who == Failed {
		return c
	}
	if a := r.Identify(ctx, alone); rank[a.Who] < rank[c.Who] {
		return a
	}
	return r.remember(c)
}

// Adapt folds the owner utterance c into the profile, when Identify found it
// confident enough, speaker.adapt is on and the profile is still the one it
// was scored against, and reports whether it did. The caller calls it only
// for an accepted turn: the wake word verified, the speech transcribed and
// acted on, so audio that never became a command does not move the profile.
func (r *Recognizer) Adapt(c Check) bool {
	if !c.adapt || c.Who != Owner || c.Voice.Empty() {
		return false
	}
	r.mu.Lock()
	p := r.prof
	if p == nil || c.epoch != r.epoch || !r.settingsLocked().Adapt {
		r.mu.Unlock()
		return false
	}
	np := *p
	np.Adapted = slices.Clone(p.Adapted)
	np.adapt(c.Voice.emb)
	r.prof = &np
	r.gen++
	gen := r.gen
	r.mu.Unlock()
	r.save(&np, gen)
	return true
}

// save writes the adapted profile p of generation gen, unless the profile
// changed meanwhile (forgotten, enrolled again, or adapted further): a
// stale save is dropped, so it can never bring back a forgotten voice.
func (r *Recognizer) save(p *Profile, gen uint64) {
	if r.beforeSave != nil {
		r.beforeSave()
	}
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.mu.Lock()
	stale := r.gen != gen
	r.mu.Unlock()
	if stale {
		return
	}
	if err := SaveProfile(r.Path, p); err != nil && r.Logf != nil {
		r.Logf("voice: could not save the adapted profile: %v", err)
	}
}

func (r *Recognizer) remember(c Check) Check {
	r.mu.Lock()
	r.last, r.lastAt = c, r.now()
	r.mu.Unlock()
	return c
}

// Last returns the last check and when it was made (zero if none).
func (r *Recognizer) Last() (Check, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.last
	c.Voice = Voice{}
	return c, r.lastAt
}

// AllowGuest lets the voice v in as a guest for speaker.guest_minutes, kept
// in memory only, and returns until when. The caller must have had a
// physical click from the owner: this is never done on a spoken yes.
func (r *Recognizer) AllowGuest(v Voice) (time.Time, error) {
	if normalized(v.emb) == nil {
		return time.Time{}, errors.New("no voice to allow")
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(now)
	until := now.Add(r.settingsLocked().GuestFor)
	r.guests = append(r.guests, guest{emb: slices.Clone(v.emb), until: until})
	return until, nil
}

// Guests returns when each allowed guest's access ends, soonest first.
func (r *Recognizer) Guests() []time.Time {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(now)
	out := make([]time.Time, len(r.guests))
	for i, g := range r.guests {
		out[i] = g.until
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

// EndGuests ends every guest's access at once and says how many there were.
func (r *Recognizer) EndGuests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.guests)
	r.guests = nil
	return n
}

func (r *Recognizer) pruneLocked(now time.Time) {
	r.guests = slices.DeleteFunc(r.guests, func(g guest) bool { return !now.Before(g.until) })
}

// Status is a summary for status.get and the settings page. It holds no
// embedding.
type Status struct {
	Enrolled bool      `json:"enrolled"`
	Model    string    `json:"model,omitempty"`
	Readings int       `json:"readings,omitempty"`
	At       time.Time `json:"enrolled_at,omitzero"`
	// Adapted is how many utterances adaptation has folded in.
	Adapted int `json:"adapted,omitempty"`
	// Mismatch names the model of a profile that is not used because it
	// was made with another model.
	Mismatch string `json:"mismatch,omitempty"`
	// Problem says why voices cannot be checked now (the model is
	// missing, the profile cannot be used); recognition then fails closed,
	// treating every voice long enough to check as unknown.
	Problem string `json:"problem,omitempty"`
	// Mode is the mode in effect (off without a profile).
	Mode Mode `json:"mode"`
	// Guests are when each allowed guest's access ends.
	Guests []time.Time `json:"guests"`
	// Last is the last voice checked, its score and when.
	Last      Who       `json:"last,omitempty"`
	LastScore float64   `json:"last_score,omitempty"`
	LastAt    time.Time `json:"last_at,omitzero"`
}

// Status reports the recognizer's state.
func (r *Recognizer) Status() Status {
	guests := r.Guests()
	mode := r.Mode()
	var problem string
	if r.Ready != nil {
		if err := r.Ready(); err != nil {
			problem = err.Error()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.broken != "" {
		problem = r.broken
	}
	st := Status{Mode: mode, Guests: guests, Mismatch: r.mismatch, Problem: problem, Last: r.last.Who, LastScore: r.last.Score, LastAt: r.lastAt}
	if p := r.prof; p != nil {
		st.Enrolled, st.Model, st.Readings, st.At, st.Adapted = true, p.Model, p.Count, p.Enrolled, p.AdaptCount
	}
	return st
}
