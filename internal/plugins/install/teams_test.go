package install

import (
	"bufio"
	"context"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The real Teams plugin's manifest (ADR-0087): the install screen says what
// it reads and opens and that it keeps its own sign-in; Enter at the first
// question leaves only the notifications route, and nothing else is asked.
func TestRealTeamsManifestInstallsThroughTheSettingsFlow(t *testing.T) {
	man, _, err := manifest.Load("../../../plugins/teams")
	if err != nil {
		t.Fatal(err)
	}
	if programPath(man) != "bin/teams-plugin" || len(man.Setup.Command) != 2 {
		t.Fatalf("program = %q, setup = %v", programPath(man), man.Setup.Command)
	}
	if keys := man.PluginKeptKeys(); len(keys) != 1 || keys[0] != "refresh_token" {
		t.Errorf("kept keys = %v", keys)
	}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text,
		"only to: graph.microsoft.com, login.microsoftonline.com",
		"read the notifications Footman keeps from Teams",
		"open pages on teams.microsoft.com, teams.live.com, teams.cloud.microsoft",
		"keeps its own sign-in (refresh_token) in your keychain",
		"send_message: sends something out of your computer for you",
		"join_meeting: changes things on this computer")
	if strings.Contains(text, "refresh_token,") || strings.Contains(text, "It will ask you for: client_id, refresh_token") {
		t.Errorf("the refresh token is asked for:\n%s", text)
	}

	ctx := context.Background()
	st := newStore(t)
	var out strings.Builder
	a := &Asker{In: bufio.NewReader(strings.NewReader("\n")), Out: &out}
	if stored, err := a.AskSettings(ctx, man, st); err != nil || len(stored) != 0 {
		t.Fatalf("notifications only: %v, %v\n%s", stored, err, out.String())
	}
	if strings.Contains(out.String(), "tenant") || strings.Contains(out.String(), "send Teams chat") {
		t.Errorf("Graph questions asked with no client ID:\n%s", out.String())
	}

	// With a client ID, in name order: sending allowed, no teams to follow,
	// and the tenant (Enter keeps organizations).
	st = newStore(t)
	out.Reset()
	a = &Asker{In: bufio.NewReader(strings.NewReader("00000000-1111-2222-3333-444444444444\nyes\nnone\n\n")), Out: &out}
	if _, err := a.AskSettings(ctx, man, st); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, err := config.Load(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	env, err := ConfigEnv(ctx, man, cfg.Plugin("teams"), st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	want := map[string]string{
		"FOOTMAN_CONFIG_CLIENT_ID":     "00000000-1111-2222-3333-444444444444",
		"FOOTMAN_CONFIG_TENANT":        "organizations",
		"FOOTMAN_CONFIG_FOLLOW":        `["none"]`,
		"FOOTMAN_CONFIG_ALLOW_SENDING": "true",
	}
	if len(got) != len(want) {
		t.Errorf("env = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}
