package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// errSetupFailed is returned once setup has said what was wrong.
var errSetupFailed = errors.New("setup failed")

// runSetup is `teams-plugin setup`, run by the install flow in the owner's
// terminal. It explains the routes, signs in with a device code when the
// Microsoft Graph route is set up, stores the sign-in through the file the
// install flow names (secretsFile, ADR-0087), and checks what the
// organization allows. A policy that blocks Graph is not a failure: the
// notifications route still works, and setup says so. It changes nothing in
// Teams.
func runSetup(ctx context.Context, st Settings, stErr error, o options, in io.Reader, out io.Writer, secretsFile string) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	say("Teams has two routes in Footman:")
	say("  1. Notifications: Footman sums up the Teams notifications it sees on your desktop. No sign-in; turn on message announcements.")
	say("  2. Microsoft Graph: your chats, followed channels and Teams meetings, after you sign in with a code.")
	say("Reading Teams from the screen is planned for later.")
	if stErr != nil {
		say("\nProblem with the settings: %v", stErr)
		say("Fix them with: footman plugin setup teams")
		return errSetupFailed
	}
	if !st.graphOn() {
		say("\nNo client_id is set, so only the notifications route is on. That is fine. To add Microsoft Graph, see the plugin's README, then run: footman plugin setup teams")
		return nil
	}
	logf := func(string, ...any) {}
	a := newAuth(o.login, st, httpClient(), o.now, logf)
	t := &teams{g: &graph{base: o.graph, hc: httpClient(), auth: a, sleep: o.sleep}, s: st, now: o.now, loc: o.loc, logf: logf}

	// Microsoft may rotate the refresh token on any renewal, the checks'
	// included; the last one seen is what is kept.
	var mu sync.Mutex
	var newRefresh string
	a.keep = func(_ context.Context, refresh string) error {
		mu.Lock()
		defer mu.Unlock()
		newRefresh = refresh
		return nil
	}
	latest := func() string {
		mu.Lock()
		defer mu.Unlock()
		return newRefresh
	}
	if a.signedIn() {
		if _, err := a.token(ctx, st.readScopes()); err == nil {
			who := clean(a.who().Name, 60)
			say("\nYou are already signed in%s.", ifSo(who != "", " as "+who))
			if !askYes(in, out, "Sign in again? [y/N] ") {
				// A renewed token from the check above is still kept.
				return check(ctx, t, st, out, secretsFile, latest)
			}
		}
	}
	scopes := st.signInScopes()
	say("\nSigning in to Microsoft. It asks for permission to read your chats and calendar%s%s.",
		ifSo(len(st.Follow) > 0, ", your followed teams' channels"),
		ifSo(st.AllowSending, ", and to send chat messages"))
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	dc, err := a.startDeviceCode(dctx, scopes)
	cancel()
	if err != nil {
		return setupProblem(out, err)
	}
	say("\nOn any device, open https://%s and enter the code: %s", dc.page(), clean(dc.UserCode, 20))
	say("Waiting for you to sign in (the code works for %d minutes)...", max(1, dc.ExpiresIn/60))
	wctx, cancel := context.WithTimeout(ctx, time.Duration(dc.ExpiresIn)*time.Second+time.Minute)
	defer cancel()
	if err := a.waitDeviceCode(wctx, dc, scopes, o.sleep); err != nil {
		return setupProblem(out, err)
	}
	who := clean(a.who().Name, 60)
	if who != "" {
		say("Signed in as %s.", who)
	} else {
		say("Signed in.")
	}
	return check(ctx, t, st, out, secretsFile, latest)
}

// check tries what each part of the Graph route needs, saying what works,
// then stores the newest sign-in.
func check(ctx context.Context, t *teams, st Settings, out io.Writer, secretsFile string, latest func() string) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	say("\nChecking what your organization allows:")
	failed, blocked := false, false
	report := func(what string, err error) {
		if err == nil {
			say("  %s: OK", what)
			return
		}
		text, b := explain(err, strings.ToLower(what))
		say("  %s: %s", what, text)
		blocked = blocked || b
		failed = failed || !b
	}
	_, err := t.listChats(ctx)
	report("Chats", err)
	now := t.now().In(t.loc)
	_, err = t.meetings(ctx, now, now.Add(48*time.Hour))
	report("Calendar", err)
	if len(st.Follow) > 0 {
		_, missing, err := t.followed(ctx)
		report("Followed teams", err)
		if err == nil && len(missing) > 0 {
			say("  Not found among your teams: %s.", strings.Join(missing, ", "))
		}
	}
	// Kept after the checks, which may have renewed (and so rotated) it.
	if refresh := latest(); refresh != "" {
		if err := keepForInstall(secretsFile, refresh); err != nil {
			say("\nThe sign-in could not be kept: %v.", err)
			say(`After Footman restarts, say "sign in to Teams" to sign in by voice instead.`)
		} else {
			say("\nThe sign-in is kept in your keychain.")
		}
	}
	switch {
	case failed:
		say("\nSomething above needs fixing; then run: footman plugin setup teams")
		return errSetupFailed
	case blocked:
		say("\nYour organization blocks part of Microsoft Graph. The notifications route still works.")
	default:
		say("\nTeams is ready.")
	}
	return nil
}

// setupProblem says what went wrong with the sign-in. A policy block ends
// setup well: the notifications route needs nothing more.
func setupProblem(out io.Writer, err error) error {
	text, blocked := explain(err, "Teams")
	_, _ = fmt.Fprintf(out, "\n%s\n", text)
	if blocked {
		return nil
	}
	_, _ = fmt.Fprintln(out, "Then run: footman plugin setup teams")
	return errSetupFailed
}

// keepForInstall leaves the refresh token in the file the install flow
// named, which stores it in the keychain and deletes the file (ADR-0087).
func keepForInstall(path, refresh string) error {
	if path == "" {
		return errors.New("this Footman's install flow does not take a sign-in from the setup step")
	}
	b, err := json.Marshal(map[string]string{"refresh_token": refresh})
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// askYes asks a yes or no question in the terminal; no answer is no.
func askYes(in io.Reader, out io.Writer, q string) bool {
	_, _ = fmt.Fprint(out, q)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		_, _ = fmt.Fprintln(out)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// ifSo is s when cond holds, else "".
func ifSo(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}
