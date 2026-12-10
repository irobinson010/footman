//go:build !unix

package commands

import "os/exec"

// ownGroup does nothing here: cancelling kills the program itself (the
// default of exec.CommandContext). Process groups are a Unix feature; a
// Windows job object is a later change.
func ownGroup(*exec.Cmd) {}

// killGroup does nothing here (see ownGroup).
func killGroup(*exec.Cmd) {}
