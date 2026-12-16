//go:build linux

package linux

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// listen makes a real Unix socket named name in dir.
func listen(t *testing.T, dir, name string) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

// shortDir is a temp dir with a path short enough for a Unix socket.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func TestDiscoverDisplayPrefersTheManagerEnvironment(t *testing.T) {
	dir := shortDir(t)
	listen(t, dir, "wayland-0")
	d, from := discoverDisplay([]string{"HOME=/home/sam", "WAYLAND_DISPLAY=wayland-1"}, dir)
	if d != "wayland-1" || from != "the user service manager" {
		t.Errorf("got %q from %q", d, from)
	}
}

func TestDiscoverDisplayFallsBackToTheOnlySocket(t *testing.T) {
	dir := shortDir(t)
	listen(t, dir, "wayland-0")
	if err := os.WriteFile(filepath.Join(dir, "wayland-0.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wayland-9"), nil, 0o600); err != nil { // not a socket
		t.Fatal(err)
	}
	if d, _ := discoverDisplay([]string{"WAYLAND_DISPLAY="}, dir); d != "wayland-0" {
		t.Errorf("got %q", d)
	}
}

func TestDiscoverDisplayDoesNotGuess(t *testing.T) {
	dir := shortDir(t)
	if d, _ := discoverDisplay(nil, dir); d != "" {
		t.Errorf("no socket: got %q", d)
	}
	listen(t, dir, "wayland-0")
	listen(t, dir, "wayland-1")
	if d, _ := discoverDisplay(nil, dir); d != "" {
		t.Errorf("two sockets: got %q", d)
	}
	if d, _ := discoverDisplay(nil, ""); d != "" {
		t.Errorf("no runtime dir: got %q", d)
	}
}

// Under test the session guard keeps the real session out of reach: a
// missing WAYLAND_DISPLAY is not looked up.
func TestAdoptLateDisplayDoesNothingUnderTest(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	called := false
	old := managerEnv
	managerEnv = func() ([]string, error) { called = true; return []string{"WAYLAND_DISPLAY=wayland-0"}, nil }
	t.Cleanup(func() { managerEnv = old })
	adoptLateDisplay()
	if called || os.Getenv("WAYLAND_DISPLAY") != "" {
		t.Errorf("looked up the display under test (called %v, now %q)", called, os.Getenv("WAYLAND_DISPLAY"))
	}
}
