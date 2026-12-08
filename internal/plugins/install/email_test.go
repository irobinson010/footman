package install

import (
	"bufio"
	"context"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The real email plugin's manifest goes through the install flow's own parts:
// the questions it asks, the words shown before approval, and the
// FOOTMAN_CONFIG_* variables its program is started with.
func TestRealEmailManifestInstallsThroughTheSettingsFlow(t *testing.T) {
	man, _, err := manifest.Load("../../../plugins/email")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Setup.Command) != 2 || man.Setup.Command[1] != "setup" {
		t.Fatalf("setup = %v", man.Setup.Command)
	}
	if programPath(man) != "bin/email-plugin" {
		t.Errorf("program = %q", programPath(man))
	}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "any address on the internet", "not a fixed list", "Your email address", "Your app password", "kept in your OS keychain", "setup step")

	st := newStore(t)
	var out strings.Builder
	a := &Asker{In: bufio.NewReader(strings.NewReader("kate@example.com\napp-pass-1234\n")), Out: &out}
	if _, err := a.AskSettings(context.Background(), man, st); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "app-pass-1234") {
		t.Error("password echoed")
	}
	cfg, err := config.Load(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	env, err := ConfigEnv(context.Background(), man, cfg.Plugin("email"), st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	if got["FOOTMAN_CONFIG_ADDRESS"] != "kate@example.com" || got["FOOTMAN_CONFIG_PASSWORD"] != "app-pass-1234" || len(got) != 2 {
		t.Errorf("env = %v", got)
	}
}

// A second and third email account go through the same flow: each is asked
// for by its name first, its address and password only when it has a name,
// and the passwords land in the keychain under their own names (ADR-0074).
func TestRealEmailManifestAsksForExtraAccountsOneStepAtATime(t *testing.T) {
	man, _, err := manifest.Load("../../../plugins/email")
	if err != nil {
		t.Fatal(err)
	}
	st := newStore(t)
	var out strings.Builder
	// address, password, first account's name (skipped), second account:
	// name, address, password; third account: skipped; fourth: skipped.
	in := "sam@example.com\nmain-pass\n\nwork\nsam@work.example.com\nwork-pass\n\n\n"
	a := &Asker{In: bufio.NewReader(strings.NewReader(in)), Out: &out}
	stored, err := a.AskSettings(context.Background(), man, st)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "work-pass") || strings.Contains(out.String(), "main-pass") {
		t.Error("a password was echoed")
	}
	if strings.Contains(out.String(), "Email address of the third") || strings.Contains(out.String(), "Email address of the fourth") {
		t.Errorf("a skipped account asked for its address:\n%s", out.String())
	}
	if len(stored) != 2 {
		t.Errorf("stored %v", stored)
	}
	cfg, err := config.Load(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	env, err := ConfigEnv(context.Background(), man, cfg.Plugin("email"), st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	want := map[string]string{
		"FOOTMAN_CONFIG_ADDRESS": "sam@example.com", "FOOTMAN_CONFIG_PASSWORD": "main-pass",
		"FOOTMAN_CONFIG_ACCOUNT2_NAME": "work", "FOOTMAN_CONFIG_ACCOUNT2_ADDRESS": "sam@work.example.com", "FOOTMAN_CONFIG_ACCOUNT2_PASSWORD": "work-pass",
	}
	if len(got) != len(want) {
		t.Errorf("env = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if got["FOOTMAN_CONFIG_ACCOUNT3_NAME"] != "" {
		t.Errorf("a skipped account has settings: %v", got)
	}
}
