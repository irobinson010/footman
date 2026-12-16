package core_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

// lateHotkeys is a platform whose hotkeys cannot be registered until ready,
// as when the daemon starts before the desktop's shortcut service, and whose
// registrations can be dropped, as when it restarts.
type lateHotkeys struct {
	platform.Platform
	in *lateInput
}

func (p lateHotkeys) Input() platform.Input { return p.in }

type lateInput struct {
	platform.Input
	ready atomic.Bool
	tries atomic.Int32
	mu    sync.Mutex
	drop  []context.CancelFunc
}

func (in *lateInput) Hotkeys(ctx context.Context, combos []string) (<-chan platform.HotkeyEvent, error) {
	in.tries.Add(1)
	if !in.ready.Load() {
		return nil, errors.New("the desktop's global shortcut service is not running yet")
	}
	ctx, cancel := context.WithCancel(ctx)
	in.mu.Lock()
	in.drop = append(in.drop, cancel)
	in.mu.Unlock()
	return in.Input.Hotkeys(ctx, combos)
}

// restart ends every registration, as a restarted shortcut service does.
func (in *lateInput) restart() {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, c := range in.drop {
		c()
	}
	in.drop = nil
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) logf(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *logLines) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// With Reconnect, hotkeys that cannot be registered at start are registered
// once the desktop is up, and again after its shortcut service restarts,
// instead of the whole microphone loop stopping.
func TestHotkeysRegisteredOnceTheDesktopIsUp(t *testing.T) {
	in := &lateInput{}
	var log logLines
	r := newRig(t, func(d *core.Deps, c *core.Config) {
		in.Input = d.Platform.Input()
		d.Platform = lateHotkeys{Platform: d.Platform, in: in}
		d.Wake = nil // push-to-talk only
		c.Reconnect = time.Millisecond
		c.Logf = log.logf
	})
	fake := r.plat.Input().(*pfake.Input)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.p.Run(ctx) }()

	eventually(t, "a few tries", func() bool { return in.tries.Load() >= 6 })
	if got := r.p.HotkeyErrors(); len(got) != 3 {
		t.Errorf("HotkeyErrors while waiting = %v, want all three", got)
	}
	in.ready.Store(true)
	eventually(t, "the hotkeys to register", func() bool { return fake.Press("F8", true) > 0 })
	fake.Press("F8", false)
	if !log.has("hotkeys not registered yet") || !log.has("hotkeys registered again") {
		t.Errorf("log = %q", log.all())
	}
	if errs := r.p.HotkeyErrors(); len(errs) != 0 {
		t.Errorf("HotkeyErrors after registering = %v", errs)
	}

	before := in.tries.Load()
	in.restart()
	eventually(t, "the hotkeys to register again", func() bool { return in.tries.Load() > before && fake.Press("Ctrl+F8", true) > 0 })
	if !log.has("the desktop dropped them") {
		t.Errorf("log = %q", log.all())
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want context.Canceled", err)
	}
}

// With Reconnect, a microphone stream that ends on its own (the sound server
// restarted) is opened again, and the hotkeys keep working meanwhile.
func TestMicrophoneOpenedAgainAfterTheStreamEnds(t *testing.T) {
	var log logLines
	r := newRig(t, func(_ *core.Deps, c *core.Config) {
		c.Reconnect = time.Millisecond
		c.Logf = log.logf
	})
	fa := r.plat.Audio().(*pfake.Audio)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.p.Run(ctx) }()

	// Nothing queued: each stream ends at once, so Run keeps reopening.
	eventually(t, "the microphone to be opened again", func() bool { return fa.Opened() >= 3 })
	if got := r.p.Mic(); got.State != core.MicStopped && got.State != core.MicOn {
		t.Errorf("Mic while reopening = %+v", got)
	}
	if !log.has("microphone: the microphone stream ended; opening it again") {
		t.Errorf("log = %q", log.all())
	}
	// A stream that delivers audio counts as working again.
	fa.QueueCapture(audio.Frame{Format: audio.Speech, Samples: make([]float32, 320)})
	eventually(t, "the recovery line", func() bool { return log.has("microphone: open again") })

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want context.Canceled", err)
	}
}

// A stop while the microphone is being opened again mutes it: it is not
// opened again, and it shows as muted rather than as waiting to reopen.
func TestMutedMicrophoneNotOpenedAgain(t *testing.T) {
	r := newRig(t, func(_ *core.Deps, c *core.Config) {
		c.Reconnect = time.Millisecond
	})
	fa := r.plat.Audio().(*pfake.Audio)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.p.Run(ctx) }()

	eventually(t, "the microphone to be opened again", func() bool { return fa.Opened() >= 3 })
	r.p.Stop()
	eventually(t, "the microphone to show as muted", func() bool { return r.p.Mic().State == core.MicMuted })
	opened := fa.Opened()
	time.Sleep(50 * time.Millisecond) // many reconnect waits
	if got := fa.Opened(); got != opened {
		t.Errorf("a muted microphone was opened again: %d opens, was %d", got, opened)
	}
	if got := r.p.Mic(); got.State != core.MicMuted || got.Error != "" {
		t.Errorf("Mic while muted = %+v", got)
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want context.Canceled", err)
	}
}
