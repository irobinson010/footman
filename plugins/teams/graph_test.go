package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The chat list comes in pages; every page is read, newest first.
func TestChatListPages(t *testing.T) {
	r := newRig(t, nil)
	r.ms.seedChats()
	r.ms.lock(func() { r.ms.pageSize = 1 })
	chats, err := r.app.t.listChats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range chats {
		names = append(names, c.name)
	}
	// The hidden chat is left out; Noah's chat is named by its members,
	// because its latest message is Kate's own.
	if strings.Join(names, ", ") != "Sam Lee, Contoso launch, Noah" {
		t.Errorf("chats = %v", names)
	}
	r.ms.lock(func() {
		pages := 0
		for _, q := range r.ms.requests {
			if q == "GET /v1.0/me/chats" {
				pages++
			}
		}
		if pages != 4 {
			t.Errorf("%d pages asked for, want 4", pages)
		}
	})
}

// A next link that leaves Microsoft Graph is not followed: the bearer token
// would go with it.
func TestNextLinkOutsideGraphIsNotFollowed(t *testing.T) {
	var elsewhere int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere++
		writeJSON(w, http.StatusOK, map[string]any{"value": []any{map[string]any{"id": "x"}}})
	}))
	t.Cleanup(other.Close)
	gr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"value": []any{map[string]any{"id": "a"}}, "@odata.nextLink": other.URL + "/v1.0/me/chats?page=2"})
	}))
	t.Cleanup(gr.Close)
	a := &auth{clientID: testClient, now: time.Now, tokens: map[string]access{"s": {token: "at", expiry: time.Now().Add(time.Hour)}}}
	g := &graph{base: gr.URL + "/v1.0", hc: httpClient(), auth: a, sleep: sleepCtx}
	n := 0
	if err := g.list(context.Background(), "/me/chats", "s", nil, 50, func(json.RawMessage) bool { n++; return true }); err != nil {
		t.Fatal(err)
	}
	if n != 1 || elsewhere != 0 {
		t.Errorf("items %d, requests elsewhere %d", n, elsewhere)
	}
}

// 429 Too Many Requests with Retry-After: the plugin waits as long as it is
// told and asks again.
func TestThrottlingWaitsForRetryAfter(t *testing.T) {
	r := newRig(t, nil)
	r.ms.seedChats()
	r.ms.lock(func() { r.ms.throttle["/me/chats"] = 2 })
	res := r.call("list_chats", `{}`)
	if res.Err || !strings.HasPrefix(res.Text, "1 unread Teams chat: Sam Lee") {
		t.Fatalf("list_chats = %+v", res)
	}
	if w := r.waits(); len(w) != 2 || w[0] != 2*time.Second || w[1] != 2*time.Second {
		t.Errorf("waits = %v", w)
	}
}

// A wait longer than half a minute is not sat through: the owner is told.
func TestThrottlingTooLongIsTold(t *testing.T) {
	r := newRig(t, nil)
	r.ms.seedChats()
	r.ms.lock(func() { r.ms.throttle["/me/chats"], r.ms.retryAfter = 1, "120" })
	res := r.call("list_chats", `{}`)
	if !res.Err || !strings.Contains(res.Text, "wait 120 seconds") {
		t.Errorf("list_chats = %+v", res)
	}
	if w := r.waits(); len(w) != 0 {
		t.Errorf("waited %v", w)
	}
}

// With no Retry-After the waits double, and the fourth refusal is the end.
func TestThrottlingWithoutRetryAfterBacksOff(t *testing.T) {
	r := newRig(t, nil)
	r.ms.seedChats()
	r.ms.lock(func() { r.ms.throttle["/me/chats"], r.ms.retryAfter = 10, "" })
	res := r.call("list_chats", `{}`)
	if !res.Err || !strings.Contains(res.Text, "Microsoft is busy") {
		t.Errorf("list_chats = %+v", res)
	}
	if w := r.waits(); len(w) != 3 || w[0] != time.Second || w[1] != 2*time.Second || w[2] != 4*time.Second {
		t.Errorf("waits = %v", w)
	}
}

func TestRetryAfterForms(t *testing.T) {
	now := time.Date(2026, 12, 14, 14, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"":                              0,
		"7":                             7 * time.Second,
		"-3":                            0,
		"soon":                          0,
		"Mon, 14 Dec 2026 14:00:30 GMT": 30 * time.Second,
		"Mon, 14 Dec 2026 13:59:00 GMT": 0,
	} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

// A tenant that blocks Graph for chats is told so, with the way to the
// notifications.
func TestForbiddenPointsToTheNotifications(t *testing.T) {
	r := newRig(t, nil)
	r.ms.lock(func() { r.ms.forbid = []string{"/me/chats", "/me/calendarView"} })
	for _, tool := range []string{"list_chats", "meetings", "next_meeting"} {
		res := r.call(tool, `{}`)
		if !res.Err || !strings.Contains(res.Text, "does not let this app read") || !strings.Contains(res.Text, "summarize my Teams notifications") {
			t.Errorf("%s = %+v", tool, res)
		}
	}
	var ge *graphError
	err := r.app.t.g.get(context.Background(), "/me/chats", scopeBase, nil)
	if !errors.As(err, &ge) || ge.Status != http.StatusForbidden || ge.Code != "Forbidden" {
		t.Errorf("err = %v", err)
	}
}

// The plugin never follows a redirect: a token is sent only to the address
// asked.
func TestNoRedirects(t *testing.T) {
	var hops int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hops++ }))
	t.Cleanup(target.Close)
	gr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(gr.Close)
	a := &auth{clientID: testClient, now: time.Now, tokens: map[string]access{"s": {token: "at", expiry: time.Now().Add(time.Hour)}}}
	g := &graph{base: gr.URL, hc: httpClient(), auth: a, sleep: sleepCtx}
	if err := g.get(context.Background(), "/me", "s", nil); err == nil {
		t.Error("a redirect was taken as an answer")
	}
	if hops != 0 {
		t.Error("the redirect was followed")
	}
}
