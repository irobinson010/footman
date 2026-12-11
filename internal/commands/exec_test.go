//go:build unix

package commands_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/commands"
)

// These tests run harmless programs from PATH (echo, sleep, sh, env, yes,
// head) in a temporary folder, to prove the timeout, the process-group kill,
// the output cap and the scrubbed environment on a real exec.

func need(t *testing.T, progs ...string) {
	t.Helper()
	for _, p := range progs {
		if _, err := exec.LookPath(p); err != nil {
			t.Skipf("%s is not installed", p)
		}
	}
}

func req(t *testing.T, c commands.Command) commands.Request {
	return commands.Request{Command: c, Dir: t.TempDir(), Env: []string{"PATH=" + os.Getenv("PATH")}}
}

func TestExecRunsWithoutAShell(t *testing.T) {
	need(t, "echo")
	r := req(t, commands.Command{Argv: []string{"echo", "a; echo b", "$HOME", "|", "x"}})
	res, err := commands.Exec{}.Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Output != "a; echo b $HOME | x\n" {
		t.Errorf("got exit %d, output %q: the arguments must reach echo literally", res.ExitCode, res.Output)
	}
}

func TestExecExitCodeAndNotFound(t *testing.T) {
	need(t, "sh")
	res, err := commands.Exec{}.Run(context.Background(), req(t, commands.Command{Shell: "echo oops >&2; exit 3"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Output != "oops\n" {
		t.Errorf("exit %d, output %q", res.ExitCode, res.Output)
	}
	_, err = commands.Exec{}.Run(context.Background(), req(t, commands.Command{Argv: []string{"footman-no-such-program-xyz"}}))
	if !errors.Is(err, commands.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestExecNoStdin(t *testing.T) {
	need(t, "sh")
	// Reading stdin hits end of file at once instead of waiting.
	r := req(t, commands.Command{Shell: "read x; echo got:$?"})
	r.Timeout = 5 * time.Second
	res, err := commands.Exec{}.Run(context.Background(), r)
	if err != nil || res.TimedOut || !strings.HasPrefix(res.Output, "got:1") {
		t.Errorf("res %+v, err %v: stdin must be empty", res, err)
	}
}

func TestExecWorkingDirAndScrubbedEnv(t *testing.T) {
	need(t, "env", "pwd")
	dir := t.TempDir()
	env := commands.ScrubEnv([]string{"PATH=" + os.Getenv("PATH"), "FOOTMAN_SECRET=x", "ANTHROPIC_API_KEY=sk-test", "KEEP_ME=1"})
	res, err := commands.Exec{}.Run(context.Background(), commands.Request{Command: commands.Command{Argv: []string{"env"}}, Dir: dir, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "FOOTMAN_") || strings.Contains(res.Output, "sk-test") || !strings.Contains(res.Output, "KEEP_ME=1") {
		t.Errorf("environment seen by the command:\n%s", res.Output)
	}
	res, err = commands.Exec{}.Run(context.Background(), commands.Request{Command: commands.Command{Argv: []string{"pwd"}}, Dir: dir, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.Readlink(dir)
	if want == "" {
		want = dir
	}
	if got := strings.TrimSpace(res.Output); got != dir && got != want {
		t.Errorf("pwd = %q, want %q", got, dir)
	}
}

func TestExecOutputCapKeepsTheTail(t *testing.T) {
	need(t, "sh")
	r := req(t, commands.Command{Shell: "i=0; while [ $i -lt 2000 ]; do echo line$i; i=$((i+1)); done"})
	r.MaxOutput = 200
	res, err := commands.Exec{}.Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Output) > 200 {
		t.Errorf("truncated %v, %d bytes", res.Truncated, len(res.Output))
	}
	if !strings.HasSuffix(res.Output, "line1999\n") || !strings.HasPrefix(res.Output, "line") {
		t.Errorf("the tail must be kept from a line start: %q", res.Output)
	}
}

// alive reports whether a process exists (and is not a zombie we can see).
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	f := strings.Fields(string(b))
	return len(f) < 3 || f[2] != "Z"
}

// startGroup runs a shell that starts a background sleep, prints its PID and
// waits, and returns the result once ctx or the timeout ends it.
func startGroup(t *testing.T, ctx context.Context, timeout time.Duration) (commands.Result, int) {
	t.Helper()
	need(t, "sh", "sleep")
	r := req(t, commands.Command{Shell: "sleep 60 & echo $!; wait"})
	r.Timeout = timeout
	res, err := commands.Exec{}.Run(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(res.Output))
	if err != nil {
		t.Fatalf("no PID printed: %q", res.Output)
	}
	return res, pid
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for alive(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("background child %d survived: the whole process group must be killed", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestExecTimeoutKillsTheProcessGroup(t *testing.T) {
	start := time.Now()
	res, pid := startGroup(t, context.Background(), 300*time.Millisecond)
	if !res.TimedOut || res.Stopped {
		t.Errorf("TimedOut %v, Stopped %v", res.TimedOut, res.Stopped)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
	waitGone(t, pid)
}

func TestExecStopKillsTheProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	res, pid := startGroup(t, ctx, time.Minute)
	if !res.Stopped || res.TimedOut {
		t.Errorf("Stopped %v, TimedOut %v", res.Stopped, res.TimedOut)
	}
	waitGone(t, pid)
}

func TestExecCleanExitKillsTheProcessGroup(t *testing.T) {
	need(t, "sh", "sleep")
	// The background sleep lets go of the output, so the shell exits 0 at
	// once and Run does not wait for it: it must still be killed.
	r := req(t, commands.Command{Shell: "sleep 60 >/dev/null 2>&1 & echo $!"})
	start := time.Now()
	res, err := commands.Exec{}.Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.TimedOut || res.Stopped {
		t.Errorf("result %+v", res)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %v: Run should not wait for the child", took)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(res.Output))
	if err != nil {
		t.Fatalf("no PID printed: %q", res.Output)
	}
	waitGone(t, pid)
}
