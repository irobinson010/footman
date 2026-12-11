package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
)

// Speaker recognition (ADR-0077): voice.status, the enrollment methods,
// voice.forget and voice.guests.end. `footman voice` and the settings page
// both use them. No method returns audio or an embedding.

// Enrollment timing.
const (
	// DefaultEnrollWait is how long voice.enroll.next waits for a reading
	// when the call does not say.
	DefaultEnrollWait = 20 * time.Second
	// maxEnrollWait caps it.
	maxEnrollWait = 60 * time.Second
	// enrollIdle is how long an enrollment waits for its next call before
	// it is cancelled, so a client that went away does not leave the
	// microphone tapped.
	enrollIdle = 90 * time.Second
)

// VoiceStatus is the result of voice.status.
type VoiceStatus struct {
	speaker.Status
	// Available is false when this Footman has no speaker recognition (no
	// model, or a build without it).
	Available bool `json:"available"`
	// Setting is speaker.mode as configured; Mode (in Status) is the mode
	// in effect, off without a profile.
	Setting   string  `json:"setting"`
	Threshold float64 `json:"threshold"`
	// Enrolling is true while an enrollment runs.
	Enrolling bool `json:"enrolling"`
}

// EnrollStartResult is the result of voice.enroll.start.
type EnrollStartResult struct {
	Session string `json:"session"`
	// Sentences are to be read one at a time, in order; Needed is how many
	// readings make an enrollment.
	Sentences []string `json:"sentences"`
	Needed    int      `json:"needed"`
}

// EnrollParams are the params of voice.enroll.next, voice.enroll.finish
// and voice.enroll.cancel.
type EnrollParams struct {
	Session string `json:"session"`
	// WaitMS is how long voice.enroll.next waits for speech (default
	// 20000, at most 60000).
	WaitMS int `json:"wait_ms,omitempty"`
}

// EnrollStep is the result of voice.enroll.next.
type EnrollStep struct {
	speaker.Reading
	// Next is the index of the sentence to read now.
	Next int `json:"next"`
	// Heard is false when no speech came in time (try the sentence again).
	Heard bool `json:"heard"`
	// Done is true once enough readings are kept: call voice.enroll.finish.
	Done bool `json:"done"`
}

// EnrollFinishResult is the result of voice.enroll.finish.
type EnrollFinishResult struct {
	Status VoiceStatus `json:"status"`
	// ModeSet is true when speaker.mode was off and was set to limit.
	ModeSet bool `json:"mode_set"`
}

// enrollment is the one enrollment that may run.
type enrollment struct {
	id   string
	en   *speaker.Enrollment
	segs <-chan speech.Segment
	stop func()
	// mu serializes next calls; idle cancels an abandoned enrollment.
	mu   sync.Mutex
	idle *time.Timer
}

func (m *methods) voice() (*speaker.Recognizer, error) {
	if m.d.Voice == nil {
		return nil, Errorf(CodeUnavailable, "speaker recognition is not available in this Footman (the speaker model is missing: footman models fetch %s)", speakerModelHint)
	}
	return m.d.Voice, nil
}

// speakerModelHint names the model to fetch in errors.
const speakerModelHint = "titanet-small-en"

func (m *methods) voiceStatus(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	if err := DecodeParams(params, &struct{}{}); err != nil {
		return nil, err
	}
	return m.voiceStatusNow(), nil
}

func (m *methods) voiceStatusNow() VoiceStatus {
	cfg := m.d.Config.Current()
	st := VoiceStatus{Setting: cfg.String("speaker.mode"), Threshold: cfg.Float("speaker.threshold")}
	if m.d.Voice == nil {
		st.Mode, st.Guests = speaker.ModeOff, []time.Time{}
		return st
	}
	st.Status, st.Available = m.d.Voice.Status(), true
	if st.Guests == nil {
		st.Guests = []time.Time{}
	}
	m.mu.Lock()
	st.Enrolling = m.enroll != nil
	m.mu.Unlock()
	return st
}

func (m *methods) voiceEnrollStart(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	if err := DecodeParams(params, &struct{}{}); err != nil {
		return nil, err
	}
	r, err := m.voice()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.enroll != nil {
		return nil, Errorf(CodeBusy, "a voice enrollment is already running; finish or cancel it first")
	}
	segs, stop, err := m.d.Pipeline.TapSegments()
	if err != nil {
		if errors.Is(err, core.ErrTapped) {
			return nil, Errorf(CodeBusy, "%v", err)
		}
		return nil, Errorf(CodeUnavailable, "%v", err)
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	e := &enrollment{id: hex.EncodeToString(b[:]), en: r.Enroll(), segs: segs, stop: stop}
	e.idle = time.AfterFunc(enrollIdle, func() { m.endEnroll(e) })
	m.enroll = e
	return EnrollStartResult{Session: e.id, Sentences: speaker.Sentences, Needed: len(speaker.Sentences)}, nil
}

// session returns the running enrollment called id.
func (m *methods) session(id string) (*enrollment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.enroll == nil || m.enroll.id != id || id == "" {
		return nil, Errorf(CodeNotFound, "no such voice enrollment (it may have been cancelled after %s without a call)", enrollIdle)
	}
	m.enroll.idle.Reset(enrollIdle)
	return m.enroll, nil
}

// endEnroll stops enrollment e, if it is still the one running.
func (m *methods) endEnroll(e *enrollment) {
	m.mu.Lock()
	if m.enroll == e {
		m.enroll = nil
	}
	m.mu.Unlock()
	e.idle.Stop()
	e.stop()
}

func (m *methods) voiceEnrollNext(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p EnrollParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	e, err := m.session(p.Session)
	if err != nil {
		return nil, err
	}
	wait := DefaultEnrollWait
	if p.WaitMS > 0 {
		wait = min(time.Duration(p.WaitMS)*time.Millisecond, maxEnrollWait)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	needed := len(speaker.Sentences)
	step := EnrollStep{Reading: speaker.Reading{Count: e.en.Count(), Needed: needed}}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case seg := <-e.segs:
		rd, err := e.en.Add(ctx, seg.Audio)
		if err != nil {
			return nil, err
		}
		step.Reading, step.Heard = rd, true
	case <-timer.C:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	step.Next = min(step.Count, needed-1)
	step.Done = step.Count >= needed
	return step, nil
}

func (m *methods) voiceEnrollFinish(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p EnrollParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	e, err := m.session(p.Session)
	if err != nil {
		return nil, err
	}
	m.endEnroll(e)
	if _, err := e.en.Finish(); err != nil {
		if errors.Is(err, speaker.ErrNotEnough) {
			return nil, Errorf(CodeInvalidParams, "%v: read the sentences again", err)
		}
		return nil, err
	}
	res := EnrollFinishResult{}
	// Enrolling turns recognition on: from off to limit, which only
	// tightens. A mode the owner chose is kept.
	if old := m.d.Config.Current(); old.String("speaker.mode") == string(speaker.ModeOff) {
		if cfg, err := m.d.Config.Set("speaker.mode", string(speaker.ModeLimit)); err == nil {
			permissions.PublishConfigChanges(m.d.Bus, old, cfg, core.ActorAPI, permissions.HowAuto, "voice enrolled")
			res.ModeSet = true
		}
	}
	res.Status = m.voiceStatusNow()
	return res, nil
}

func (m *methods) voiceEnrollCancel(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p EnrollParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	e, err := m.session(p.Session)
	if err != nil {
		return nil, err
	}
	m.endEnroll(e)
	return map[string]bool{"cancelled": true}, nil
}

func (m *methods) voiceForget(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	if err := DecodeParams(params, &struct{}{}); err != nil {
		return nil, err
	}
	r, err := m.voice()
	if err != nil {
		return nil, err
	}
	had, err := r.Forget()
	if err != nil {
		return nil, err
	}
	return map[string]bool{"forgotten": had}, nil
}

func (m *methods) voiceGuestsEnd(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	if err := DecodeParams(params, &struct{}{}); err != nil {
		return nil, err
	}
	return map[string]int{"ended": m.d.Pipeline.EndGuests()}, nil
}
