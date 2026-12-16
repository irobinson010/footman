package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupOpts(f *fakeMS) options {
	return options{graph: f.graph(), login: f.srv.URL, now: func() time.Time { return testNow }, loc: time.UTC,
		sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }}
}

// Setup signs in with a code in the terminal, leaves the refresh token for
// the install flow, and checks chats and the calendar.
func TestSetupSignsInAndKeepsTheSignIn(t *testing.T) {
	f := newFakeMS(t)
	f.seedChats()
	f.pending = 2
	path := filepath.Join(t.TempDir(), ".footman-setup-secrets.json")
	var out strings.Builder
	st := Settings{ClientID: testClient, Tenant: "contoso.onmicrosoft.com"}
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader(""), &out, path); err != nil {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	for _, s := range []string{
		"open https://microsoft.com/devicelogin and enter the code: GJ7Q8XMEN",
		"Signed in as Kate.", "The sign-in is kept in your keychain.",
		"Chats: OK", "Calendar: OK", "Teams is ready.",
	} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("setup output lacks %q:\n%s", s, out.String())
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"refresh_token":"rt-1"}` {
		t.Errorf("secrets file = %s", b)
	}
	if strings.Contains(out.String(), "rt-1") {
		t.Error("the refresh token was printed")
	}
}

// A tenant that blocks device code sign-in is not a failed setup: the
// notifications route still works, and setup says so.
func TestSetupWithABlockingTenant(t *testing.T) {
	f := newFakeMS(t)
	f.codeError = map[string]any{"error": "invalid_request", "error_codes": []int{53003},
		"error_description": "AADSTS53003: Access has been blocked by Conditional Access policies."}
	var out strings.Builder
	st := Settings{ClientID: testClient, Tenant: "contoso.onmicrosoft.com"}
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader(""), &out, ""); err != nil {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Conditional Access") || !strings.Contains(out.String(), "summarize my Teams notifications") {
		t.Errorf("output:\n%s", out.String())
	}

	// Graph refusing the calendar after sign-in is a block too.
	f = newFakeMS(t)
	f.seedChats()
	f.forbid = []string{"/me/calendarView"}
	out.Reset()
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader(""), &out, ""); err != nil {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	for _, s := range []string{"Chats: OK", "Calendar: Your organization does not let this app read calendar", "blocks part of Microsoft Graph", "could not be kept"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, out.String())
		}
	}
}

func TestSetupProblems(t *testing.T) {
	f := newFakeMS(t)
	var out strings.Builder
	// No client ID: the notifications route only, and that is fine.
	if err := runSetup(context.Background(), Settings{Tenant: "organizations"}, nil, setupOpts(f), strings.NewReader(""), &out, ""); err != nil ||
		!strings.Contains(out.String(), "only the notifications route is on") {
		t.Errorf("no client: %v\n%s", err, out.String())
	}
	// A client ID the tenant does not know needs fixing.
	out.Reset()
	st := Settings{ClientID: "99999999-1111-2222-3333-444444444444", Tenant: "contoso.onmicrosoft.com"}
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader(""), &out, ""); err == nil ||
		!strings.Contains(out.String(), "not an app in your organization") {
		t.Errorf("unknown client: %v\n%s", err, out.String())
	}
	// A code nobody entered.
	out.Reset()
	f.pollError = map[string]any{"error": "expired_token"}
	st.ClientID = testClient
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader(""), &out, ""); err == nil ||
		!strings.Contains(out.String(), "expired before it was used") {
		t.Errorf("expired: %v\n%s", err, out.String())
	}
	// Bad settings.
	out.Reset()
	if err := runSetup(context.Background(), st, errBadTest, setupOpts(f), strings.NewReader(""), &out, ""); err == nil ||
		!strings.Contains(out.String(), "tenant is not right") {
		t.Errorf("bad settings: %v\n%s", err, out.String())
	}
}

// Already signed in: Enter keeps the sign-in (a renewed token is still
// kept) and checks it.
func TestSetupAlreadySignedIn(t *testing.T) {
	f := newFakeMS(t)
	f.seedChats()
	path := filepath.Join(t.TempDir(), "s.json")
	var out strings.Builder
	st := Settings{ClientID: testClient, Tenant: "contoso.onmicrosoft.com", RefreshToken: "rt-0"}
	if err := runSetup(context.Background(), st, nil, setupOpts(f), strings.NewReader("\n"), &out, path); err != nil {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "already signed in as Kate") || strings.Contains(out.String(), "enter the code") {
		t.Errorf("output:\n%s", out.String())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != `{"refresh_token":"rt-1"}` {
		t.Errorf("renewed token kept: %s, %v", b, err)
	}
}
