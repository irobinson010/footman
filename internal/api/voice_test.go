package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	platformfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speaker"
	speechfake "github.com/irobinson010/footman/internal/speech/fake"
)

// voiceFixture is a daemon-like setup with the microphone running on fakes
// and speaker recognition, for the voice.* methods.
type voiceFixture struct {
	*fixture
	rec  *speaker.Recognizer
	file *ConfigFile
}

func newVoiceFixture(t *testing.T, runMic bool) *voiceFixture {
	t.Helper()
	plat, err := platformfake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	stt, _ := speechfake.NewSTT(registry.Map(nil))
	vad, _ := speechfake.NewVAD(registry.Map(nil))
	wake, _ := speechfake.NewWakeWord(registry.Map(nil))
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	file := NewConfigFile(cfgPath, cfg)
	rec := &speaker.Recognizer{Embedder: speechfake.NewSpeakerEmbedder(), Path: speaker.ProfilePath(t.TempDir()), Model: "fake",
		Live: func() speaker.Settings {
			c := file.Current()
			return speaker.Settings{Mode: speaker.Mode(c.String("speaker.mode")), Threshold: c.Float("speaker.threshold")}
		}}
	b := bus.New()
	p, err := core.New(core.Deps{Bus: b, Platform: plat, STT: stt, VAD: vad, Wake: wake, Speaker: rec}, core.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	if runMic {
		plat.Audio().(*platformfake.Audio).Live()
		go func() { defer close(done); _ = p.Run(ctx) }()
		deadline := time.Now().Add(5 * time.Second)
		for p.Mic().State != core.MicOn {
			if time.Now().After(deadline) {
				t.Fatal("the microphone never came on")
			}
			time.Sleep(time.Millisecond)
		}
	} else {
		close(done)
	}
	s := NewServer()
	Register(s, Deps{Pipeline: p, Bus: b, Config: file, Voice: rec, Now: time.Now})
	a, bconn := net.Pipe()
	s.ServeConn(a)
	c := NewClient(bconn)
	t.Cleanup(func() {
		_ = c.Close()
		s.Close()
		cancel()
		<-done
		p.Close()
		b.Close()
	})
	return &voiceFixture{fixture: &fixture{t: t, c: c, pipeline: p, platform: plat, cfgPath: cfgPath}, rec: rec, file: file}
}

// read queues one reading of d in the voice at level.
func (f *voiceFixture) read(level float32, d time.Duration) {
	const size = 320
	n := audio.Speech.Samples(d) / size
	frames := make([]audio.Frame, 0, n+1)
	for i := range n + 1 {
		s := make([]float32, size)
		if i < n {
			for j := range s {
				s[j] = level
			}
		}
		frames = append(frames, audio.Frame{Format: audio.Speech, Samples: s})
	}
	f.platform.Audio().(*platformfake.Audio).QueueCapture(frames...)
}

// Enrollment over the API: the sentences, a short reading refused, six
// readings kept, the profile saved and speaker.mode set from off to limit.
// Forget removes it.
func TestVoiceEnrollOverTheAPI(t *testing.T) {
	f := newVoiceFixture(t, true)
	var st VoiceStatus
	f.mustCall("voice.status", nil, &st)
	if !st.Available || st.Enrolled || st.Mode != speaker.ModeOff || st.Setting != "off" || st.Guests == nil {
		t.Fatalf("status before = %+v", st)
	}
	var start EnrollStartResult
	f.mustCall("voice.enroll.start", nil, &start)
	if start.Session == "" || start.Needed != len(speaker.Sentences) || len(start.Sentences) != start.Needed {
		t.Fatalf("start = %+v", start)
	}
	if err := f.call("voice.enroll.start", nil, nil); code(err) != CodeBusy {
		t.Errorf("second start = %v", err)
	}
	f.read(0.3, 500*time.Millisecond)
	var step EnrollStep
	f.mustCall("voice.enroll.next", EnrollParams{Session: start.Session}, &step)
	if !step.Heard || step.Accepted || step.Problem == "" || step.Next != 0 {
		t.Errorf("short reading = %+v", step)
	}
	for i := range start.Needed {
		f.read(0.3, 2*time.Second)
		f.mustCall("voice.enroll.next", EnrollParams{Session: start.Session}, &step)
		if !step.Accepted || step.Count != i+1 || step.Done != (i+1 == start.Needed) {
			t.Fatalf("reading %d = %+v", i, step)
		}
	}
	var fin EnrollFinishResult
	f.mustCall("voice.enroll.finish", EnrollParams{Session: start.Session}, &fin)
	if !fin.ModeSet || !fin.Status.Enrolled || fin.Status.Readings != start.Needed || fin.Status.Mode != speaker.ModeLimit {
		t.Errorf("finish = %+v", fin)
	}
	if got := f.file.Current().String("speaker.mode"); got != "limit" {
		t.Errorf("speaker.mode = %q after enrolling", got)
	}
	if err := f.call("voice.enroll.next", EnrollParams{Session: start.Session}, nil); code(err) != CodeNotFound {
		t.Errorf("next after finish = %v", err)
	}
	// The pipeline has the microphone back.
	if _, stop, err := f.pipeline.TapSegments(); err != nil {
		t.Errorf("tap after finish = %v", err)
	} else {
		stop()
	}
	var forgot map[string]bool
	f.mustCall("voice.forget", nil, &forgot)
	if !forgot["forgotten"] || f.rec.Enrolled() {
		t.Errorf("forget = %v, enrolled %v", forgot, f.rec.Enrolled())
	}
	if _, err := os.Stat(f.rec.Path); !os.IsNotExist(err) {
		t.Errorf("profile still on disk: %v", err)
	}
}

// Without the microphone listening, enrollment says so; cancelling ends it;
// silence is reported as not heard.
func TestVoiceEnrollNeedsTheMicrophone(t *testing.T) {
	f := newVoiceFixture(t, false)
	if err := f.call("voice.enroll.start", nil, nil); code(err) != CodeUnavailable {
		t.Errorf("start without a microphone = %v", err)
	}
	f = newVoiceFixture(t, true)
	var start EnrollStartResult
	f.mustCall("voice.enroll.start", nil, &start)
	var step EnrollStep
	f.mustCall("voice.enroll.next", EnrollParams{Session: start.Session, WaitMS: 20}, &step)
	if step.Heard || step.Done {
		t.Errorf("silence = %+v", step)
	}
	if err := f.call("voice.enroll.finish", EnrollParams{Session: start.Session}, nil); code(err) != CodeInvalidParams {
		t.Errorf("finish with no readings = %v", err)
	}
	f.mustCall("voice.enroll.start", nil, &start)
	f.mustCall("voice.enroll.cancel", EnrollParams{Session: start.Session}, nil)
	if f.rec.Enrolled() {
		t.Error("a cancelled enrollment left a profile")
	}
	var ended map[string]int
	f.mustCall("voice.guests.end", nil, &ended)
	if ended["ended"] != 0 {
		t.Errorf("guests.end = %v", ended)
	}
}

// Without a recognizer the methods say it is not available.
func TestVoiceUnavailable(t *testing.T) {
	f := newFixture(t)
	var st VoiceStatus
	f.mustCall("voice.status", nil, &st)
	if st.Available || st.Enrolled {
		t.Errorf("status = %+v", st)
	}
	if err := f.call("voice.enroll.start", nil, nil); code(err) != CodeUnavailable {
		t.Errorf("start = %v", err)
	}
	var s StatusResult
	f.mustCall("status.get", nil, &s)
	if s.Voice != nil {
		t.Errorf("status.get voice = %+v", s.Voice)
	}
}
