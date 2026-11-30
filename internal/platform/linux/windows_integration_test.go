//go:build linux && integration

package linux

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// TestRealWindowControl is the owner's check of ADR-0064 on a real Plasma 6
// session. Run it from Konsole:
//
//	go test -tags integration -run TestRealWindowControl -v ./internal/platform/linux
//
// It shows the desktop you are on again, minimizes this window and restores
// it, and cycles to the next window and back. It never closes a window and
// logs no window titles.
func TestRealWindowControl(t *testing.T) {
	w := realPlatform(t).Windows()
	wc, ok := w.(platform.WindowControl)
	if !ok {
		t.Fatal("not a platform.WindowControl")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	d, err := wc.Desktops(ctx)
	if err != nil || d.Count < 1 || d.Current < 1 || d.Current > d.Count {
		t.Fatalf("Desktops = %+v, %v", d, err)
	}
	t.Logf("desktops: %d, on %d", d.Count, d.Current)
	if err := wc.GoToDesktop(ctx, d.Current); err != nil {
		t.Errorf("GoToDesktop(current): %v", err)
	}
	if err := wc.GoToDesktop(ctx, d.Count+1); !errors.Is(err, platform.ErrRange) {
		t.Errorf("GoToDesktop(past the end) = %v, want ErrRange", err)
	}

	a, err := w.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := wc.Do(ctx, a.ID, platform.WindowMinimize); err != nil {
		t.Errorf("minimize: %v", err)
	}
	time.Sleep(time.Second)
	if err := wc.Do(ctx, a.ID, platform.WindowRestore); err != nil {
		t.Errorf("restore: %v", err)
	}
	if err := w.Focus(ctx, a.ID); err != nil {
		t.Errorf("focus back: %v", err)
	}
	time.Sleep(500 * time.Millisecond)

	if err := wc.Cycle(ctx, true); err != nil {
		t.Logf("cycle next: %v (fine with a single window)", err)
		return
	}
	time.Sleep(time.Second)
	if err := wc.Cycle(ctx, false); err != nil {
		t.Errorf("cycle previous: %v", err)
	}
	if err := w.Focus(ctx, a.ID); err != nil {
		t.Errorf("focus back: %v", err)
	}
}
