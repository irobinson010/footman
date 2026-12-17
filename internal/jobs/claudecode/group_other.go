//go:build !unix

package claudecode

import "os/exec"

// ownGroup does nothing here: cancelling kills claude itself.
func ownGroup(*exec.Cmd) {}
