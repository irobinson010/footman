//go:build unix

package main

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// pidAlive reports whether pid runs. A session file can outlive its process
// (a crash, a killed terminal), and the pid can then be reused by something
// else, so where /proc exists the process's start time is also compared
// with the one Claude Code recorded.
func pidAlive(pid int, procStart string) bool {
	if pid <= 0 {
		return false
	}
	// Signal 0 checks the process exists without sending anything. EPERM
	// means it exists but belongs to someone else.
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if procStart == "" {
		return true
	}
	got, ok := procStartTime(pid)
	if !ok {
		return true // no /proc (macOS): the signal check is all there is
	}
	return got == procStart
}

// procStartTime is field 22 of /proc/<pid>/stat: the start time in clock
// ticks since boot.
func procStartTime(pid int) (string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	s := string(b)
	// The program name (field 2) is in parentheses and may hold spaces.
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3, so field 22 is f[19].
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}
