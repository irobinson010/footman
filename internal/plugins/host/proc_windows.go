//go:build windows

package host

import "os/exec"

func ownGroup(*exec.Cmd) {}

// terminate and kill both end the process: Windows has no gentler signal for
// a console-less child.
func terminate(cmd *exec.Cmd) { _ = cmd.Process.Kill() }

func kill(cmd *exec.Cmd) { _ = cmd.Process.Kill() }
