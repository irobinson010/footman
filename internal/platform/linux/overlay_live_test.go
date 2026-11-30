//go:build linux && integration

package linux

import (
	"os"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// TestLiveOverlay draws a few numbered badges on the real desktop for five
// seconds, with the helper running in-process on the real code of
// `footman overlay-helper`.
// It is the owner's live check for #119 and ADR-0068: the badges must appear
// at the top-left of the screen area given, the mouse and keyboard must go
// through them, and nothing may take focus. It never runs in CI.
//
//	FOOTMAN_LIVE_OVERLAY=1 go test -tags integration ./internal/platform/linux -run TestLiveOverlay -v
func TestLiveOverlay(t *testing.T) {
	if os.Getenv("FOOTMAN_LIVE_OVERLAY") != "1" {
		t.Skip("set FOOTMAN_LIVE_OVERLAY=1 to draw on the real desktop")
	}
	m, err := planOverlay(platform.Rect{X: 200, Y: 200, W: 600, H: 300}, platform.Rect{}, []platform.Badge{
		{N: 1, Box: platform.Rect{X: 10, Y: 10, W: 18, H: 16}},
		{N: 2, Box: platform.Rect{X: 200, Y: 10, W: 18, H: 16}},
		{N: 12, Box: platform.Rect{X: 10, Y: 150, W: 30, H: 16}},
		{N: 99, Box: platform.Rect{X: 500, Y: 270, W: 30, H: 16}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, waylandSocket())
	if ev := h.event(t); ev.Event != "ready" {
		t.Fatalf("helper: %+v", ev)
	}
	h.send(t, m)
	if ev := h.event(t); ev.Event != "shown" {
		t.Fatalf("helper: %+v", ev)
	}
	t.Log("badges 1, 2, 12 and 99 are showing for five seconds: click through them, then check focus did not move")
	time.Sleep(5 * time.Second)
	h.send(t, overlayMsg{Op: "hide"})
	h.event(t)
}
