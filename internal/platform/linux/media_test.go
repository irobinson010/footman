//go:build linux

package linux

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

// player is a fake MPRIS player.
type player struct {
	mu     sync.Mutex
	status string
	calls  []string
}

func (p *player) Play() *dbus.Error     { return p.rec("Play") }
func (p *player) Pause() *dbus.Error    { return p.rec("Pause") }
func (p *player) Next() *dbus.Error     { return p.rec("Next") }
func (p *player) Previous() *dbus.Error { return p.rec("Previous") }
func (p *player) rec(s string) *dbus.Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, s)
	return nil
}

// got returns the recorded calls; the D-Bus handlers append from their own
// goroutines, so the test reads them under the lock.
func (p *player) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func (p *player) export(t *testing.T, c *dbus.Conn) {
	t.Helper()
	if err := c.Export(p, mprisPath, mprisPlayer); err != nil {
		t.Fatal(err)
	}
	if err := c.Export(playerProps{p}, mprisPath, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}
}

// playerProps answers Properties.Get for PlaybackStatus.
type playerProps struct{ p *player }

func (pp playerProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant(pp.p.status), nil
}

func TestMedia(t *testing.T) {
	addr := startBus(t)
	idle, playing := &player{status: "Paused"}, &player{status: "Playing"}
	idle.export(t, serve(t, addr, mprisPrefix+"a_idle"))
	playing.export(t, serve(t, addr, mprisPrefix+"b_playing"))
	p := newTestPlatform(t, addr, defaultRun)
	ctx := context.Background()

	if err := p.Media(ctx, platform.MediaPause); err != nil {
		t.Fatal(err)
	}
	if ic, pc := idle.got(), playing.got(); len(ic) != 0 || len(pc) != 1 || pc[0] != "Pause" {
		t.Errorf("idle %v, playing %v", ic, pc)
	}
	if err := p.Media(ctx, platform.MediaNext); err != nil {
		t.Fatal(err)
	}
	if pc := playing.got(); pc[len(pc)-1] != "Next" {
		t.Errorf("last call %q", pc[len(pc)-1])
	}
	if err := p.Media(ctx, "bogus"); err == nil {
		t.Error("bogus command accepted")
	}
}

func TestMediaNoPlayer(t *testing.T) {
	p := newTestPlatform(t, startBus(t), defaultRun)
	if err := p.Media(context.Background(), platform.MediaPlay); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("no player: %v", err)
	}
}
