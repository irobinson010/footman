package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins/host"
)

// callCore makes the fixture call a footman/* method from inside the tool
// named tool (core, declared at the level the manifest gives it).
func callCore(t *testing.T, h *host.Host, tool, method, params string) string {
	t.Helper()
	args, err := json.Marshal(map[string]any{"method": method, "params": json.RawMessage(params)})
	if err != nil {
		t.Fatal(err)
	}
	return result(t, h, tool, string(args))
}

type inboxFake struct {
	mu    sync.Mutex
	on    bool
	msgs  []host.InboxMessage
	asked []host.NotificationQuery
}

func (f *inboxFake) list(q host.NotificationQuery) ([]host.InboxMessage, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, q)
	var out []host.InboxMessage
	for _, m := range f.msgs {
		for _, s := range q.Sources {
			if strings.EqualFold(m.Source, s) {
				out = append(out, m)
			}
		}
	}
	return out, f.on
}

func (f *inboxFake) queries() []host.NotificationQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]host.NotificationQuery(nil), f.asked...)
}

// The three extensions of ADR-0087 are announced only when the core offers
// them and the manifest asks for them.
func TestInboxOpenAndSecretExtensionsAreAnnouncedOnlyWhenAskedFor(t *testing.T) {
	hooks := func(c *host.Config) {
		c.Notifications = (&inboxFake{}).list
		c.OpenURL = func(context.Context, string, string) error { return nil }
		c.SetSecret = func(context.Context, string, string, string) error { return nil }
	}
	_, h := extRig(t, "", hooks)
	if got := result(t, h, "extensions", `{}`); got != "" {
		t.Errorf("a manifest that asks for nothing was offered %q", got)
	}
	for _, m := range []string{host.MethodNotifications, host.MethodOpenURL, host.MethodSecretsSet} {
		if got := callCore(t, h, "core", m, `{}`); !strings.HasPrefix(got, "error -32001") {
			t.Errorf("%s without the manifest's say = %q, want -32001", m, got)
		}
	}

	asks := "[permissions]\nnotifications = [\"Teams\"]\nopen_urls = [\"teams.microsoft.com\"]\n" +
		"[config.refresh_token]\ntype = \"secret\"\n"
	_, h = extRig(t, asks, nil)
	if got := result(t, h, "extensions", `{}`); got != "" {
		t.Errorf("a core with no hooks announced %q", got)
	}
	_, h = extRig(t, asks, hooks)
	want := "footman/notifications.list,footman/open_url,footman/secrets.set"
	if got := result(t, h, "extensions", `{}`); got != want {
		t.Errorf("announced %q, want %q", got, want)
	}
}

func TestNotificationsListGivesOnlyTheManifestsSources(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	box := &inboxFake{on: true, msgs: []host.InboxMessage{
		{ID: 2, Source: "Teams", App: "Brave", Sender: "Sam Lee", Text: "can you look at the deploy?", At: at},
		{ID: 1, Source: "Signal", App: "Signal", Sender: "Kate", Text: "not for the Teams plugin", At: at},
	}}
	_, h := extRig(t, "[permissions]\nnotifications = [\"Teams\"]\n", func(c *host.Config) { c.Notifications = box.list })

	got := callCore(t, h, "core", host.MethodNotifications, `{"unread_only":true,"limit":500,"mark_read":true}`)
	var ans struct {
		Enabled  bool                `json:"enabled"`
		Messages []host.InboxMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(got), &ans); err != nil {
		t.Fatalf("answer %q: %v", got, err)
	}
	if !ans.Enabled || len(ans.Messages) != 1 || ans.Messages[0].Sender != "Sam Lee" || !ans.Messages[0].At.Equal(at) {
		t.Fatalf("answer = %+v", ans)
	}
	q := box.queries()
	if len(q) != 1 || q[0].Plugin != "mail" || len(q[0].Sources) != 1 || q[0].Sources[0] != "Teams" ||
		!q[0].UnreadOnly || !q[0].MarkRead || q[0].Limit != 50 {
		t.Errorf("query = %+v, want Teams only, unread, marked read, at most 50", q)
	}

	// Asking for the source by another case is the manifest's source.
	if got := callCore(t, h, "core", host.MethodNotifications, `{"source":"teams"}`); !strings.Contains(got, "Sam Lee") {
		t.Errorf("source teams = %q", got)
	}
	// Another source is refused, and the inbox is not asked.
	n := len(box.queries())
	if got := callCore(t, h, "core", host.MethodNotifications, `{"source":"Signal"}`); !strings.HasPrefix(got, "error -32001") {
		t.Errorf("source Signal = %q, want -32001", got)
	}
	if len(box.queries()) != n {
		t.Error("the inbox was asked for a source the manifest does not name")
	}
	if got := callCore(t, h, "core", host.MethodNotifications, `{"limit":"lots"}`); !strings.HasPrefix(got, "error -32602") {
		t.Errorf("bad params = %q, want -32602", got)
	}

	// With the inbox off the answer says so, with no messages.
	box.mu.Lock()
	box.on, box.msgs = false, nil
	box.mu.Unlock()
	if got := callCore(t, h, "core", host.MethodNotifications, `{}`); got != `{"enabled":false,"messages":[]}` {
		t.Errorf("inbox off = %q", got)
	}
}

const openTools = `
[[tools]]
name = "core"
permission = "act"
[[tools]]
name = "echo"
permission = "read"
`

func TestOpenURLOnlyDuringAnActCallAndOnlyTheManifestsHosts(t *testing.T) {
	var mu sync.Mutex
	var opened []string
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	later := func() {
		mu.Lock()
		now = now.Add(time.Minute)
		mu.Unlock()
	}
	r := newRig(t)
	r.installedWith("mail", openTools+"[permissions]\nopen_urls = [\"teams.microsoft.com\"]\n")
	h := approvedHost(r, func(c *host.Config) {
		c.Now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		c.OpenURL = func(_ context.Context, plugin, u string) error {
			mu.Lock()
			defer mu.Unlock()
			if u == "https://teams.microsoft.com/broken" {
				return errors.New("no browser")
			}
			opened = append(opened, plugin+" "+u)
			return nil
		}
	})
	r.load(h)

	join := "https://teams.microsoft.com/l/meetup-join/19%3ameeting_abc%40thread.v2/0?context=x"
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"`+join+`"}`); got != `{"opened":true}` {
		t.Fatalf("open = %q", got)
	}
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"https://eu.teams.microsoft.com/l/x"}`); got != `{"opened":true}` {
		t.Errorf("a subdomain = %q", got)
	}
	for _, bad := range []string{
		"http://teams.microsoft.com/l/x",          // not https
		"https://teams.microsoft.com.example.com", // another host
		"https://evil.example.com/teams.microsoft.com",
		"https://kate@teams.microsoft.com/l/x", // a user name
		"https://teams.microsoft.com:8443/l/x", // another port
		"javascript:alert(1)",
		"https://teams.microsoft.com/l/x y",
	} {
		args, err := json.Marshal(map[string]string{"url": bad})
		if err != nil {
			t.Fatal(err)
		}
		if got := callCore(t, h, "core", host.MethodOpenURL, string(args)); !strings.HasPrefix(got, "error -32001") {
			t.Errorf("open %q = %q, want -32001", bad, got)
		}
	}
	// A failure of the browser is an answer, not an error.
	later()
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"https://teams.microsoft.com/broken"}`); got != `{"opened":false}` {
		t.Errorf("broken = %q", got)
	}
	// The rate limit: two a minute.
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"`+join+`"}`); got != `{"opened":true}` {
		t.Errorf("a second open in the minute = %q", got)
	}
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"`+join+`"}`); !strings.HasPrefix(got, "error -32001") {
		t.Errorf("a fourth open in a minute = %q, want -32001", got)
	}
	mu.Lock()
	n := len(opened)
	mu.Unlock()
	if n != 3 || !strings.HasPrefix(opened[0], "mail https://teams.microsoft.com/l/meetup-join/") {
		t.Errorf("opened = %v", opened)
	}
	if strings.Contains(r.journal(), "meetup-join") {
		t.Errorf("the journal holds the address:\n%s", r.journal())
	}
}

func TestOpenURLIsRefusedOutsideAnActCall(t *testing.T) {
	r := newRig(t)
	r.installedWith("mail", "[[tools]]\nname = \"core\"\npermission = \"read\"\n[permissions]\nopen_urls = [\"teams.microsoft.com\"]\n")
	h := approvedHost(r, func(c *host.Config) {
		c.OpenURL = func(context.Context, string, string) error {
			t.Error("a page was opened from a read")
			return nil
		}
	})
	r.load(h)
	if got := callCore(t, h, "core", host.MethodOpenURL, `{"url":"https://teams.microsoft.com/l/x"}`); !strings.HasPrefix(got, "error -32001") ||
		!strings.Contains(got, "tool calls that changes things") {
		t.Errorf("open from a read = %q, want -32001", got)
	}
}

func TestSecretsSetWritesOnlyThePluginsOwnKeptSecrets(t *testing.T) {
	type set struct{ plugin, key, value string }
	var mu sync.Mutex
	var stored []set
	r := newRig(t)
	r.installedWith("mail", "[config.refresh_token]\ntype = \"secret\"\n"+
		"[config.password]\ntype = \"secret\"\nrequired = true\n"+
		"[config.host]\ntype = \"string\"\n")
	h := approvedHost(r, func(c *host.Config) {
		c.EnvFor = nil
		c.ExtraEnv = append(c.ExtraEnv, "FOOTMAN_CONFIG_PASSWORD=pw")
		c.SetSecret = func(_ context.Context, plugin, key, value string) error {
			mu.Lock()
			defer mu.Unlock()
			if value == "fail" {
				return errors.New("keychain locked")
			}
			stored = append(stored, set{plugin, key, value})
			return nil
		}
	})
	r.load(h)

	if got := callCore(t, h, "core", host.MethodSecretsSet, `{"key":"refresh_token","value":"0.AAA-token"}`); got != `{"stored":true}` {
		t.Fatalf("set = %q", got)
	}
	for _, bad := range []struct{ params, code string }{
		{`{"key":"password","value":"x"}`, "-32001"},     // asked of the owner
		{`{"key":"host","value":"x"}`, "-32001"},         // not a secret
		{`{"key":"claude","value":"x"}`, "-32001"},       // not its own
		{`{"key":"refresh_token","value":""}`, "-32602"}, // empty
		{`{"key":"refresh_token","value":"a\nb"}`, "-32602"},
		{`{"key":"refresh_token","value":"fail"}`, "-32001"},
		{`{}`, "-32602"},
	} {
		if got := callCore(t, h, "core", host.MethodSecretsSet, bad.params); !strings.HasPrefix(got, "error "+bad.code) {
			t.Errorf("set %s = %q, want %s", bad.params, got, bad.code)
		}
	}
	mu.Lock()
	if len(stored) != 1 || stored[0] != (set{"mail", "refresh_token", "0.AAA-token"}) {
		t.Errorf("stored = %+v", stored)
	}
	mu.Unlock()
	if strings.Contains(r.journal(), "0.AAA-token") {
		t.Errorf("the journal holds the secret:\n%s", r.journal())
	}

	// The next start of the process in this run gets the new value.
	if _, err := run(t, h, "mail__crash", `{}`); err == nil {
		t.Fatal("crash did not fail the call")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := run(t, h, "mail__env", `{"name":"FOOTMAN_CONFIG_REFRESH_TOKEN"}`)
		if err == nil {
			if res.Text != "0.AAA-token" {
				t.Errorf("after a restart the plugin has %q", res.Text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the plugin did not start again: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
