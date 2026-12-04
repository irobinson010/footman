package api

import "testing"

// `footman listen on` (system.set_listening wake: true) turns the microphone
// back on after a stop, so the owner needs no key to get it back (ADR-0072).
func TestSetListeningOnUnmutesAfterStop(t *testing.T) {
	f := newFixture(t)
	f.pipeline.Stop()
	if !f.pipeline.Muted() {
		t.Fatal("not muted after a stop")
	}
	// Off and quiet mode leave it muted; on turns it back on.
	off, quiet, on := false, true, true
	f.mustCall("system.set_listening", ListeningParams{Wake: &off}, &ListeningResult{})
	f.mustCall("system.set_listening", ListeningParams{Quiet: &quiet}, &ListeningResult{})
	if !f.pipeline.Muted() {
		t.Error("listen off or quiet mode unmuted the microphone")
	}
	f.mustCall("system.set_listening", ListeningParams{Wake: &on}, &ListeningResult{})
	if f.pipeline.Muted() {
		t.Error("still muted after listen on")
	}
}
