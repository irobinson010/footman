// Command email-plugin is Footman's email plugin: an MCP server over stdio
// that reads mail over IMAP and sends it over SMTP, so it works with Gmail,
// Outlook, iCloud, Yahoo, Fastmail and any ordinary mailbox.
//
// The host (internal/plugins/host, ADR-0053) starts it from the plugin's
// footman.toml and passes the owner's settings as FOOTMAN_CONFIG_*
// environment variables. It connects on the first tool call, never writes
// mail to disk, and never logs message text or the password. See README.md
// and docs/adr/0057-email-plugin.md.
//
// `email-plugin setup` tests the sign-in and explains any problem; the
// install flow runs it once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		if !errors.Is(err, errSetupFailed) { // setup has already said what was wrong
			fmt.Fprintln(os.Stderr, "email plugin:", err)
		}
		stop()
		os.Exit(1)
	}
}

// run is main with its streams passed in, so tests can drive it.
func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	setup := len(args) > 0 && args[0] == "setup"
	if setup {
		args = args[1:]
	}
	fs := flag.NewFlagSet("email-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	build := registerFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := build()
	if err != nil {
		return err
	}
	cfg.Password = normalizePassword(cfg.Password)
	accts := loadAccounts(cfg, os.Getenv)
	det := defaultDetector()

	if setup {
		return runSetup(ctx, accts, det, nil, out)
	}

	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(errOut, "email: "+format+"\n", a...) }
	srv := &server{out: out}
	srv.app = &app{now: time.Now, logf: logf}
	if len(accts) == 1 {
		srv.app.cfgErr = cfg.check() // the one account is not usable: say so for every tool
	} else if err := cfg.check(); err != nil {
		accts[0].Err = fmt.Errorf("the account %q cannot be used: %w", accts[0].Name, err)
	}
	for _, a := range accts {
		c := newAccount(a, det, logf)
		defer c.mb.close()
		srv.app.accounts = append(srv.app.accounts, c)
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
