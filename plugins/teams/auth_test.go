package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The device code flow: the code is asked for with the read scopes, the poll
// waits while the owner has not signed in yet, slows down when told, and
// keeps the tokens; the refresh token goes to the keychain through the core.
func TestDeviceCodeSignIn(t *testing.T) {
	r := newRig(t, func(s *Settings) { s.RefreshToken = "" })
	r.ms.lock(func() { r.ms.pending, r.ms.slowDown = 3, true })
	a := r.app.auth
	ctx := context.Background()
	if a.signedIn() {
		t.Fatal("signed in before signing in")
	}
	dc, err := a.startDeviceCode(ctx, r.app.s.signInScopes())
	if err != nil {
		t.Fatal(err)
	}
	if dc.UserCode != "GJ7Q8XMEN" || dc.page() != "microsoft.com/devicelogin" || dc.Interval != 5 {
		t.Errorf("device code = %+v, page %q", dc, dc.page())
	}
	if err := a.waitDeviceCode(ctx, dc, r.app.s.signInScopes(), r.app.sleep); err != nil {
		t.Fatal(err)
	}
	// slow_down adds five seconds to every later wait.
	w := r.waits()
	if len(w) != 4 || w[0] != 5*time.Second || w[1] != 10*time.Second || w[3] != 10*time.Second {
		t.Errorf("waits = %v", w)
	}
	if !a.signedIn() || a.who().Name != "Kate" || a.who().ID != kateID {
		t.Errorf("who = %+v", a.who())
	}
	if got := r.core.snapshot().secrets; len(got) != 1 || got[0] != "refresh_token=rt-1" {
		t.Errorf("kept = %v", got)
	}
	r.ms.lock(func() {
		if r.ms.scopes[0] != "openid offline_access Chat.Read Calendars.Read" {
			t.Errorf("scopes = %q", r.ms.scopes[0])
		}
	})
	// The access token from the sign-in is used without a refresh.
	if res := r.call("list_chats", `{}`); res.Err {
		t.Errorf("list_chats: %s", res.Text)
	}
	r.ms.lock(func() {
		if r.ms.refreshes != 0 {
			t.Errorf("%d refreshes after a fresh sign-in", r.ms.refreshes)
		}
	})
	if strings.Contains(r.logs.String(), "rt-1") || strings.Contains(r.logs.String(), "at-1") {
		t.Errorf("a token reached the log:\n%s", r.logs)
	}
}

func TestDeviceCodeEndings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  map[string]any
		want    error
		text    string
		blocked bool
	}{
		{"expired", map[string]any{"error": "expired_token"}, errExpired, "expired before it was used", false},
		{"declined", map[string]any{"error": "authorization_declined"}, errDeclined, "declined", false},
		{"conditional access", map[string]any{"error": "invalid_grant", "error_codes": []int{53003},
			"error_description": "AADSTS53003: Access has been blocked by Conditional Access policies."}, nil, "Conditional Access", true},
		{"admin consent", map[string]any{"error": "invalid_grant", "error_description": "AADSTS90094: Admin consent is required."}, nil, "administrator", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, func(s *Settings) { s.RefreshToken = "" })
			r.ms.lock(func() { r.ms.pollError = tc.answer })
			ctx := context.Background()
			dc, err := r.app.auth.startDeviceCode(ctx, scopeBase)
			if err != nil {
				t.Fatal(err)
			}
			err = r.app.auth.waitDeviceCode(ctx, dc, scopeBase, r.app.sleep)
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			text, blocked := explain(err, "Teams")
			if !strings.Contains(text, tc.text) || blocked != tc.blocked {
				t.Errorf("explain = %q, blocked %v", text, blocked)
			}
			if blocked && !strings.Contains(text, "summarize my Teams notifications") {
				t.Errorf("a blocked tenant is not pointed to the notifications: %q", text)
			}
			if r.app.auth.signedIn() {
				t.Error("signed in after a failed sign-in")
			}
		})
	}
}

// A tenant whose policy refuses device code sign-in says so when the code
// is asked for.
func TestDeviceCodeRefusedByTheTenant(t *testing.T) {
	r := newRig(t, func(s *Settings) { s.RefreshToken = "" })
	r.ms.lock(func() {
		r.ms.codeError = map[string]any{"error": "invalid_request", "error_codes": []int{50097},
			"error_description": "AADSTS50097: Device authentication is required."}
	})
	res := r.call("sign_in", `{}`)
	if !res.Err || !strings.Contains(res.Text, "Conditional Access") || !strings.Contains(res.Text, "notifications") {
		t.Errorf("sign_in = %+v", res)
	}
}

// The refresh token is redeemed once for an access token, which is reused;
// the rotated refresh token is kept; an expired access token (401) is
// renewed once.
func TestTokenRefreshAndRotation(t *testing.T) {
	r := newRig(t, nil)
	r.ms.seedChats()
	for range 2 {
		if res := r.call("list_chats", `{}`); res.Err {
			t.Fatalf("list_chats: %s", res.Text)
		}
		r.app.t.mu.Lock()
		r.app.t.chats = nil // no cache: ask Graph again
		r.app.t.mu.Unlock()
	}
	r.ms.lock(func() {
		if r.ms.refreshes != 1 {
			t.Errorf("%d refreshes for two questions, want 1", r.ms.refreshes)
		}
	})
	if got := r.core.snapshot().secrets; len(got) != 1 || got[0] != "refresh_token=rt-1" {
		t.Errorf("kept = %v", got)
	}

	// Graph refuses the access token: one renewal, with the rotated token.
	r.ms.lock(func() { r.ms.revoked = true })
	if res := r.call("list_chats", `{}`); res.Err {
		t.Fatalf("after a 401: %s", res.Text)
	}
	r.ms.lock(func() {
		if r.ms.refreshes != 2 {
			t.Errorf("%d refreshes, want 2", r.ms.refreshes)
		}
	})
	if got := r.core.snapshot().secrets; len(got) != 2 || got[1] != "refresh_token=rt-2" {
		t.Errorf("kept = %v", got)
	}
}

func TestExpiredSignInAndNoSignIn(t *testing.T) {
	r := newRig(t, func(s *Settings) { s.RefreshToken = "rt-revoked" })
	res := r.call("list_chats", `{}`)
	if !res.Err || !strings.Contains(res.Text, `say "sign in to Teams"`) && !strings.Contains(res.Text, `Say "sign in to Teams"`) {
		t.Errorf("revoked = %+v", res)
	}
	r = newRig(t, func(s *Settings) { s.RefreshToken = "" })
	if res := r.call("meetings", `{}`); !res.Err || !strings.Contains(res.Text, "not signed in to Teams") {
		t.Errorf("not signed in = %+v", res)
	}
	// With no client ID only the notifications route is offered.
	r = newRig(t, func(s *Settings) { s.ClientID = "" })
	if res := r.call("list_chats", `{}`); !res.Err || !strings.Contains(res.Text, "no client_id") || !strings.Contains(res.Text, "summarize my Teams notifications") {
		t.Errorf("no client = %+v", res)
	}
}

func TestParseIDToken(t *testing.T) {
	if id, ok := parseIDToken(idToken(noahID, "Noah")); !ok || id.ID != noahID || id.Name != "Noah" {
		t.Errorf("id = %+v, %v", id, ok)
	}
	for _, bad := range []string{"", "a.b", "a.!!!.c", "a." + "e30" + ".c"} {
		if _, ok := parseIDToken(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestSettings(t *testing.T) {
	env := map[string]string{
		"FOOTMAN_CONFIG_CLIENT_ID":     testClient,
		"FOOTMAN_CONFIG_FOLLOW":        `["Contoso Team/General", "Design", "none"]`,
		"FOOTMAN_CONFIG_ALLOW_SENDING": "true",
	}
	s, err := loadSettings(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if s.Tenant != "organizations" || len(s.Follow) != 2 || s.Follow[0] != (follow{"Contoso Team", "General"}) || !s.AllowSending {
		t.Errorf("settings = %+v", s)
	}
	if !strings.Contains(s.readScopes(), "ChannelMessage.Read.All") || strings.Contains(s.readScopes(), "ChatMessage.Send") ||
		!strings.Contains(s.signInScopes(), "ChatMessage.Send") {
		t.Errorf("scopes: read %q, sign-in %q", s.readScopes(), s.signInScopes())
	}
	env = map[string]string{"FOOTMAN_CONFIG_CLIENT_ID": "not-an-id", "FOOTMAN_CONFIG_TENANT": "../evil"}
	if _, err := loadSettings(func(k string) string { return env[k] }); err == nil ||
		!strings.Contains(err.Error(), "client_id") || !strings.Contains(err.Error(), "tenant") {
		t.Errorf("bad settings: %v", err)
	}
	// No Graph settings at all is the notifications route, not an error.
	if s, err := loadSettings(func(string) string { return "" }); err != nil || s.graphOn() || s.readScopes() != scopeBase {
		t.Errorf("empty: %+v, %v", s, err)
	}
}
