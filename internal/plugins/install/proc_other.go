//go:build !unix

package install

import "os/exec"

// ownGroup does nothing here: cancelling kills git itself (the default of
// exec.CommandContext). Process groups are a Unix feature.
func ownGroup(*exec.Cmd) {}

// killGroup does nothing here (see ownGroup).
func killGroup(*exec.Cmd) {}
