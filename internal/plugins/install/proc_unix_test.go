//go:build unix

package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A fetch over the cap is stopped with everything git started: a helper
// that goes on writing (as git index-pack does) and holds git's output open
// neither keeps the install waiting nor fills the disk after it.
func TestGitCappedStopsGitsHelpers(t *testing.T) {
	bin := t.TempDir()
	// The helper writes 64 KiB every 20 ms, in the background, with git's
	// output still open; git waits for it.
	script := "#!/bin/sh\n(i=0; while :; do i=$((i+1)); head -c 65536 /dev/zero > part.$i; sleep 0.02; done) &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ins := &Installer{SearchPath: bin}
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		_, err := ins.gitCapped(context.Background(), t.TempDir(), dir, 256<<10, "fetch")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errTooBig) {
			t.Fatalf("err = %v, want errTooBig", err)
		}
	case <-time.After(gitWaitDelay + 5*time.Second):
		t.Fatal("gitCapped did not return: git's helper kept it waiting")
	}
	before := dirSize(dir)
	time.Sleep(200 * time.Millisecond)
	if after := dirSize(dir); after != before {
		t.Errorf("the helper went on writing after git was stopped: %d bytes, then %d", before, after)
	}
}
