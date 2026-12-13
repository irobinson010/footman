package install

import (
	"bufio"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The real calendar plugin's manifest goes through the install flow: the
// calendar address is a secret, a feed needs nothing else, and a second
// calendar (CalDAV) is asked for one step at a time (ADR-0079).
func TestRealCalendarManifestInstallsThroughTheSettingsFlow(t *testing.T) {
	man, _, err := manifest.Load("../../../plugins/calendar")
	if err != nil {
		t.Fatal(err)
	}
	if programPath(man) != "bin/calendar-plugin" || len(man.Setup.Command) != 2 {
		t.Fatalf("program = %q, setup = %v", programPath(man), man.Setup.Command)
	}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "any address on the internet", "Your calendar's address", "kept in your OS keychain", "setup step", "background")

	st := newStore(t)
	var out strings.Builder
	// The feed address; the first calendar's name and CalDAV user name
	// skipped; a second calendar on a CalDAV server; no third or fourth.
	in := "https://calendar.example.com/calendar/ical/secret-token/basic.ics\n\n\n" +
		"work\nhttps://caldav.example.com/\nkate@example.com\nwork-pass\n\n\n"
	a := &Asker{In: bufio.NewReader(strings.NewReader(in)), Out: &out}
	stored, err := a.AskSettings(context.Background(), man, st)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, secret := range []string{"secret-token", "work-pass", "caldav.example.com"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("%q was echoed", secret)
		}
	}
	if len(stored) != 3 {
		t.Errorf("stored %v", stored)
	}
	cfg, err := config.Load(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	env, err := ConfigEnv(context.Background(), man, cfg.Plugin("calendar"), st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	want := map[string]string{
		"FOOTMAN_CONFIG_URL":                    "https://calendar.example.com/calendar/ical/secret-token/basic.ics",
		"FOOTMAN_CONFIG_ACCOUNT2_NAME":          "work",
		"FOOTMAN_CONFIG_ACCOUNT2_URL":           "https://caldav.example.com/",
		"FOOTMAN_CONFIG_ACCOUNT2_USER":          "kate@example.com",
		"FOOTMAN_CONFIG_ACCOUNT2_USER_PASSWORD": "work-pass",
		"FOOTMAN_CONFIG_REMINDERS":              "off",
	}
	if len(got) != len(want) {
		t.Errorf("env = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	raw, err := os.ReadFile(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-token") || strings.Contains(string(raw), "work-pass") {
		t.Error("the feed address was written to config.toml")
	}
}
