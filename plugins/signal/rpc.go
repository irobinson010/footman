package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cliConfig says how to run signal-cli.
type cliConfig struct {
	// Path is the signal-cli program: a path, or a name looked up on PATH.
	Path string
	// DataDir is signal-cli's own data folder (--config). It holds the
	// linked account's keys and message store; this plugin never reads it.
	DataDir string
	// Fallbacks are paths tried when Path is a bare name that is not on
	// PATH (the daemon's PATH often lacks ~/.local/bin).
	Fallbacks []string
	// Account is the linked number (-a). Empty lets signal-cli pick the one
	// account in DataDir.
	Account string
	// Settle is how long signal-cli must be quiet after it starts before
	// the first read, so messages the server held while it was off arrive.
	Settle time.Duration
	// CallTimeout bounds one request, which includes starting signal-cli
	// (a Java build takes several seconds).
	CallTimeout time.Duration
}

// setupHelp is appended to errors a person can fix by installing or linking.
const setupHelp = "Set it up as described in plugins/signal/README.md: install signal-cli, link it to your phone, and put its path in the plugin's footman.toml."

// errNotInstalled is returned when the signal-cli program cannot be found.
type errNotInstalled struct{ path string }

func (e *errNotInstalled) Error() string {
	return fmt.Sprintf("signal-cli was not found (looked for %q). %s", e.path, setupHelp)
}

// rpcMsg is one JSON-RPC line from signal-cli: a response (ID set) or a
// notification (Method set).
type rpcMsg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// cli runs one signal-cli child in JSON-RPC mode and restarts it on demand.
type cli struct {
	cfg cliConfig
	// onReceive gets every "receive" notification's params.
	onReceive func(params json.RawMessage)

	mu sync.Mutex
	p  *proc
}

func newCLI(cfg cliConfig, onReceive func(json.RawMessage)) *cli {
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 60 * time.Second
	}
	if cfg.Path == "" {
		cfg.Path = "signal-cli"
	}
	return &cli{cfg: cfg, onReceive: onReceive}
}

// proc is one running signal-cli.
type proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tailBuffer
	wmu    sync.Mutex // serializes writes to stdin

	pmu     sync.Mutex
	pending map[string]chan rpcMsg
	seq     int

	done    chan struct{} // closed when the process has exited and been reaped
	exitErr error

	settleMu sync.Mutex
	settled  bool
	lastRecv time.Time
}

// tailBuffer keeps the last few lines a process wrote, for error messages.
type tailBuffer struct {
	mu    sync.Mutex
	lines []string
	part  []byte
}

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.part = append(t.part, b...)
	for {
		i := bytes.IndexByte(t.part, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimSpace(string(t.part[:i]))
		t.part = t.part[i+1:]
		if line != "" {
			t.lines = append(t.lines, line)
			if len(t.lines) > 3 {
				t.lines = t.lines[1:]
			}
		}
	}
	if len(t.part) > 4096 {
		t.part = t.part[len(t.part)-4096:]
	}
	return len(b), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.Join(t.lines, " | ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func (c *cli) resolvePath() (string, error) {
	path := c.cfg.Path
	if strings.ContainsAny(path, `/\`) {
		fi, err := os.Stat(path)
		if err != nil || fi.IsDir() {
			return "", &errNotInstalled{path}
		}
		return path, nil
	}
	if p, err := exec.LookPath(path); err == nil {
		return p, nil
	}
	for _, f := range c.cfg.Fallbacks {
		if fi, err := os.Stat(f); err == nil && !fi.IsDir() {
			return f, nil
		}
	}
	return "", &errNotInstalled{path}
}

func (c *cli) args() []string {
	var a []string
	if c.cfg.DataDir != "" {
		a = append(a, "--config", c.cfg.DataDir)
	}
	if c.cfg.Account != "" {
		a = append(a, "-a", c.cfg.Account)
	}
	return append(a, "jsonRpc", "--ignore-attachments", "--ignore-stories")
}

// start launches signal-cli. c.mu is held.
func (c *cli) start() (*proc, error) {
	path, err := c.resolvePath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, c.args()...) //nolint:gosec // the owner's configured program
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start signal-cli: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("start signal-cli: %w", err)
	}
	p := &proc{cmd: cmd, stdin: stdin, stderr: &tailBuffer{}, pending: map[string]chan rpcMsg{}, done: make(chan struct{})}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start signal-cli: %w. %s", err, setupHelp)
	}
	go c.read(p, stdout)
	return p, nil
}

// read handles signal-cli's output until it ends, then reaps the process.
func (c *cli) read(p *proc, stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			c.handle(p, line)
		}
		if err != nil {
			break
		}
	}
	p.exitErr = p.cmd.Wait()
	close(p.done)
}

func (c *cli) handle(p *proc, line []byte) {
	var m rpcMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return // not JSON (a stray log line): ignore
	}
	if m.Method == "receive" {
		p.settleMu.Lock()
		p.lastRecv = time.Now()
		p.settleMu.Unlock()
		if c.onReceive != nil {
			c.onReceive(m.Params)
		}
		return
	}
	if len(m.ID) == 0 || string(m.ID) == "null" {
		return
	}
	var id string
	if json.Unmarshal(m.ID, &id) != nil {
		id = string(m.ID)
	}
	p.pmu.Lock()
	ch := p.pending[id]
	delete(p.pending, id)
	p.pmu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (c *cli) ensure() (*proc, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.p != nil {
		select {
		case <-c.p.done:
			c.p = nil
		default:
			return c.p, nil
		}
	}
	p, err := c.start()
	if err != nil {
		return nil, err
	}
	c.p = p
	return p, nil
}

// stopped describes how a process ended, for an error message.
func (p *proc) stopped() error {
	msg := "signal-cli stopped unexpectedly"
	if p.exitErr != nil {
		msg += " (" + p.exitErr.Error() + ")"
	}
	if t := p.stderr.String(); t != "" {
		msg += ": " + t
	}
	return errors.New(msg + ". It will be started again on the next request; if it keeps stopping, check that the phone is still linked. " + setupHelp)
}

// call sends one request and returns its result. When signal-cli dies with
// the request in flight, the error says so: the caller cannot know whether
// a send went out.
func (c *cli) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p, err := c.ensure()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.CallTimeout)
	defer cancel()

	p.pmu.Lock()
	p.seq++
	id := strconv.Itoa(p.seq)
	ch := make(chan rpcMsg, 1)
	p.pending[id] = ch
	p.pmu.Unlock()
	forget := func() {
		p.pmu.Lock()
		delete(p.pending, id)
		p.pmu.Unlock()
	}

	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	if err != nil {
		forget()
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}
	p.wmu.Lock()
	_, err = p.stdin.Write(append(b, '\n'))
	p.wmu.Unlock()
	if err != nil {
		forget()
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
		}
		return nil, p.stoppedOr(err)
	}

	select {
	case m := <-ch:
		return result(method, m)
	case <-p.done:
		select {
		case m := <-ch:
			return result(method, m)
		default:
		}
		return nil, p.stopped()
	case <-ctx.Done():
		forget()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("signal-cli did not answer %s within %s", method, c.cfg.CallTimeout)
		}
		return nil, ctx.Err()
	}
}

func (p *proc) stoppedOr(err error) error {
	select {
	case <-p.done:
		return p.stopped()
	default:
		return fmt.Errorf("write to signal-cli: %w", err)
	}
}

func result(method string, m rpcMsg) (json.RawMessage, error) {
	if m.Error != nil {
		msg := m.Error.Message
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return nil, fmt.Errorf("signal-cli refused %s: %s", method, msg)
	}
	return m.Result, nil
}

// settle waits, once per signal-cli process, until no message has arrived
// for cfg.Settle (at most four times that), so the backlog the server held
// while signal-cli was off is in the cache before the first read.
func (c *cli) settle(ctx context.Context) {
	if c.cfg.Settle <= 0 {
		return
	}
	c.mu.Lock()
	p := c.p
	c.mu.Unlock()
	if p == nil {
		return
	}
	p.settleMu.Lock()
	if p.settled {
		p.settleMu.Unlock()
		return
	}
	p.settled = true
	p.settleMu.Unlock()

	deadline := time.Now().Add(4 * c.cfg.Settle)
	for {
		p.settleMu.Lock()
		last := p.lastRecv
		p.settleMu.Unlock()
		wait := c.cfg.Settle
		if !last.IsZero() {
			wait = time.Until(last.Add(c.cfg.Settle))
		}
		if wait <= 0 || time.Now().After(deadline) {
			return
		}
		select {
		case <-time.After(min(wait, time.Until(deadline))):
		case <-ctx.Done():
			return
		case <-p.done:
			return
		}
	}
}

// Close stops signal-cli: closing its stdin ends JSON-RPC mode, and it is
// killed if it does not exit.
func (c *cli) Close() {
	c.mu.Lock()
	p := c.p
	c.p = nil
	c.mu.Unlock()
	if p == nil {
		return
	}
	_ = p.stdin.Close() // it may already be closed
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill() // best effort: it is being stopped anyway
		}
		<-p.done
	}
}

// defaultDataDir is where signal-cli keeps its data when it was linked
// without --config. The plugin's own HOME is its private folder, so the
// owner's real home comes from the user database (see main.go).
func defaultDataDir(home string) string {
	return filepath.Join(home, ".local", "share", "signal-cli")
}
