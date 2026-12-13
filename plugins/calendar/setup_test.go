package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupOutput(t *testing.T, env map[string]string) (string, error) {
	t.Helper()
	now, ny := testNow(t)
	getenv := envOf(env)
	st, stErr := loadSettings(getenv)
	var out strings.Builder
	err := runSetup(context.Background(), loadAccounts(getenv), st, stErr, ny, func() time.Time { return now }, nil, &out)
	return out.String(), err
}

func mustContain(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing %q in:\n%s", p, text)
		}
	}
}

func TestSetupFeed(t *testing.T) {
	feed := newICSServer(t, "personal.ics")
	out, err := setupOutput(t, map[string]string{"FOOTMAN_CONFIG_URL": feed.url()})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustContain(t, out, "Checking your calendar.", "Reading the calendar feed from 127.0.0.1", `OK: the feed ("Kate Personal") has 10 events.`, "All set.")
	if strings.Contains(out, "secret-token") {
		t.Errorf("the secret address was shown:\n%s", out)
	}
}

func TestSetupCalDAVAndReminders(t *testing.T) {
	d := workServer(t)
	out, err := setupOutput(t, map[string]string{
		"FOOTMAN_CONFIG_URL": d.url("/"), "FOOTMAN_CONFIG_ACCOUNT1_USER": davUser, "FOOTMAN_CONFIG_ACCOUNT1_USER_PASSWORD": davPass,
		"FOOTMAN_CONFIG_REMINDERS": "10m",
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustContain(t, out, "Signing in to the CalDAV server 127.0.0.1 as kate@example.com", "OK: 2 calendars: Home, Work", "Reading the coming week's events: OK",
		"Reminders are on: Footman will say each event 10 minutes before it starts.")
	if strings.Contains(out, davPass) {
		t.Error("the password was shown")
	}
}

func TestSetupExplainsProblems(t *testing.T) {
	d := workServer(t)
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html><html>Sign in</html>"))
	}))
	defer html.Close()
	out, err := setupOutput(t, map[string]string{
		"FOOTMAN_CONFIG_URL":                    d.url("/"),
		"FOOTMAN_CONFIG_ACCOUNT1_NAME":          "work",
		"FOOTMAN_CONFIG_ACCOUNT1_USER":          davUser,
		"FOOTMAN_CONFIG_ACCOUNT1_USER_PASSWORD": "wrong",
		"FOOTMAN_CONFIG_ACCOUNT2_NAME":          "personal",
		"FOOTMAN_CONFIG_ACCOUNT2_URL":           html.URL + "/page",
		"FOOTMAN_CONFIG_ACCOUNT2_USER":          "none",
		"FOOTMAN_CONFIG_ACCOUNT2_USER_PASSWORD": "none",
		"FOOTMAN_CONFIG_ACCOUNT3_NAME":          "family",
		"FOOTMAN_CONFIG_ACCOUNT3_URL":           html.URL + "/page",
		"FOOTMAN_CONFIG_ACCOUNT3_USER":          "kate",
		"FOOTMAN_CONFIG_ACCOUNT3_USER_PASSWORD": "pw",
	})
	if !errors.Is(err, errSetupFailed) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	mustContain(t, out,
		`=== Calendar "work" ===`, "did not accept the user name and password", "app password",
		`=== Calendar "personal" ===`, "is not a calendar", "should give a calendar file (.ics), not a web page",
		`=== Calendar "family" ===`, "it is not a CalDAV server",
		"work: NOT ready", "personal: NOT ready", "family: NOT ready", "Not every calendar is ready")
	if strings.Contains(out, "wrong") {
		t.Errorf("the password was shown:\n%s", out)
	}
}

func TestSetupWithNothingSet(t *testing.T) {
	out, err := setupOutput(t, map[string]string{"FOOTMAN_CONFIG_REMINDERS": "soon"})
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, `reminders "soon" is not off`) {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = setupOutput(t, map[string]string{})
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, "no calendar address is set") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestAuthHelpNamesTheProvider(t *testing.T) {
	for host, want := range map[string]string{
		"caldav.icloud.com":   "app-specific password",
		"caldav.fastmail.com": "Integrations",
		"apidata.google.com":  "Secret address in",
		"cloud.example.org":   "Nextcloud",
	} {
		if got := strings.Join(authHelp(host), " "); !strings.Contains(got, want) {
			t.Errorf("%s: %s", host, got)
		}
	}
}
