package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// childArg makes the test binary act as the plugin, so the plugin host can
// start it like the real thing.
const childArg = "--teams-plugin-child"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString("teams plugin: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func TestManifest(t *testing.T) {
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Tools) != len(toolDefs) {
		t.Fatalf("manifest has %d tools, the plugin lists %d", len(man.Tools), len(toolDefs))
	}
	for _, d := range toolDefs {
		decl, ok := man.Tool(d.Name)
		if !ok || decl.Permission.String() != d.Level {
			t.Errorf("%s: footman.toml declares %+v (found %v), the plugin says %s", d.Name, decl, ok, d.Level)
		}
	}
	p := man.Permissions
	if strings.Join(p.Network, ",") != "graph.microsoft.com,login.microsoftonline.com" ||
		strings.Join(p.Notifications, ",") != "Teams" || strings.Join(p.OpenURLs, ",") != strings.Join(teamsHosts, ",") ||
		len(p.Filesystem.Read)+len(p.Filesystem.Write) != 0 || p.Desktop || p.Events || man.Run.Background {
		t.Errorf("permissions = %+v, run = %+v", p, man.Run)
	}
	if keys := man.PluginKeptKeys(); len(keys) != 1 || keys[0] != "refresh_token" {
		t.Errorf("kept = %v", keys)
	}
	if man.Config["client_id"].Required || !man.Config["client_id"].Offer {
		t.Error("client_id must be optional: the notifications route needs nothing")
	}
}

type hostHooks struct {
	mu      sync.Mutex
	queries []host.NotificationQuery
	opened  []string
	secrets []string
	notices []host.Notice
}

// hostRig loads the real footman.toml through the plugin host, approved,
// with the test binary as the plugin, Microsoft faked, and the core's hooks
// recording what the plugin asked.
func hostRig(t *testing.T, f *fakeMS, inbox []host.InboxMessage, env ...string) (*host.Host, *hostHooks) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	real, err := os.ReadFile("footman.toml")
	if err != nil {
		t.Fatal(err)
	}
	var cmd []string
	for _, c := range []string{exe, childArg, "--graph", f.graph(), "--login", f.srv.URL, "--now", "2026-12-14T09:00:00-05:00", "--tz", "America/New_York", "--no-wait"} {
		cmd = append(cmd, strconv.Quote(c))
	}
	text := strings.Replace(string(real), `command = ["./bin/teams-plugin"]`, "command = ["+strings.Join(cmd, ", ")+"]", 1)
	if text == string(real) {
		t.Fatal("footman.toml no longer has the command line this test replaces")
	}
	dev := filepath.Join(tmp, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "teams"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "teams", "footman.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	hk := &hostHooks{}
	cfg := host.Config{
		DevDir: dev, Enabled: []string{"teams"}, StateDir: filepath.Join(tmp, "state"), CoreVersion: "0.1.0",
		ExtraEnv:     append(env, "GORACE=atexit_sleep_ms=0"),
		Logf:         t.Logf,
		Approve:      func(string, string, []byte) error { return nil },
		StartTimeout: 20 * time.Second, CallTimeout: 20 * time.Second, StopGrace: time.Second,
		Announce: func(n host.Notice) {
			hk.mu.Lock()
			defer hk.mu.Unlock()
			hk.notices = append(hk.notices, n)
		},
		Notifications: func(q host.NotificationQuery) ([]host.InboxMessage, bool) {
			hk.mu.Lock()
			defer hk.mu.Unlock()
			hk.queries = append(hk.queries, q)
			return inbox, true
		},
		OpenURL: func(_ context.Context, _ string, u string) error {
			hk.mu.Lock()
			defer hk.mu.Unlock()
			hk.opened = append(hk.opened, u)
			return nil
		},
		SetSecret: func(_ context.Context, plugin, key, value string) error {
			hk.mu.Lock()
			defer hk.mu.Unlock()
			hk.secrets = append(hk.secrets, plugin+"."+key+"="+value)
			return nil
		},
	}
	h, err := host.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h, hk
}

func hostRun(t *testing.T, h *host.Host, name, args string) plugins.Result {
	t.Helper()
	for _, tl := range h.Tools() {
		if tl.Spec().Name == "teams__"+name {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			res, err := tl.Run(ctx, json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !res.Untrusted {
				t.Errorf("%s: a result not marked untrusted", name)
			}
			return res
		}
	}
	t.Fatalf("no tool %s", name)
	return plugins.Result{}
}

// Both routes through the real host: the notifications the core hands over,
// the meetings from Graph, and the join link opened by the core.
func TestBothRoutesThroughThePluginHost(t *testing.T) {
	f := newFakeMS(t)
	f.seedMeetings()
	inbox := []host.InboxMessage{
		{ID: 2, Source: "Teams", Sender: "Sam Lee", Text: "can you look at the deploy?", At: testNow.Add(-time.Minute)},
		{ID: 1, Source: "Teams", Sender: "Noah mentioned you in General", Text: "@Kate notes", At: testNow.Add(-5 * time.Minute)},
	}
	h, hk := hostRig(t, f, inbox,
		"FOOTMAN_CONFIG_CLIENT_ID="+testClient, "FOOTMAN_CONFIG_TENANT=contoso.onmicrosoft.com",
		"FOOTMAN_CONFIG_REFRESH_TOKEN=rt-0", "FOOTMAN_CONFIG_ALLOW_SENDING=false")
	want := map[string]plugins.Permission{
		"summarize_notifications": plugins.Read, "list_chats": plugins.Read, "meetings": plugins.Read,
		"join_meeting": plugins.Act, "sign_in": plugins.Act, "send_message": plugins.Outward,
	}
	for _, tl := range h.Tools() {
		name := strings.TrimPrefix(tl.Spec().Name, "teams__")
		if lvl, ok := want[name]; ok && (tl.Spec().Permission != lvl || tl.Spec().AlwaysConfirm) {
			t.Errorf("%s: %v, always-confirm %v", name, tl.Spec().Permission, tl.Spec().AlwaysConfirm)
		}
	}

	res := hostRun(t, h, "summarize_notifications", `{}`)
	if res.Text != "2 new Teams notifications. Messages from Sam Lee and Noah mentioned you in General." {
		t.Errorf("summary = %+v", res)
	}
	res = hostRun(t, h, "meetings", `{}`)
	if res.Text != "Teams meetings today: Team sync 9:30 to 10 am, Review with Noah 2 to 3 pm." {
		t.Errorf("meetings = %+v", res)
	}
	res = hostRun(t, h, "join_meeting", `{}`)
	if res.IsError || res.Text != "Opening Team sync (today at 9:30 am) in Teams." {
		t.Errorf("join = %+v", res)
	}
	hk.mu.Lock()
	defer hk.mu.Unlock()
	if len(hk.queries) != 1 || strings.Join(hk.queries[0].Sources, ",") != "Teams" || !hk.queries[0].UnreadOnly {
		t.Errorf("queries = %+v", hk.queries)
	}
	if len(hk.opened) != 1 || hk.opened[0] != joinSync {
		t.Errorf("opened = %v", hk.opened)
	}
	// The renewed refresh token went to the keychain through the core.
	if len(hk.secrets) != 1 || hk.secrets[0] != "teams.refresh_token=rt-1" {
		t.Errorf("secrets = %v", hk.secrets)
	}
}

// "sign in to Teams" through the host: the code comes back at once, and the
// end of the sign-in is told with footman/notify.
func TestSignInThroughThePluginHost(t *testing.T) {
	f := newFakeMS(t)
	f.pending = 1
	h, hk := hostRig(t, f, nil, "FOOTMAN_CONFIG_CLIENT_ID="+testClient, "FOOTMAN_CONFIG_TENANT=contoso.onmicrosoft.com")
	res := hostRun(t, h, "sign_in", `{}`)
	if res.IsError || !strings.Contains(res.Text, "GJ7Q8XMEN") {
		t.Fatalf("sign_in = %+v", res)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		hk.mu.Lock()
		n, s := append([]host.Notice(nil), hk.notices...), append([]string(nil), hk.secrets...)
		hk.mu.Unlock()
		if len(n) == 2 && len(s) == 1 {
			if n[1].Text != "Signed in to Teams as Kate." || !n[1].Speak || s[0] != "teams.refresh_token=rt-1" {
				t.Errorf("notices %+v, secrets %v", n, s)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("notices %+v, secrets %v", n, s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
