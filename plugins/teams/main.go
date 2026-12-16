// Command teams-plugin is Footman's Teams plugin: an MCP server over stdio
// that answers "summarize my Teams notifications", "any unread Teams chats",
// "what Teams meetings do I have tomorrow" and "open my next meeting".
//
// It has two routes, each optional (ADR-0087):
//   - notifications: the Teams notifications Footman's notification inbox
//     kept from the desktop (ADR-0054), read with
//     footman/notifications.list. No account, no network.
//   - Microsoft Graph: chats, followed channels and Teams meetings, signed
//     in with a device code; sending a chat message is Outward and read back.
//
// A third route, reading Teams on the screen through the core's
// accessibility requests, is for later.
//
// The host (internal/plugins/host, ADR-0053) starts it from footman.toml
// and passes the owner's settings as FOOTMAN_CONFIG_* variables. It keeps
// the access token in memory and the refresh token in the keychain through
// footman/secrets.set, and never logs a name, a message, a meeting title or
// a token.
//
// `teams-plugin setup` signs in with a device code in the terminal and
// checks what the organization allows; the install flow runs it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the owner's zone on systems without a zone database
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, errSetupFailed) { // setup has already said what was wrong
			fmt.Fprintln(os.Stderr, "teams plugin:", err)
		}
		stop()
		os.Exit(1)
	}
}

// options are the flags, for tests and running by hand.
type options struct {
	graph, login string
	now          func() time.Time
	loc          *time.Location
	sleep        func(context.Context, time.Duration) error
}

// run is main with its streams passed in, so tests can drive it.
func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	setup := len(args) > 0 && args[0] == "setup"
	if setup {
		args = args[1:]
	}
	fs := flag.NewFlagSet("teams-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	graphURL := fs.String("graph", graphHost, "Microsoft Graph's address (testing)")
	loginURL := fs.String("login", loginHost, "the sign-in service's address (testing)")
	nowFlag := fs.String("now", "", "pretend it is this time, RFC 3339 (testing)")
	tz := fs.String("tz", "", "the owner's time zone, an IANA name; default the system's (testing)")
	fast := fs.Bool("no-wait", false, "do not wait between sign-in polls or when Microsoft asks to (testing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o := options{graph: *graphURL, login: *loginURL, now: time.Now, loc: time.Local, sleep: sleepCtx}
	for _, u := range []string{o.graph, o.login} {
		if err := checkBase(u); err != nil {
			return err
		}
	}
	if *tz != "" {
		l, err := time.LoadLocation(*tz)
		if err != nil {
			return fmt.Errorf("unknown time zone %q", *tz)
		}
		o.loc = l
	}
	if *nowFlag != "" {
		t0, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return fmt.Errorf("--now: %w", err)
		}
		started := time.Now()
		o.now = func() time.Time { return t0.Add(time.Since(started)) }
	}
	if *fast {
		o.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	st, stErr := loadSettings(os.Getenv)
	if setup {
		return runSetup(ctx, st, stErr, o, in, out, os.Getenv("FOOTMAN_SETUP_SECRETS"))
	}

	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(errOut, "teams: "+format+"\n", a...) }
	srv := &server{out: out}
	srv.app = newApp(ctx, st, stErr, o, srv, logf)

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

// newApp builds the tools over the settings. With no client ID only the
// notifications route works.
func newApp(ctx context.Context, st Settings, stErr error, o options, c core, logf func(string, ...any)) *app {
	hc := httpClient()
	a := &app{s: st, sErr: stErr, core: c, now: o.now, loc: o.loc, logf: logf, bg: ctx, sleep: o.sleep}
	a.auth = newAuth(o.login, st, hc, o.now, logf)
	a.auth.keep = func(ctx context.Context, refresh string) error {
		if !c.has(methodSecretsSet) {
			return errNotOffered
		}
		return c.call(ctx, methodSecretsSet, map[string]any{"key": "refresh_token", "value": refresh}, nil)
	}
	if st.graphOn() && stErr == nil {
		a.t = &teams{g: &graph{base: o.graph, hc: hc, auth: a.auth, sleep: o.sleep}, s: st, now: o.now, loc: o.loc, logf: logf}
	}
	return a
}

// httpClient talks to Microsoft: a time limit, and no redirects (Graph and
// the sign-in service answer the address asked; a redirect is refused so a
// token is never sent on).
func httpClient() *http.Client {
	return &http.Client{
		Timeout: 40 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// checkBase accepts an https address, or plain http to this machine (tests).
func checkBase(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not an address", raw)
	}
	if u.Scheme == "https" {
		return nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("%q must be https", raw)
}
