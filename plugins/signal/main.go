// Command signal-plugin is Footman's Signal plugin: an MCP server over stdio
// that reads and sends Signal messages through signal-cli, which is linked
// to the owner's phone as a secondary device.
//
// The host (internal/plugins/host, ADR-0053) starts it from the plugin's
// footman.toml. It starts signal-cli in JSON-RPC mode on the first tool
// call, keeps the last messages it receives in memory (never on disk), and
// stops signal-cli when it exits. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "signal plugin:", err)
		stop()
		os.Exit(1)
	}
}

// envOr returns the environment variable's value, or def when it is unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// run is main with its streams passed in, so tests can drive it.
func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	// `signal-plugin setup` is the install flow's setup step (ADR-0056): it
	// links signal-cli to the phone. It is not the MCP server.
	if len(args) > 0 && args[0] == "setup" {
		return runSetup(ctx, args[1:], in, out, errOut)
	}
	fs := flag.NewFlagSet("signal-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	path := fs.String("signal-cli", envOr("SIGNAL_CLI_PATH", "signal-cli"), "the signal-cli program (a path, or a name on PATH)")
	account := fs.String("account", envOr("SIGNAL_ACCOUNT", ""), "the linked phone number, such as +15550100 (optional with one linked account)")
	dataDir := fs.String("data-dir", envOr("SIGNAL_CLI_DATA_DIR", ""), "signal-cli's data folder (default: signal-cli/ in the plugin's data folder, or an account already in ~/.local/share/signal-cli)")
	settle := fs.Duration("settle", 2*time.Second, "how long signal-cli must be quiet before the first read")
	timeout := fs.Duration("timeout", 60*time.Second, "how long to wait for signal-cli to answer one request")
	notify := fs.Bool("notify", false, "announce new messages through the core (the sender's name only)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// The host gives a plugin its own HOME, so the owner's real home folder
	// comes from the user database.
	var home string
	if u, err := user.Current(); err == nil {
		home = u.HomeDir
	}
	fallbacks := homeFallbacks(home)
	dir := resolveDataDir(*dataDir, ownDataDir(os.Getenv("FOOTMAN_PLUGIN_DATA")), home)
	if dir == "" {
		return errors.New("cannot find the home folder to look for signal-cli's data in; pass --data-dir")
	}

	st := &store{}
	srv := &server{out: out, notifyOn: *notify}
	c := newCLI(cliConfig{Path: *path, Fallbacks: fallbacks, DataDir: dir, Account: *account, Settle: *settle, CallTimeout: *timeout}, func(p json.RawMessage) {
		if from, incoming := st.ingest(p); incoming {
			srv.announce(from)
		}
	})
	defer c.Close()
	srv.app = &app{cli: c, st: st, self: *account, now: time.Now}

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
