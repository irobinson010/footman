package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// Errors a call can fail with. They are written for the AI to read, so it can
// tell the user what happened.
var (
	// ErrDisabled: the plugin crashed too often and was switched off.
	ErrDisabled = errors.New("the plugin crashed repeatedly and is switched off")
	// ErrBackoff: the plugin crashed a moment ago; it is not restarted yet.
	ErrBackoff = errors.New("the plugin crashed and is waiting before it restarts")
	// ErrClosed: the host is shutting down.
	ErrClosed = errors.New("the plugin host is shutting down")
	// ErrTimeout: the plugin did not answer in time.
	ErrTimeout = errors.New("the plugin did not answer in time")
	// ErrEnvNotReady, wrapped in an error from Config.EnvFor, says the
	// plugin's settings cannot be read yet (the keychain is not running or
	// still locked just after login). The plugin is loaded anyway and its
	// settings are read again each time it is started until that works.
	ErrEnvNotReady = errors.New("the plugin's settings cannot be read yet")
)

// Plugin is one loaded plugin: its manifest, its cached tools and, while it
// runs, its process. All methods are safe for concurrent use.
type Plugin struct {
	h        *Host
	man      *manifest.Manifest
	dir      string // the plugin's own folder
	dataDir  string // its private data folder
	depsDir  string // programs it requires, put in front of its PATH
	envMu    sync.Mutex
	extraEnv []string // guarded by envMu once loaded
	// envPending: Config.EnvFor failed with ErrEnvNotReady at load, so
	// extraEnv is read when the plugin is started (guarded by startLock).
	envPending bool
	// acting counts the plugin's own tool calls at Act or above that are
	// running (footman/open_url, ADR-0087).
	acting   atomic.Int32
	cache    string // where its tool list is cached
	manBytes []byte
	idle     time.Duration

	// approved: the install approval matches the files (see Config.Approve).
	approved bool
	// sandbox: whether it runs in bubblewrap (Config.Sandbox, ADR-0080).
	sandbox sandbox.Decision
	// ctx ends when the plugin is closed; confirmations ask under it.
	ctx    context.Context
	cancel context.CancelFunc
	lim    *limits

	info  handshakeInfo
	tools []mcpTool

	// startLock (capacity one) serializes starting and stopping the
	// process, so a restart never overlaps the process it replaces.
	startLock chan struct{}

	mu        sync.Mutex
	proc      *proc
	inflight  int
	idleTimer *time.Timer
	crashes   int // consecutive
	retryAt   time.Time
	disabled  bool
	closed    bool

	progress sync.Map // progress token -> tool name
	tokens   atomic.Uint64
}

// proc is one running plugin process.
type proc struct {
	cmd      *exec.Cmd
	c        *conn
	stdin    io.Closer
	started  time.Time
	exited   chan struct{}
	ready    atomic.Bool // handshake done
	stopping atomic.Bool // the host is stopping it on purpose
	crash    sync.Once

	subMu sync.Mutex
	subs  map[string]func() // event name -> cancel
}

func newPlugin(h *Host, man *manifest.Manifest, dir string, manBytes []byte) *Plugin {
	root := filepath.Join(h.cfg.StateDir, man.Plugin.ID)
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		h: h, man: man, dir: dir, manBytes: manBytes, ctx: ctx, cancel: cancel, lim: newLimits(),
		dataDir:   DataDir(h.cfg.StateDir, man.Plugin.ID),
		depsDir:   DepsDir(h.cfg.StateDir, man.Plugin.ID),
		cache:     filepath.Join(root, "tools.json"),
		idle:      time.Duration(man.Run.IdleTimeout),
		startLock: make(chan struct{}, 1),
	}
}

// ID is the plugin's id.
func (p *Plugin) ID() string { return p.man.Plugin.ID }

func (p *Plugin) logf(format string, args ...any) {
	p.h.logf("plugin %s: "+format, append([]any{p.ID()}, args...)...)
}

// program resolves [run].command[0]: a relative path against the plugin's
// folder, a bare name on PATH. The second result is the path to fingerprint
// for the cache ("" for a program found on PATH).
func (p *Plugin) program() (exe string, fingerprint string, err error) {
	c := p.man.Run.Command[0]
	if strings.ContainsAny(c, `/\`) {
		if !filepath.IsAbs(c) {
			c = filepath.Join(p.dir, filepath.FromSlash(c))
		}
		return c, c, nil
	}
	exe, err = lookPath(c, p.depsDir)
	if err != nil {
		return "", "", fmt.Errorf("%q is not on PATH: %w", c, err)
	}
	return exe, "", nil
}

// readPendingEnv reads the plugin's settings that could not be read at load
// (envPending). The caller holds startLock.
func (p *Plugin) readPendingEnv(ctx context.Context) error {
	if !p.envPending || p.h.cfg.EnvFor == nil {
		return nil
	}
	env, err := p.h.cfg.EnvFor(ctx, p.man)
	if err != nil {
		return fmt.Errorf("its settings: %w", err)
	}
	p.envMu.Lock()
	p.extraEnv = env
	p.envMu.Unlock()
	p.envPending = false
	p.logf("its settings could be read now")
	return nil
}

// env is the plugin's whole environment (see Environment): the plugin's own
// config comes last, as FOOTMAN_CONFIG_<KEY> (ADR-0056).
func (p *Plugin) env() []string {
	p.envMu.Lock()
	extra := append(slices.Clone(p.h.cfg.ExtraEnv), p.extraEnv...)
	p.envMu.Unlock()
	return Environment(EnvInput{
		ID: p.ID(), Dir: p.dir, DataDir: p.dataDir, DepsDir: p.depsDir,
		CoreVersion: p.h.cfg.CoreVersion, Extra: extra,
	})
}

// setEnv replaces (or adds) one variable of the plugin's own config, so the
// next start of its process gets it (footman/secrets.set).
func (p *Plugin) setEnv(name, value string) {
	p.envMu.Lock()
	defer p.envMu.Unlock()
	out := slices.DeleteFunc(slices.Clone(p.extraEnv), func(e string) bool { return strings.HasPrefix(e, name+"=") })
	p.extraEnv = append(out, name+"="+value)
}

// sandboxTarget describes the plugin's process to the sandbox, with every
// path absolute. A nil argv stands for the plugin's program, for a check
// before anything runs.
func (p *Plugin) sandboxTarget(argv []string) sandbox.Target {
	abs := func(d string) string {
		if a, err := filepath.Abs(d); err == nil {
			return a
		}
		return d
	}
	if argv == nil {
		argv = []string{filepath.Join(abs(p.dir), "footman.toml")}
	}
	argv = slices.Clone(argv)
	argv[0] = abs(argv[0])
	return sandbox.Target{Manifest: p.man, Command: argv, AppDir: abs(p.dir), DataDir: abs(p.dataDir), DepsDir: abs(p.depsDir)}
}

// lookPath finds a bare program name in the deps folder first, then on PATH.
func lookPath(name, depsDir string) (string, error) {
	if depsDir != "" {
		cand := filepath.Join(depsDir, name)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return exec.LookPath(name)
}

// launch starts the process and runs the handshake. On success the process is
// p.proc and ready. The caller holds startLock.
func (p *Plugin) launch(ctx context.Context) (*proc, handshakeInfo, error) {
	// A failure before there is a process still counts as a crash, so a
	// plugin whose program is missing is switched off, not retried forever.
	failed := func(err error) (*proc, handshakeInfo, error) {
		p.crashed(&proc{started: time.Now()}, err.Error())
		return nil, handshakeInfo{}, err
	}
	exe, _, err := p.program()
	if err != nil {
		return failed(err)
	}
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		return failed(fmt.Errorf("data folder: %w", err))
	}
	if err := p.readPendingEnv(ctx); err != nil {
		// Not a crash: the keychain is not ready, and the next start
		// tries again.
		return nil, handshakeInfo{}, err
	}
	argv := append([]string{exe}, p.man.Run.Command[1:]...)
	env := p.env()
	if p.sandbox.Sandboxed {
		if argv, err = p.h.cfg.Sandbox.Command(ctx, p.sandboxTarget(argv)); err != nil {
			return failed(err)
		}
		env = append(env, sandbox.EnvVar+"=bwrap")
	}
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // the plugin's own program, or bwrap running it
	cmd.Dir = p.dir
	cmd.Env = env
	errLog := &lineWriter{emit: func(l string) { p.logf("%s", l) }}
	cmd.Stderr = errLog
	cmd.WaitDelay = p.h.cfg.StopGrace
	ownGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return failed(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return failed(err)
	}
	if err := cmd.Start(); err != nil {
		return failed(fmt.Errorf("start: %w", err))
	}
	pr := &proc{cmd: cmd, stdin: stdin, started: time.Now(), exited: make(chan struct{})}
	pr.c = newConn(stdin, handlers{notify: p.onNotify, request: func(method string, params json.RawMessage) (any, error) {
		return p.onRequest(pr, method, params)
	}})

	p.mu.Lock()
	p.proc = pr
	p.mu.Unlock()

	go func() {
		readErr := pr.c.readLoop(stdout)
		// A plugin that closed its stdout but kept running is stopped.
		killer := time.AfterFunc(p.h.cfg.StopGrace, func() { kill(cmd) })
		waitErr := cmd.Wait()
		killer.Stop()
		pr.stopSubs()
		errLog.flush()
		// Counted before exited closes, so a caller that sees the process
		// gone also sees the crash.
		if !pr.stopping.Load() {
			p.crashed(pr, exitReason(readErr, waitErr))
		}
		close(pr.exited)
	}()

	hctx, cancel := context.WithTimeoutCause(ctx, p.h.cfg.StartTimeout, fmt.Errorf("%w: no handshake after %s", ErrTimeout, p.h.cfg.StartTimeout))
	defer cancel()
	info, err := handshake(hctx, pr.c, p.h.cfg.CoreVersion, p.extensions())
	if err != nil {
		p.crashed(pr, err.Error())
		p.shutdown(pr)
		return nil, handshakeInfo{}, err
	}
	pr.ready.Store(true)
	return pr, info, nil
}

func exitReason(readErr, waitErr error) string {
	switch {
	case waitErr != nil:
		return "exited: " + waitErr.Error()
	case readErr != nil && !errors.Is(readErr, errClosed):
		return "output error: " + readErr.Error()
	}
	return "exited"
}

// crashed records an unplanned end of pr (once): it counts toward the
// backoff and, past the limit, switches the plugin off.
func (p *Plugin) crashed(pr *proc, reason string) {
	pr.crash.Do(func() {
		cfg := &p.h.cfg
		p.mu.Lock()
		if p.proc == pr {
			p.proc = nil
			p.stopIdleLocked()
		}
		if p.closed {
			p.mu.Unlock()
			return
		}
		if time.Since(pr.started) > cfg.StableAfter {
			p.crashes = 0 // it had been healthy for a while
		}
		p.crashes++
		n := p.crashes
		delay := cfg.backoff(n)
		p.retryAt = time.Now().Add(delay)
		off := n >= cfg.MaxCrashes
		if off {
			p.disabled = true
		}
		p.mu.Unlock()
		if off {
			p.logf("%s; crashed %d times in a row, switching it off", reason, n)
			p.h.notify(fmt.Sprintf("The %s plugin kept crashing, so I switched it off.", p.man.Plugin.Name))
			return
		}
		p.logf("%s; crash %d of %d, restarting on the next call after %s", reason, n, cfg.MaxCrashes, delay.Round(time.Millisecond))
	})
}

// shutdown ends the process the polite way: close its stdin (the MCP stdio
// shutdown), then SIGTERM, then SIGKILL.
func (p *Plugin) shutdown(pr *proc) {
	pr.stopping.Store(true)
	_ = pr.stdin.Close()
	grace := p.h.cfg.StopGrace
	for _, step := range []func(*exec.Cmd){nil, terminate, kill} {
		if step != nil {
			step(pr.cmd)
		}
		select {
		case <-pr.exited:
			return
		case <-time.After(grace):
		}
	}
	<-pr.exited
}

// acquire returns a ready process for a call, starting one when needed, and
// counts the call as in flight. Pair it with release.
func (p *Plugin) acquire(ctx context.Context) (*proc, error) {
	if pr, ok, err := p.fast(); ok || err != nil {
		return pr, err
	}
	select {
	case p.startLock <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	defer func() { <-p.startLock }()
	if pr, ok, err := p.fast(); ok || err != nil {
		return pr, err
	}
	p.mu.Lock()
	if wait := time.Until(p.retryAt); wait > 0 {
		p.mu.Unlock()
		return nil, fmt.Errorf("%w (try again in %s)", ErrBackoff, wait.Round(time.Second))
	}
	p.mu.Unlock()
	p.logf("starting")
	pr, _, err := p.launch(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not start the plugin: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		go p.shutdown(pr)
		return nil, ErrClosed
	}
	if p.proc != pr {
		return nil, errors.New("the plugin stopped as it started")
	}
	p.inflight++
	return pr, nil
}

// fast returns the running process when there is one.
func (p *Plugin) fast() (*proc, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.closed:
		return nil, false, ErrClosed
	case p.disabled:
		return nil, false, ErrDisabled
	case p.proc != nil && p.proc.ready.Load():
		p.inflight++
		p.stopIdleLocked()
		return p.proc, true, nil
	}
	return nil, false, nil
}

// release ends a call. When none are left, the idle timer starts.
func (p *Plugin) release(pr *proc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inflight--
	if p.inflight == 0 && p.proc == pr && !p.closed && p.idle > 0 {
		p.stopIdleLocked()
		p.idleTimer = time.AfterFunc(p.idle, func() { p.idleStop(pr) })
	}
}

func (p *Plugin) stopIdleLocked() {
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
}

// idleStop stops pr after the idle timeout, unless a call came in meanwhile.
func (p *Plugin) idleStop(pr *proc) {
	p.startLock <- struct{}{}
	defer func() { <-p.startLock }()
	p.mu.Lock()
	if p.proc != pr || p.inflight > 0 || p.closed {
		p.mu.Unlock()
		return
	}
	p.proc = nil
	p.mu.Unlock()
	p.logf("stopping after %s idle", p.idle)
	p.shutdown(pr)
}

// stop ends the process (if any) and forbids new ones.
func (p *Plugin) close() {
	p.cancel()
	p.mu.Lock()
	p.closed = true
	p.stopIdleLocked()
	pr := p.proc
	p.proc = nil
	p.mu.Unlock()
	if pr != nil {
		p.shutdown(pr)
	}
}

// discover starts the plugin once to learn its tools, caches them and stops
// it again. It is used when the cache is missing or stale.
func (p *Plugin) discover(ctx context.Context) error {
	p.startLock <- struct{}{}
	defer func() { <-p.startLock }()
	p.logf("starting once to list its tools")
	pr, info, err := p.launch(ctx)
	if err != nil {
		return err
	}
	defer func() {
		p.mu.Lock()
		if p.proc == pr {
			p.proc = nil
		}
		p.mu.Unlock()
		p.shutdown(pr)
	}()
	lctx, cancel := context.WithTimeoutCause(ctx, p.h.cfg.StartTimeout, fmt.Errorf("%w: no tool list after %s", ErrTimeout, p.h.cfg.StartTimeout))
	defer cancel()
	tools, err := listTools(lctx, pr.c)
	if err != nil {
		return err
	}
	p.info, p.tools = info, tools
	_, fp, _ := p.program()
	c := &toolCache{Plugin: p.ID(), Version: p.man.Plugin.Version, Key: cacheKey(p.manBytes, fp), Handshake: info, Tools: tools}
	if err := writeCache(p.cache, c); err != nil {
		p.logf("could not cache the tool list: %v", err)
	}
	return nil
}

// loadTools fills p.tools from the cache or, failing that, by discovery.
func (p *Plugin) loadTools(ctx context.Context) error {
	_, fp, err := p.program()
	if err != nil {
		return err
	}
	if c, ok := readCache(p.cache, p.ID(), p.man.Plugin.Version, cacheKey(p.manBytes, fp)); ok {
		p.info, p.tools = c.Handshake, c.Tools
		return nil
	}
	return p.discover(ctx)
}

// callTool runs one tools/call.
func (p *Plugin) callTool(ctx context.Context, tool string, args json.RawMessage) (plugins.Result, error) {
	untrusted := plugins.Result{Untrusted: true}
	pr, err := p.acquire(ctx)
	if err != nil {
		return untrusted, err
	}
	defer p.release(pr)

	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	token := fmt.Sprintf("p%d", p.tokens.Add(1))
	p.progress.Store(token, tool)
	defer p.progress.Delete(token)

	timeout := p.h.cfg.CallTimeout
	cctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("%w: %s took longer than %s", ErrTimeout, tool, timeout))
	defer cancel()
	var res callResult
	err = pr.c.call(cctx, "tools/call", map[string]any{
		"name": tool, "arguments": args, "_meta": map[string]any{"progressToken": token},
	}, &res)
	switch {
	case err == nil:
		p.mu.Lock()
		p.crashes = 0
		p.mu.Unlock()
		return toResult(res, p.h.cfg.MaxResult), nil
	case errors.Is(err, errClosed):
		// Let the crash be counted before the caller can try again.
		select {
		case <-pr.exited:
		case <-time.After(2 * p.h.cfg.StopGrace):
		}
		return untrusted, fmt.Errorf("the plugin stopped while running %s: %w", tool, err)
	default:
		return untrusted, err
	}
}

// onNotify handles notifications from the plugin.
func (p *Plugin) onNotify(method string, params json.RawMessage) {
	switch method {
	case "notifications/progress":
		if p.h.cfg.Progress == nil {
			return
		}
		var n struct {
			Token    json.RawMessage `json:"progressToken"`
			Progress float64         `json:"progress"`
			Total    float64         `json:"total"`
			Message  string          `json:"message"`
		}
		if json.Unmarshal(params, &n) != nil {
			return
		}
		var token string
		_ = json.Unmarshal(n.Token, &token)
		if tool, ok := p.progress.Load(token); ok {
			p.h.cfg.Progress(Progress{Plugin: p.ID(), Tool: tool.(string), Progress: n.Progress, Total: n.Total, Message: n.Message})
		}
	case "notifications/message":
		var n struct {
			Level string `json:"level"`
			Data  any    `json:"data"`
		}
		if json.Unmarshal(params, &n) == nil {
			p.logf("log (%s): %v", n.Level, n.Data)
		}
	case MethodNotify:
		// Sent without an id: a notice with no answer wanted.
		_, _ = p.handleNotify(params)
	case "notifications/tools/list_changed":
		p.logf("its tool list changed; the cached list is used until the manifest or program changes")
	}
}

// onRequest answers requests from the plugin: ping and the footman/*
// extensions the core offers (extensions.go). footman/job is not offered
// (ADR-0058), so it and anything unknown get -32601.
func (p *Plugin) onRequest(pr *proc, method string, params json.RawMessage) (any, error) {
	switch method {
	case "ping":
		return struct{}{}, nil
	case MethodConfirm:
		return p.handleConfirm(params)
	case MethodNotify:
		return p.handleNotify(params)
	case MethodEvents:
		return p.handleEvents(pr, params)
	case MethodNotifications:
		return p.handleNotifications(params)
	case MethodOpenURL:
		return p.handleOpenURL(p.ctx, params)
	case MethodSecretsSet:
		return p.handleSecretsSet(p.ctx, params)
	}
	if strings.HasPrefix(method, "footman/") {
		return nil, &rpcError{Code: codeMethodNotFound, Message: "this Footman does not offer " + method}
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + method}
}

// lineWriter turns a stream of stderr bytes into lines.
type lineWriter struct {
	mu   sync.Mutex
	buf  []byte
	emit func(string)
}

// maxStderrLine cuts very long stderr lines.
const maxStderrLine = 4096

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, b...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.line(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > maxStderrLine {
		w.line(w.buf)
		w.buf = nil
	}
	return len(b), nil
}

// flush emits a last line that had no newline.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.line(w.buf)
	w.buf = nil
}

func (w *lineWriter) line(b []byte) {
	s := strings.TrimRight(string(b), "\r")
	if len(s) > maxStderrLine {
		s = s[:maxStderrLine] + "..."
	}
	if strings.TrimSpace(s) != "" {
		w.emit(s)
	}
}

// keepRunning holds a background plugin's process up ([run].background,
// ADR-0075): it starts the plugin, counts itself as a call in flight so the
// idle timer never runs, and starts it again after a crash once the backoff
// has passed. It ends when the plugin is closed. A plugin switched off for
// crashing stays off until Reenable, which this notices on its next look.
func (p *Plugin) keepRunning() {
	for p.ctx.Err() == nil {
		pr, err := p.acquire(p.ctx)
		if err != nil {
			if errors.Is(err, ErrClosed) || p.ctx.Err() != nil {
				return
			}
			p.mu.Lock()
			wait := max(time.Until(p.retryAt), p.h.cfg.BackoffBase)
			p.mu.Unlock()
			if errors.Is(err, ErrDisabled) {
				wait = p.h.cfg.BackoffMax
			}
			select {
			case <-p.ctx.Done():
				return
			case <-time.After(wait):
			}
			continue
		}
		select {
		case <-pr.exited:
		case <-p.ctx.Done():
		}
		p.release(pr)
	}
}
