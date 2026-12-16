package install

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/registry"
)

const mailManifest = `[plugin]
id = "mail"
name = "Mail"
version = "1.0.0"
[run]
command = ["x"]
[config]
folders = { type = "string-list", required = true, prompt = "Folders to watch" }
host    = { type = "string", required = true, prompt = "Your mail server" }
port    = { type = "int", required = true, default = 993 }
tls     = { type = "bool", required = true, default = true }
token   = { type = "secret", required = true, prompt = "App password" }
nick    = { type = "string" }
ratio   = { type = "float", default = 0.5 }
`

func mailMan(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(mailManifest))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// keychain is a fake in-memory keychain; the real one is never touched.
func keychain(t *testing.T) platform.Secrets {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return p.Secrets()
}

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{ConfigPath: filepath.Join(t.TempDir(), "config.toml"), Secrets: keychain(t)}
}

func asker(input string, out *strings.Builder) *Asker {
	return &Asker{In: bufio.NewReader(strings.NewReader(input)), Out: out}
}

func TestAskSettingsStoresSecretsInTheKeychainAndTheRestInTheConfig(t *testing.T) {
	st := newStore(t)
	man := mailMan(t)
	var out strings.Builder
	// Keys are asked in alphabetical order: folders, host, port, tls, token.
	// A bad port is asked again; Enter takes the default of tls.
	a := asker("Inbox, Sent\nmail.example.com\nabc\n143\n\nhunter2\n", &out)
	stored, err := a.AskSettings(context.Background(), man, st)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(stored) != 1 || stored[0] != "plugin.mail.token" {
		t.Errorf("stored = %v", stored)
	}

	cfg, err := config.Load(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	tbl := cfg.Plugin("mail")
	if tbl["host"] != "mail.example.com" || tbl["port"] != int64(143) || tbl["tls"] != true {
		t.Errorf("config table = %v", tbl)
	}
	if l, _ := tbl["folders"].([]any); len(l) != 2 || l[0] != "Inbox" || l[1] != "Sent" {
		t.Errorf("folders = %v", tbl["folders"])
	}
	if tbl["token"] != "keychain:plugin.mail.token" {
		t.Errorf("token reference = %v", tbl["token"])
	}
	if _, ok := tbl["nick"]; ok {
		t.Error("an optional setting was asked for and stored")
	}
	if v, err := st.Secrets.Get(context.Background(), "plugin.mail.token"); err != nil || v != "hunter2" {
		t.Errorf("keychain = %q, %v", v, err)
	}
	raw, _ := os.ReadFile(st.ConfigPath)
	if strings.Contains(string(raw), "hunter2") || strings.Contains(out.String(), "hunter2") {
		t.Error("the secret leaked into the config file or the terminal output")
	}
	for _, want := range []string{"Folders to watch (separate with commas)", "Your mail server", "Please type a whole number.", "App password (typing is hidden)", "[993]", "[true]"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestAskSettingsHidesSecretsWhenThereIsATerminal(t *testing.T) {
	st := newStore(t)
	man := mailMan(t)
	var out strings.Builder
	a := asker("Inbox\nmail.example.com\n\n\n", &out)
	asked := 0
	a.ReadSecret = func() (string, error) { asked++; return "from-the-terminal", nil }
	if _, err := a.AskSettings(context.Background(), man, st); err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("ReadSecret called %d times", asked)
	}
	if v, _ := st.Secrets.Get(context.Background(), "plugin.mail.token"); v != "from-the-terminal" {
		t.Errorf("keychain = %q", v)
	}
}

func TestAskSettingsOffersWhatIsAlreadyThere(t *testing.T) {
	st := newStore(t)
	man := mailMan(t)
	first := asker("Inbox\nmail.example.com\n143\nno\nhunter2\n", &strings.Builder{})
	if _, err := first.AskSettings(context.Background(), man, st); err != nil {
		t.Fatal(err)
	}
	// Run it again and press Enter on everything: nothing changes, the
	// secret is kept, and the question shows the current value.
	var out strings.Builder
	second := asker("\n\n\n\n\n", &out)
	stored, err := second.AskSettings(context.Background(), man, st)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(stored) != 1 {
		t.Errorf("stored = %v, want the kept secret listed", stored)
	}
	cfg, _ := config.Load(st.ConfigPath)
	tbl := cfg.Plugin("mail")
	if tbl["host"] != "mail.example.com" || tbl["port"] != int64(143) || tbl["tls"] != false {
		t.Errorf("config table after Enter = %v", tbl)
	}
	if v, _ := st.Secrets.Get(context.Background(), "plugin.mail.token"); v != "hunter2" {
		t.Errorf("secret changed to %q", v)
	}
	for _, want := range []string{"[mail.example.com]", "[143]", "[false]", "already stored; press Enter to keep it"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestAskSettingsStopsWhenTheInputEnds(t *testing.T) {
	st := newStore(t)
	_, err := asker("Inbox\n", &strings.Builder{}).AskSettings(context.Background(), mailMan(t), st)
	if !errors.Is(err, ErrNoInput) {
		t.Errorf("error = %v, want ErrNoInput", err)
	}
}

func TestAskSettingsInsistsOnAnAnswerForRequiredKeys(t *testing.T) {
	st := newStore(t)
	var out strings.Builder
	// An empty host is refused once; an empty secret is refused once.
	a := asker("Inbox\n\nmail.example.com\n\n\n\nsecret\n", &out)
	if _, err := a.AskSettings(context.Background(), mailMan(t), st); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Count(out.String(), "This one is needed.") != 2 {
		t.Errorf("output:\n%s", out.String())
	}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func TestConfigEnv(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	man := mailMan(t)
	if err := st.Secrets.Set(ctx, "plugin.mail.token", "hunter2"); err != nil {
		t.Fatal(err)
	}
	table := map[string]any{
		"folders": []any{"Inbox", "Sent"},
		"host":    "mail.example.com",
		"port":    int64(143),
		"token":   "keychain:plugin.mail.token",
		"nick":    "Sam Lee",
	}
	env, err := ConfigEnv(ctx, man, table, st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	want := map[string]string{
		"FOOTMAN_CONFIG_FOLDERS": `["Inbox","Sent"]`,
		"FOOTMAN_CONFIG_HOST":    "mail.example.com",
		"FOOTMAN_CONFIG_PORT":    "143",
		"FOOTMAN_CONFIG_TLS":     "true", // the default
		"FOOTMAN_CONFIG_TOKEN":   "hunter2",
		"FOOTMAN_CONFIG_NICK":    "Sam Lee",
		"FOOTMAN_CONFIG_RATIO":   "0.5",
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

func TestConfigEnvOnlyEverGivesThePluginItsOwnKeys(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	man := mailMan(t)
	// Another secret, and another plugin's secret, in the same keychain.
	_ = st.Secrets.Set(ctx, "claude", "sk-ant-the-ai-key")
	_ = st.Secrets.Set(ctx, "plugin.other.token", "not for mail")
	base := map[string]any{"folders": []any{"Inbox"}, "host": "h"}
	for _, ref := range []string{"keychain:claude", "keychain:plugin.other.token", "plain text", "keychain:plugin.mailer.token"} {
		table := map[string]any{"token": ref}
		for k, v := range base {
			table[k] = v
		}
		env, err := ConfigEnv(ctx, man, table, st.Secrets)
		if err == nil {
			t.Errorf("%q was accepted", ref)
		}
		for _, e := range env {
			if strings.Contains(e, "sk-ant") || strings.Contains(e, "not for mail") {
				t.Errorf("a secret that is not the plugin's leaked: %s", e)
			}
		}
		if err != nil && !strings.Contains(err.Error(), "footman plugin setup mail") {
			t.Errorf("the error does not say how to fix it: %v", err)
		}
	}
	// A stray key in the config that the manifest does not list is ignored.
	_ = st.Secrets.Set(ctx, "plugin.mail.token", "hunter2")
	table := map[string]any{"folders": []any{"Inbox"}, "host": "h", "token": "keychain:plugin.mail.token", "extra": "x", "enabled": true}
	env, err := ConfigEnv(ctx, man, table, st.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	for k := range envMap(env) {
		if k == "FOOTMAN_CONFIG_EXTRA" || k == "FOOTMAN_CONFIG_ENABLED" {
			t.Errorf("%s was passed on", k)
		}
	}
}

func TestConfigEnvMissingRequiredValue(t *testing.T) {
	st := newStore(t)
	man := mailMan(t)
	_, err := ConfigEnv(context.Background(), man, map[string]any{"host": "h", "folders": []any{"a"}}, st.Secrets)
	if err == nil || !strings.Contains(err.Error(), `"token"`) || !strings.Contains(err.Error(), "footman plugin setup mail") {
		t.Errorf("error = %v", err)
	}
	// A secret whose keychain entry is gone counts as missing too.
	_, err = ConfigEnv(context.Background(), man, map[string]any{"host": "h", "folders": []any{"a"}, "token": "keychain:plugin.mail.token"}, st.Secrets)
	if err == nil || !strings.Contains(err.Error(), `"token"`) {
		t.Errorf("error for a missing keychain entry = %v", err)
	}
	_, err = ConfigEnv(context.Background(), man, map[string]any{"host": int64(3), "folders": []any{"a"}}, st.Secrets)
	if err == nil || !strings.Contains(err.Error(), `"host"`) {
		t.Errorf("error for a wrong type = %v", err)
	}
}

func TestEnabledAndMissingSettings(t *testing.T) {
	st := newStore(t)
	man := mailMan(t)
	if m := MissingSettings(context.Background(), man, st); len(m) != 3 || m[0] != "folders" {
		t.Errorf("missing at first = %v", m)
	}
	for _, kv := range [][2]any{{"plugins.mail.enabled", true}, {"plugins.zed.enabled", false}, {"plugins.abe.enabled", true}} {
		if err := config.SetFile(st.ConfigPath, kv[0].(string), kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	cfg, _ := config.Load(st.ConfigPath)
	if got := Enabled(cfg); len(got) != 2 || got[0] != "abe" || got[1] != "mail" {
		t.Errorf("Enabled = %v", got)
	}
}

// lockedKeychain fails every read, as a keychain that is not running yet or
// still locked just after login does.
type lockedKeychain struct{ platform.Secrets }

func (lockedKeychain) Get(context.Context, string) (string, error) {
	return "", errors.New("linux secrets: the collection is locked")
}

// A keychain that cannot be read yet is reported as the plugin's settings
// not being ready, so the host reads them again when it starts the plugin;
// a bad reference in the config still is not.
func TestConfigEnvKeychainNotReady(t *testing.T) {
	man := mailMan(t)
	table := map[string]any{"folders": []any{"Inbox"}, "host": "h", "token": "keychain:plugin.mail.token"}
	_, err := ConfigEnv(context.Background(), man, table, lockedKeychain{})
	if !errors.Is(err, host.ErrEnvNotReady) || !strings.Contains(err.Error(), "the collection is locked") {
		t.Errorf("err = %v, want the keychain error, as not ready", err)
	}
	table["token"] = "keychain:claude"
	if _, err := ConfigEnv(context.Background(), man, table, lockedKeychain{}); err == nil || errors.Is(err, host.ErrEnvNotReady) {
		t.Errorf("a refused reference: err = %v, want a plain error", err)
	}
}
