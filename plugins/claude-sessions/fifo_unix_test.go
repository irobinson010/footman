//go:build unix

package main

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestNeverOpensKeyFilesOrTheSocket puts FIFOs where the key file and the
// socket are: opening either would block, so the test would time out.
func TestNeverOpensKeyFilesOrTheSocket(t *testing.T) {
	dir := copyFixture(t)
	key := filepath.Join(dir, "sessions", "1003.deadbeef.key")
	sock := filepath.Join(dir, "sock")
	for _, p := range []string{key, sock} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Skipf("no FIFOs here: %v", err)
		}
	}
	editSession(t, dir, 1003, func(m map[string]any) { m["messagingSocketPath"] = sock })
	done := make(chan struct{})
	go func() {
		defer close(done)
		a := testApp(t, dir)
		_ = a.list()
		_ = a.status("demo")
		w := newWatcher(a.st, defaultAlerts())
		w.look(testNow)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("blocked: a key file or the socket was opened")
	}
}
