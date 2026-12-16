//go:build unix

package install

import (
	"os/exec"
	"syscall"
)

// ownGroup puts git in a process group of its own and makes cancelling it
// kill the whole group: git fetch runs helpers (git-remote-https, git
// index-pack) that would otherwise go on writing after git is stopped.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// killGroup kills what is left of the command's process group. An error
// (ESRCH: nothing is left) is ignored.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil && cmd.Process.Pid > 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
