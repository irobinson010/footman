package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

// errSetupFailed is returned after the problem has been explained on the
// screen, so main only sets the exit code.
var errSetupFailed = errors.New("setup failed")

// runSetup is the `setup` command: it reads every calendar account once,
// says in plain words what it found or what is wrong, and returns nil only
// when every account works. A failing account does not hide the others. It
// never changes a calendar.
func runSetup(ctx context.Context, accts []Account, st Settings, settingsErr error, loc *time.Location, now func() time.Time, tlsCfg *tls.Config, out io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	if settingsErr != nil {
		say("Problem: %v.", settingsErr)
		return errSetupFailed
	}
	if len(accts) == 1 {
		say("Checking your calendar.")
	} else {
		say("Checking your %d calendar accounts.", len(accts))
	}
	bad := make([]bool, len(accts))
	var failed []string
	for i, a := range accts {
		if len(accts) > 1 {
			say("")
			say("=== Calendar %q ===", a.Name)
		}
		if !setupAccount(ctx, a, st, loc, now, tlsCfg, out) {
			bad[i] = true
			failed = append(failed, a.Name)
		}
	}
	if len(accts) > 1 {
		say("")
		say("Summary")
		for i, a := range accts {
			if bad[i] {
				say("  %s: NOT ready", a.Name)
			} else {
				say("  %s: ready", a.Name)
			}
		}
	}
	if len(failed) > 0 {
		say("")
		if len(accts) > 1 {
			say("Not every calendar is ready: %s. Fix the problems above and run `footman plugin setup calendar` again. The calendars that are ready work already.", strings.Join(failed, ", "))
		} else {
			say("The calendar plugin is not ready. Fix the problem above and run `footman plugin setup calendar` again.")
		}
		return errSetupFailed
	}
	say("")
	if st.Reminders > 0 {
		say("Reminders are on: Footman will say each event %s before it starts.", strings.TrimPrefix(inText(st.Reminders), "in "))
	}
	say("All set. Try saying: \"what's on my calendar today?\"")
	return nil
}

// setupAccount checks one account and reports whether it is ready.
func setupAccount(ctx context.Context, a Account, st Settings, loc *time.Location, now func() time.Time, tlsCfg *tls.Config, out io.Writer) bool {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	if a.Err != nil {
		say("")
		say("Problem: %v.", a.Err)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	u, _ := normalizeURL(a.URL)
	c := newAccount(a, st, loc, now, tlsCfg, nil)
	if c.err != nil {
		say("")
		say("Problem: %v.", c.err)
		return false
	}
	say("")
	if a.Kind == kindCalDAV {
		say("Signing in to the CalDAV server %s as %s...", u.Hostname(), a.Username)
		src := c.src.(*caldavSource)
		cals, err := src.listCalendars(ctx)
		if err != nil {
			say("   FAILED")
			explain(out, err, a, u)
			return false
		}
		var names []string
		for _, cal := range cals {
			names = append(names, cal.Name)
		}
		say("   OK: %s: %s", plural(len(cals), "calendar"), strings.Join(names, ", "))
		from := now().In(loc)
		if _, err := src.events(ctx, from, from.Add(7*24*time.Hour)); err != nil {
			say("   Reading the events FAILED")
			explain(out, err, a, u)
			return false
		}
		say("   Reading the coming week's events: OK")
		return true
	}
	say("Reading the calendar feed from %s...", u.Hostname())
	src := c.src.(*icsSource)
	if _, err := src.get(ctx); err != nil {
		say("   FAILED")
		explain(out, err, a, u)
		return false
	}
	name := ""
	if names, _ := src.calendars(ctx); len(names) > 0 {
		name = fmt.Sprintf(" (%q)", clean(names[0], 60))
	}
	say("   OK: the feed%s has %s.", name, plural(src.count(), "event"))
	return true
}

// explain says in plain words what went wrong and what to try.
func explain(out io.Writer, err error, a Account, u *url.URL) {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, "   "+format+"\n", args...) }
	host := strings.ToLower(u.Hostname())
	google := strings.HasSuffix(host, "google.com") || strings.HasSuffix(host, "googleusercontent.com")
	var fe *fetchError
	if !errors.As(err, &fe) {
		say("%s", userError(err))
		return
	}
	say("%s.", capital(fe.Error()))
	switch fe.Kind {
	case failNetwork:
		say("Check that this computer is online and that the address is right.")
	case failTLS:
		say("Footman only fetches calendars over an encrypted connection with a valid certificate.")
	case failAuth:
		if a.Kind != kindCalDAV {
			if google {
				say("Google refused the address. Use the \"Secret address in iCal format\" (see the README), not the public one;")
				say("if you reset it in Google Calendar, copy the new one into the plugin's settings.")
			} else {
				say("The server wants a sign-in. If this is a CalDAV address, set a user name and an app password too.")
			}
			return
		}
		for _, l := range authHelp(host) {
			say("%s", l)
		}
	case failNotFound:
		if a.Kind == kindICS {
			say("Copy the calendar's address again: it may have been reset, or the calendar deleted.")
		} else {
			say("Check the server address. Footman looks for your calendars from it; the server's own help pages give it.")
		}
	case failFormat:
		switch {
		case google && a.Kind == kindCalDAV:
			say("Google's CalDAV needs Google's own sign-in, which this plugin does not support. Use the")
			say("\"Secret address in iCal format\" from Google Calendar's settings instead, with no user name (see the README).")
		case a.Kind == kindICS:
			say("The address should give a calendar file (.ics), not a web page. For Google, use the \"Secret address in")
			say("iCal format\"; for other calendars, look for \"export\", \"subscribe\" or \"iCal\" links. If it is a CalDAV address, set a user name too.")
		}
	}
}

// authHelp is what to try when a CalDAV server refuses the password.
func authHelp(host string) []string {
	switch {
	case strings.HasSuffix(host, "icloud.com"):
		return []string{
			"iCloud needs an app-specific password, not your Apple Account password, and the user name is your Apple Account email:",
			"  sign in at https://account.apple.com, open Sign-In and Security > App-Specific Passwords, and make one.",
		}
	case strings.HasSuffix(host, "fastmail.com"):
		return []string{
			"Fastmail needs an app password with calendar access (CalDAV), and the user name is your Fastmail address:",
			"  Settings > Privacy & Security > Integrations > New app password.",
		}
	case strings.HasSuffix(host, "google.com"):
		return []string{
			"Google's CalDAV needs Google's own sign-in, which this plugin does not support. Use the \"Secret address in",
			"iCal format\" from Google Calendar's settings instead, with no user name (see the README).",
		}
	}
	return []string{
		"Check the user name and password. Nextcloud and most servers with two-step sign-in need an app password",
		"(in Nextcloud: Settings > Security > Devices & sessions > Create new app password).",
	}
}
