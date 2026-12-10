package host_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// approveAll stands in for a matching install record (ADR-0058).
func approveAll(c *host.Config) {
	c.Approve = func(string, string, []byte) error { return nil }
}

func TestBackgroundPluginStartsAtLoadAndIsNotStoppedWhenIdle(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "idle_timeout = \"100ms\"\nbackground = true\n")
	h := r.host([]string{"fx"}, approveAll)
	r.load(h)
	eventually(t, "the background start", func() bool { return running(h, "fx") })
	// Well past the idle timeout it is still the same process.
	res, err := run(t, h, "fx__pid", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	again, err := run(t, h, "fx__pid", `{}`)
	if err != nil || again.Text != res.Text {
		t.Fatalf("pid %q then %q (%v): the background plugin was stopped", res.Text, again.Text, err)
	}
	if strings.Contains(r.journal(), "stopping after") {
		t.Errorf("a background plugin was stopped for being idle:\n%s", r.journal())
	}
	if !strings.Contains(r.journal(), "plugin fx runs in the background") {
		t.Errorf("journal lacks the background line:\n%s", r.journal())
	}
	if n := starts(t, log); n != 2 { // listing, background start
		t.Errorf("starts = %d, want 2", n)
	}
}

func TestBackgroundPluginRestartsAfterACrash(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "background = true\n")
	h := r.host([]string{"fx"}, approveAll)
	r.load(h)
	eventually(t, "the background start", func() bool { return running(h, "fx") })
	first, err := run(t, h, "fx__pid", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, h, "fx__crash", `{}`); err == nil {
		t.Fatal("the crash call did not fail")
	}
	var now string
	eventually(t, "the restart", func() bool {
		res, err := run(t, h, "fx__pid", `{}`)
		if err != nil {
			return false
		}
		now = res.Text
		return now != first.Text
	})
	if !running(h, "fx") {
		t.Error("not running after the restart")
	}
}

func TestBackgroundPluginSwitchedOffStaysOffUntilReenabled(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "background = true\n")
	h := r.host([]string{"fx"}, func(c *host.Config) {
		approveAll(c)
		c.MaxCrashes = 2
	})
	r.load(h)
	for i := range 2 {
		eventually(t, "a running plugin", func() bool { return running(h, "fx") })
		if _, err := run(t, h, "fx__crash", `{}`); err == nil {
			t.Fatalf("crash %d did not fail", i+1)
		}
	}
	eventually(t, "the switch-off", func() bool { return h.Status()[0].Disabled })
	time.Sleep(400 * time.Millisecond) // two of the rig's BackoffMax
	if running(h, "fx") {
		t.Fatal("a plugin switched off for crashing was started again")
	}
	if _, err := run(t, h, "fx__echo", `{"text":"x"}`); !errors.Is(err, host.ErrDisabled) {
		t.Fatalf("call while switched off: %v", err)
	}
	if err := h.Reenable("fx"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the start after Reenable", func() bool { return running(h, "fx") })
}

func TestUnapprovedBackgroundPluginWaitsForAFirstCall(t *testing.T) {
	r := newRig(t)
	log := filepath.Join(t.TempDir(), "starts")
	r.plugin("fx", []string{"-log", log}, "background = true\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	time.Sleep(200 * time.Millisecond)
	if running(h, "fx") {
		t.Fatal("an unapproved background plugin was started without a call")
	}
	if n := starts(t, log); n != 1 { // listing only
		t.Errorf("starts = %d, want 1", n)
	}
	if !strings.Contains(r.journal(), "not approved, so it starts on its first call") {
		t.Errorf("journal lacks the reason:\n%s", r.journal())
	}
}

func TestBackgroundStopsOnClose(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "background = true\n")
	h := r.host([]string{"fx"}, approveAll)
	r.load(h)
	eventually(t, "the background start", func() bool { return running(h, "fx") })
	done := make(chan struct{})
	go func() { _ = h.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return with a background plugin running")
	}
	if running(h, "fx") {
		t.Error("still running after Close")
	}
}

func TestManifestBackgroundKey(t *testing.T) {
	m, err := manifest.Parse([]byte("[plugin]\nid = \"x\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\nbackground = true\n"))
	if err != nil || !m.Run.Background {
		t.Fatalf("background = true: %+v, %v", m.Run, err)
	}
}
