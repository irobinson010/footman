//go:build !windows

package host

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the plugin in its own process group, so stopping it also
// stops anything it spawned (a package runner such as uvx or npx starts the
// real server as a child).
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// terminate asks the plugin's process group to exit.
func terminate(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }

// kill ends the plugin's process group.
func kill(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
