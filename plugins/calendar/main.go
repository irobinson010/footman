// Command calendar-plugin is Footman's calendar plugin: an MCP server over
// stdio that answers "what's on today?", "what's my next meeting?" and "am I
// free tomorrow at 3?" from calendar feeds (ICS addresses, such as Google
// Calendar's secret address) and CalDAV servers (Nextcloud, Fastmail,
// iCloud with an app password). It only reads calendars.
//
// The host (internal/plugins/host, ADR-0053) starts it from footman.toml and
// passes the owner's settings as FOOTMAN_CONFIG_* variables. It fetches on
// the first tool call, keeps calendars in memory only, and never logs an
// address, a password or what an event says. With reminders on it runs in
// the background and announces events through footman/notify. See
// README.md and docs/adr/0079-calendar-plugin.md.
//
// `calendar-plugin setup` reads every calendar once and explains any
// problem; the install flow runs it.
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
	_ "time/tzdata" // zone rules for TZIDs on systems without them
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, errSetupFailed) { // setup has already said what was wrong
			fmt.Fprintln(os.Stderr, "calendar plugin:", err)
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
	fs := flag.NewFlagSet("calendar-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	tick := fs.Duration("tick", time.Minute, "how often reminders look at the coming events (testing)")
	settle := fs.Duration("settle", 10*time.Second, "how long reminders wait before their first look (testing)")
	nowFlag := fs.String("now", "", "pretend it is this time, RFC 3339 (testing)")
	tz := fs.String("tz", "", "the owner's time zone, an IANA name; default the system's (testing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	loc := time.Local
	if *tz != "" {
		l, err := time.LoadLocation(*tz)
		if err != nil {
			return fmt.Errorf("unknown time zone %q", *tz)
		}
		loc = l
	}
	now := time.Now
	if *nowFlag != "" {
		t0, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return fmt.Errorf("--now: %w", err)
		}
		started := time.Now()
		now = func() time.Time { return t0.Add(time.Since(started)) }
	}
	st, stErr := loadSettings(os.Getenv)
	accts := loadAccounts(os.Getenv)

	if setup {
		return runSetup(ctx, accts, st, stErr, loc, now, nil, out)
	}

	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(errOut, "calendar: "+format+"\n", a...) }
	if stErr != nil {
		logf("%v; reminders are off", stErr)
	}
	a := &app{loc: loc, now: now, logf: logf}
	for _, acct := range accts {
		a.accounts = append(a.accounts, newAccount(acct, st, loc, now, nil, logf))
	}
	srv := &server{app: a, out: out}
	if st.Reminders > 0 {
		srv.onNotify = func() {
			r := newReminder(a, st.Reminders, *tick, st.Refresh, srv.announce)
			go r.run(ctx, *settle)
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
