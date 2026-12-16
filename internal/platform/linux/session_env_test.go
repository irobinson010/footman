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

// Under test the session guard keeps the real session out of reach: missing
// session variables are not looked up.
func TestAdoptSessionEnvDoesNothingUnderTest(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_CURRENT_DESKTOP", "")
	called := false
	old := managerEnv
	managerEnv = func() ([]string, error) {
		called = true
		return []string{"WAYLAND_DISPLAY=wayland-0", "XDG_CURRENT_DESKTOP=KDE"}, nil
	}
	t.Cleanup(func() { managerEnv = old })
	adoptSessionEnv()
	if called || os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_CURRENT_DESKTOP") != "" {
		t.Errorf("looked up the session under test (called %v, WAYLAND_DISPLAY %q, XDG_CURRENT_DESKTOP %q)",
			called, os.Getenv("WAYLAND_DISPLAY"), os.Getenv("XDG_CURRENT_DESKTOP"))
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLateSessionVarsTakesOnlyWhatIsMissing(t *testing.T) {
	manager := []string{
		"HOME=/home/sam", "WAYLAND_DISPLAY=wayland-1", "DISPLAY=:0", "XDG_CURRENT_DESKTOP=KDE",
		"SSH_AUTH_SOCK=/run/user/1000/ssh", "XDG_SESSION_TYPE=", "PATH=/usr/bin",
	}
	got := lateSessionVars(manager, env(map[string]string{"SSH_AUTH_SOCK": "/mine", "HOME": "/home/sam"}))
	want := [][2]string{{"WAYLAND_DISPLAY", "wayland-1"}, {"DISPLAY", ":0"}, {"XDG_CURRENT_DESKTOP", "KDE"}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	if got := lateSessionVars(nil, env(nil)); len(got) != 0 {
		t.Errorf("no manager environment: got %v", got)
	}
}

func TestSessionComplete(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{}, false},
		{map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, false}, // the desktop not imported yet
		{map[string]string{"XDG_CURRENT_DESKTOP": "KDE", "WAYLAND_DISPLAY": "wayland-0"}, true},
		{map[string]string{"XDG_CURRENT_DESKTOP": "KDE", "DISPLAY": ":0"}, false}, // Wayland unless it says X11
		{map[string]string{"XDG_CURRENT_DESKTOP": "XFCE", "XDG_SESSION_TYPE": "x11", "DISPLAY": ":0"}, true},
	} {
		if got := sessionComplete(env(c.env)); got != c.want {
			t.Errorf("sessionComplete(%v) = %v, want %v", c.env, got, c.want)
		}
	}
}

func TestSessionImported(t *testing.T) {
	if sessionImported([]string{"HOME=/h", "PATH=/usr/bin", "XDG_CURRENT_DESKTOP="}) {
		t.Error("an empty value counted as imported")
	}
	if !sessionImported([]string{"XDG_CURRENT_DESKTOP=GNOME"}) || !sessionImported([]string{"WAYLAND_DISPLAY=wayland-0"}) {
		t.Error("an imported session not seen")
	}
}
