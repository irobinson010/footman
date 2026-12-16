//go:build linux

package linux

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A service started at login can start before the desktop has put
// WAYLAND_DISPLAY in the user manager's environment (KDE imports it a moment
// after graphical-session.target), so the daemon's own environment lacks it
// for the whole run. Typing still works (it goes through the portal), but
// pasting needs the compositor socket, so long dictation failed with "no
// Wayland session". When the variable is missing, it is looked up again when
// the screen is first needed: from the user manager's environment, else the
// one wayland-N socket in XDG_RUNTIME_DIR. The value found is set in the
// process environment, so wl-paste and the other helpers get it too.

var (
	displayMu      sync.Mutex
	displayChecked time.Time
)

// displayRecheck is how often a missing display is looked up again.
const displayRecheck = 5 * time.Second

// managerEnv returns the user service manager's environment. A variable so
// tests can replace it.
var managerEnv = func() ([]string, error) {
	conn, err := connectSessionBus()
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	v, err := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		GetProperty("org.freedesktop.systemd1.Manager.Environment")
	if err != nil {
		return nil, err
	}
	env, _ := v.Value().([]string)
	return env, nil
}

// adoptLateDisplay sets WAYLAND_DISPLAY from the session when it is missing
// from the process environment. It does nothing under test (the session
// guard, ADR-0031) and looks again at most every displayRecheck.
func adoptLateDisplay() {
	if os.Getenv("WAYLAND_DISPLAY") != "" || guarding() {
		return
	}
	displayMu.Lock()
	defer displayMu.Unlock()
	if os.Getenv("WAYLAND_DISPLAY") != "" || time.Since(displayChecked) < displayRecheck {
		return
	}
	displayChecked = time.Now()
	env, err := managerEnv()
	if err != nil {
		env = nil
	}
	d, from := discoverDisplay(env, os.Getenv("XDG_RUNTIME_DIR"))
	if d == "" {
		return
	}
	if err := os.Setenv("WAYLAND_DISPLAY", d); err != nil {
		return
	}
	log.Printf("wayland: WAYLAND_DISPLAY was not set when footman started; using %q from %s", d, from)
}

// discoverDisplay picks the Wayland display name: WAYLAND_DISPLAY from the
// user manager's environment env, else the only wayland-N socket in
// runtimeDir. It returns "" when neither gives exactly one answer.
func discoverDisplay(env []string, runtimeDir string) (display, from string) {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "WAYLAND_DISPLAY="); ok && v != "" {
			return v, "the user service manager"
		}
	}
	if runtimeDir == "" {
		return "", ""
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return "", ""
	}
	var found []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "wayland-") || strings.HasSuffix(name, ".lock") {
			continue
		}
		fi, err := os.Stat(filepath.Join(runtimeDir, name))
		if err != nil || fi.Mode()&os.ModeSocket == 0 {
			continue
		}
		found = append(found, name)
	}
	if len(found) != 1 {
		return "", "" // none, or more than one session: do not guess
	}
	return found[0], "the socket in " + runtimeDir
}
