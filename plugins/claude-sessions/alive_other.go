//go:build !unix

package main

// pidAlive cannot check a process here; the manifest limits the plugin to
// Linux and macOS, so this only keeps the package building elsewhere.
func pidAlive(pid int, _ string) bool { return pid > 0 }
