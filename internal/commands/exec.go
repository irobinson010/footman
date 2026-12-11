package commands

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Defaults for Request's zero values.
const (
	DefaultTimeout   = 20 * time.Second
	DefaultMaxOutput = 16 * 1024
	// waitDelay is how long Run waits for the output pipes to close after
	// the program exits or is killed, in case something it started still
	// holds them.
	waitDelay = 2 * time.Second
)

// Request is one command to run.
type Request struct {
	Command
	// Dir is the working directory (the owner's home).
	Dir string
	// Env is the whole environment, already scrubbed (ScrubEnv). Nil means
	// an empty one.
	Env []string
	// Timeout ends the command, killing its process group (default
	// DefaultTimeout).
	Timeout time.Duration
	// MaxOutput caps the output kept; the tail is kept (default
	// DefaultMaxOutput).
	MaxOutput int
}

// Result is what a command did.
type Result struct {
	// Output is stdout and stderr together, as written, cut to its last
	// MaxOutput bytes.
	Output string
	// Truncated is true when the start of the output was dropped.
	Truncated bool
	// ExitCode is the program's exit status, or -1 when it was killed by a
	// signal or did not start.
	ExitCode int
	// TimedOut is true when it ran past the timeout and was killed.
	TimedOut bool
	// Stopped is true when it was cancelled (the break-glass stop, or the
	// turn ended) and killed.
	Stopped bool
	// Took is how long it ran.
	Took time.Duration
}

// Runner runs commands. Exec is the real one; tests use a fake.
type Runner interface {
	Run(ctx context.Context, r Request) (Result, error)
}

// ErrNotFound is returned when the program is not installed (not on PATH).
var ErrNotFound = errors.New("program not found")

// Exec runs commands as child processes: without a shell (unless
// Request.Shell), with no stdin, in their own process group, which is killed
// as a whole on timeout or when ctx ends.
type Exec struct{}

// Run implements Runner.
func (Exec) Run(ctx context.Context, r Request) (Result, error) {
	if err := r.Validate(); err != nil {
		return Result{ExitCode: -1}, err
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	max := r.MaxOutput
	if max <= 0 {
		max = DefaultMaxOutput
	}
	argv := r.Argv
	if r.Shell != "" {
		argv = []string{"/bin/sh", "-c", r.Shell}
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, argv[0], argv[1:]...)
	cmd.Dir = r.Dir
	cmd.Env = r.Env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	out := &tail{max: max}
	cmd.Stdout, cmd.Stderr = out, out // Stdin stays nil: /dev/null
	cmd.WaitDelay = waitDelay
	ownGroup(cmd)
	start := time.Now()
	err := cmd.Run()
	// Whatever happened, nothing the command started outlives it: a
	// background child that let go of the output (sleep 600 >/dev/null &)
	// is still in the group after a clean exit.
	killGroup(cmd)
	res := Result{Took: time.Since(start), ExitCode: -1}
	res.Output, res.Truncated = out.String()
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case ctx.Err() != nil:
		res.Stopped = true
		return res, nil
	case tctx.Err() != nil:
		res.TimedOut = true
		return res, nil
	case errors.Is(err, exec.ErrNotFound):
		return res, fmt.Errorf("%s: %w", argv[0], ErrNotFound)
	case errors.Is(err, exec.ErrWaitDelay):
		// It exited, but something it started still held the output
		// (killed above).
		return res, nil
	case err == nil:
		return res, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return res, nil // a non-zero exit is a result, not a failure
	}
	return res, fmt.Errorf("run %s: %w", argv[0], err)
}

// tail is an io.Writer that keeps the last max bytes written to it.
type tail struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	t.total += n
	if n >= t.max {
		t.buf = append(t.buf[:0], p[n-t.max:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return n, nil
}

// String returns what was kept, starting at a character boundary, and
// whether anything was dropped.
func (t *tail) String() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := string(t.buf)
	cut := t.total > len(t.buf)
	if cut {
		// Drop a partial character, and the partial line, at the start.
		s = strings.ToValidUTF8(s, "")
		if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
			s = s[i+1:]
		}
	}
	return s, cut
}
