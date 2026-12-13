// Command claude-sessions-plugin is Footman's Claude sessions plugin: an MCP
// server over stdio that answers "how are my Claude sessions?" and "what is
// the footman session doing?" from the files Claude Code keeps on this
// computer, and tells the owner when a session waits for them or finishes a
// long turn.
//
// The host (internal/plugins/host, ADR-0053) starts it from footman.toml
// when Footman starts and keeps it running ([run].background, ADR-0075), and
// passes the owner's settings as FOOTMAN_CONFIG_* variables. It only reads:
// it never writes into Claude Code's folder, keeps nothing on disk and never
// logs what a session wrote. See README.md and
// docs/adr/0075-claude-sessions-plugin.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "claude-sessions plugin:", err)
		stop()
		os.Exit(1)
	}
}

// configEnv is the host's name for a config key.
func configEnv(key string) string {
	return "FOOTMAN_CONFIG_" + strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(key))
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(configEnv(key))); v != "" {
		return v
	}
	return def
}

// realHome is the owner's home folder. The host gives a plugin its own
// HOME, so it comes from the user database.
func realHome() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return ""
}

// claudeDir is Claude Code's folder: the setting, else CLAUDE_CONFIG_DIR
// (seen when the plugin runs by hand; the host does not pass it), else
// ~/.claude. "~/" is the owner's home.
func claudeDir(setting, home string) string {
	d := strings.TrimSpace(setting)
	if d == "" {
		d = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	}
	if d == "" {
		if home == "" {
			return ""
		}
		return filepath.Join(home, ".claude")
	}
	if d == "~" || strings.HasPrefix(d, "~/") {
		if home == "" {
			return ""
		}
		d = filepath.Join(home, d[1:])
	}
	return filepath.Clean(d)
}

// run is main with its streams passed in, so tests can drive it.
func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("claude-sessions-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	dirFlag := fs.String("claude-dir", envOr("claude_dir", ""), "Claude Code's folder (default: $CLAUDE_CONFIG_DIR, else ~/.claude)")
	alerts := fs.String("alerts", envOr("alerts", "on"), "what to announce: on (waiting and finished), waiting, finished or off")
	minRun := fs.String("finished-after", envOr("finished_after", "1m"), "announce a finished turn only when it ran at least this long")
	poll := fs.Duration("poll", 3*time.Second, "how often to look at the sessions folder")
	summaries := fs.String("summaries", envOr("summaries", "off"), "off, or claude-cli to summarize with the local Claude Code")
	cli := fs.String("claude-cli", envOr("claude_cli", "claude"), "the Claude Code program for summaries (a path, or a name on PATH)")
	model := fs.String("summary-model", envOr("summary_model", "haiku"), "the model summaries use")
	waitSettle := fs.Duration("wait-settle", defaultAlerts().WaitSettle, "how long a session must wait before it is announced")
	if err := fs.Parse(args); err != nil {
		return err
	}
	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(errOut, "claude-sessions: "+format+"\n", a...) }

	home := realHome()
	dir := claudeDir(*dirFlag, home)
	if dir == "" {
		return errors.New("cannot find the home folder to look for Claude Code's folder in; set claude_dir")
	}
	acfg, good := parseAlerts(*alerts)
	if !good {
		logf("alerts %q is not on, waiting, finished or off; using on", *alerts)
	}
	if d, err := time.ParseDuration(strings.TrimSpace(*minRun)); err == nil && d >= 0 {
		acfg.MinRun = d
	} else {
		logf("finished_after %q is not a duration such as 1m; using 1m", *minRun)
	}
	acfg.WaitSettle = *waitSettle
	sumOn := false
	switch strings.ToLower(strings.TrimSpace(*summaries)) {
	case "claude-cli", "claude", "on":
		sumOn = true
	case "off", "", "none", "false":
	default:
		logf("summaries %q is not claude-cli or off; summaries are off", *summaries)
	}
	work := os.Getenv("FOOTMAN_PLUGIN_DATA")
	if work == "" {
		work = os.TempDir()
	}
	cfgDir := ""
	if home == "" || filepath.Clean(dir) != filepath.Join(home, ".claude") {
		cfgDir = dir
	}
	// In Footman's sandbox (ADR-0080) the plugin has its own process
	// namespace, so Claude Code's processes cannot be seen; a session then
	// counts as running until its file has gone unchanged for staleAfter.
	sandboxed := os.Getenv("FOOTMAN_SANDBOX") != ""
	sum := &summarizer{enabled: sumOn, sandboxed: sandboxed, cli: *cli, model: *model, home: home, cfgDir: cfgDir, workDir: work, timeout: summaryTimeout}
	st := &store{dir: dir, alive: pidAlive, now: time.Now, skip: sum.child}
	if sandboxed {
		st.alive, st.staleAfter = nil, staleAfter
		if sumOn {
			logf("summaries cannot run in Footman's sandbox; add claude-sessions to plugin_host.unsandboxed to use them")
		}
	}

	srv := &server{out: out}
	srv.app = &app{st: st, sum: sum, now: time.Now, logf: logf}
	if acfg.Waiting || acfg.Finished {
		w := newWatcher(st, acfg)
		srv.onNotify = func() {
			go w.watch(ctx, *poll, time.Now, srv.announce)
		}
	}

	// Read requests until the host closes stdin or asks us to stop.
	done := make(chan error, 1)
	go func() { done <- srv.serve(ctx, in) }()
	select {
	case err := <-done:
		if errors.Is(err, io.ErrClosedPipe) {
			return nil
		}
		return err
	case <-ctx.Done():
		return nil
	}
}
