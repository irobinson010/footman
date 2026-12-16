//go:build linux

package linux

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// A service started at login can start before the desktop has imported its
// session variables into the user manager's environment (Plasma does it a
// moment after graphical-session.target, sometimes after footman has
// started), so the daemon's own environment lacks them for the whole run.
// Typing still works (it goes through the portal), but pasting needs the
// compositor socket, so long dictation failed with "no Wayland session";
// apps footman launches got no DISPLAY or XDG_CURRENT_DESKTOP, commands no
// SSH_AUTH_SOCK, and the hotkeys could not tell they were on KDE. While the
// session looks incomplete, the variables are looked up again when they are
// next needed (at most every sessionRecheck): from the user manager's
// environment, and for WAYLAND_DISPLAY also the one wayland-N socket in
// XDG_RUNTIME_DIR. Values found are set in the process environment, so
// wl-paste, xdg-open and the other children get them too. A variable already
// set is never replaced.

// sessionVars are the variables taken from the session when missing.
var sessionVars = []string{
	"WAYLAND_DISPLAY", "DISPLAY", "XAUTHORITY",
	"XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "XDG_SESSION_TYPE", "DESKTOP_SESSION",
	"KDE_FULL_SESSION", "KDE_SESSION_VERSION",
	"SSH_AUTH_SOCK",
}

var sessionEnv struct {
	mu      sync.Mutex
	checked time.Time
	// settled: the desktop has imported its environment (or the process
	// had it from the start), so nothing more will come.
	settled bool
}

// sessionRecheck is how often an incomplete session is looked up again.
const sessionRecheck = 5 * time.Second

// managerEnvTimeout bounds asking the user manager for its environment.
const managerEnvTimeout = 2 * time.Second

// managerEnv returns the user service manager's environment. A variable so
// tests can replace it.
var managerEnv = func() ([]string, error) {
	conn, err := connectSessionBus()
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	// Bounded: callers (pasting, launching apps) wait on this.
	ctx, cancel := context.WithTimeout(context.Background(), managerEnvTimeout)
	defer cancel()
	var v dbus.Variant
	if err := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.systemd1.Manager", "Environment").
		Store(&v); err != nil {
		return nil, err
	}
	env, _ := v.Value().([]string)
	return env, nil
}

// adoptSessionEnv sets the session variables missing from the process
// environment (see above). It does nothing under test (the session guard,
// ADR-0031), nothing once the session is complete, and looks again at most
// every sessionRecheck.
func adoptSessionEnv() {
	if guarding() {
		return
	}
	sessionEnv.mu.Lock()
	defer sessionEnv.mu.Unlock()
	if sessionEnv.settled {
		return
	}
	if sessionComplete(os.Getenv) {
		sessionEnv.settled = true
		return
	}
	if time.Since(sessionEnv.checked) < sessionRecheck {
		return
	}
	sessionEnv.checked = time.Now()
	env, err := managerEnv()
	if err != nil {
		env = nil
	}
	var names []string
	for _, kv := range lateSessionVars(env, os.Getenv) {
		if err := os.Setenv(kv[0], kv[1]); err == nil {
			names = append(names, kv[0])
		}
	}
	from := "the user service manager"
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		if d, where := discoverDisplay(nil, os.Getenv("XDG_RUNTIME_DIR")); d != "" {
			if err := os.Setenv("WAYLAND_DISPLAY", d); err == nil {
				names = append(names, "WAYLAND_DISPLAY")
				if len(names) == 1 {
					from = where
				} else {
					from += " and " + where
				}
			}
		}
	}
	if len(names) > 0 {
		line := "session: " + strings.Join(names, ", ") + " not set when footman started; now taken from " + from
		if d := os.Getenv("WAYLAND_DISPLAY"); d != "" {
			line += " (WAYLAND_DISPLAY=" + d + ")"
		}
		log.Print(line)
	}
	sessionEnv.settled = sessionImported(env)
}

// sessionComplete reports whether the process has the variables every
// graphical session imports: the desktop's name and its display (the Wayland
// one, unless the session says it is X11).
func sessionComplete(getenv func(string) string) bool {
	if getenv("XDG_CURRENT_DESKTOP") == "" {
		return false
	}
	if getenv("XDG_SESSION_TYPE") == "x11" {
		return getenv("DISPLAY") != ""
	}
	return getenv("WAYLAND_DISPLAY") != ""
}

// sessionImported reports whether the user manager's environment env shows
// the desktop has imported its variables, after which no more will come.
func sessionImported(env []string) bool {
	for _, kv := range env {
		for _, name := range []string{"XDG_CURRENT_DESKTOP=", "WAYLAND_DISPLAY="} {
			if v, ok := strings.CutPrefix(kv, name); ok && v != "" {
				return true
			}
		}
	}
	return false
}

// lateSessionVars returns, as name and value pairs in sessionVars order, the
// session variables the user manager's environment env has and getenv lacks.
func lateSessionVars(env []string, getenv func(string) string) [][2]string {
	have := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && v != "" {
			have[k] = v
		}
	}
	var out [][2]string
	for _, name := range sessionVars {
		if v, ok := have[name]; ok && getenv(name) == "" {
			out = append(out, [2]string{name, v})
		}
	}
	return out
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
