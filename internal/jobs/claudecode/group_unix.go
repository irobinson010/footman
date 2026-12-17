//go:build unix

package claudecode

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the command in a process group of its own and makes
// cancelling it kill the whole group, so what claude started goes too.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
