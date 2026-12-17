package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/config"
)

type settingsResponse struct {
	Settings      []SettingEntry `json:"settings"`
	RestartNeeded []string       `json:"restart_needed"`
}

func findEntry(t *testing.T, list []SettingEntry, path string) SettingEntry {
	t.Helper()
	for _, e := range list {
		if e.Path == path {
			return e
		}
	}
	t.Fatalf("no setting %s in the form", path)
	return SettingEntry{}
}

func TestSettingsFormIsGeneratedFromTheSchema(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var resp settingsResponse
	b.get("/api/settings", &resp)

	// Every schema key is in the form, except the config version, and the
	// form carries what a person needs to fill it in.
	have := map[string]SettingEntry{}
	for _, e := range resp.Settings {
		have[e.Path] = e
	}
	for _, k := range config.Schema() {
		if strings.Contains(k.Path, "*") || slices.Contains(hiddenSettings, k.Path) {
			continue
		}
		e, ok := have[k.Path]
		if !ok {
			t.Errorf("schema key %s is not in the form", k.Path)
			continue
		}
		if e.Type != k.Type || e.Description != k.Description || e.Reload != k.Reload || e.Sensitive != k.Sensitive {
			t.Errorf("%s: form entry %+v differs from the schema", k.Path, e.Key)
		}
	}
	if _, ok := have["version"]; ok {
		t.Error("the config version is offered for editing")
	}
	for _, dead := range []string{"memory.enabled", "web.listen"} {
		if _, ok := have[dead]; ok {
			t.Errorf("%s does nothing and must not be offered", dead)
		}
	}
	ins := have["dictation.insert"]
	if ins.Value != "auto" || len(ins.Enum) != 3 || ins.Type != config.String {
		t.Errorf("dictation.insert = %+v", ins)
	}
	port := have["ui.web_port"]
	if port.Reload != config.Restart || port.Min == nil || *port.Min != 1024 || port.Max == nil || *port.Max != 65535 {
		t.Errorf("ui.web_port = %+v", port)
	}
	if have["ui.web"].Value != true {
		t.Errorf("ui.web default = %v", have["ui.web"].Value)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()

	// Writing a value changes the file, keeps the person's comments, and the
	// form then shows it.
	if st, body := b.post("/api/settings", map[string]any{"key": "dictation.insert", "value": "paste"}); st != http.StatusOK {
		t.Fatalf("set: %d %s", st, body)
	}
	text := r.configText()
	if !strings.Contains(text, `insert = "paste"`) || !strings.Contains(text, "# my settings") || !strings.Contains(text, "# how text goes in") {
		t.Errorf("config after the edit:\n%s", text)
	}
	var resp settingsResponse
	b.get("/api/settings", &resp)
	if v := findEntry(t, resp.Settings, "dictation.insert").Value; v != "paste" {
		t.Errorf("form shows %v after the edit", v)
	}

	// Other types, as the page sends them.
	for _, c := range []struct {
		key   string
		value any
	}{
		{"user.name", "Kate"},
		{"replies.notify", false},
		{"notifications.keep", 80},
		{"audio.agc_max_gain_db", 12.5},
		{"files.extra_roots", []string{"/data/a", "/data/b"}},
		{"ai.providers.claude.model", "some-model"},
	} {
		if st, body := b.post("/api/settings", map[string]any{"key": c.key, "value": c.value, "confirm_sensitive": true}); st != http.StatusOK {
			t.Errorf("set %s: %d %s", c.key, st, body)
		}
	}
	b.get("/api/settings", &resp)
	if v := findEntry(t, resp.Settings, "notifications.keep").Value; v != float64(80) {
		t.Errorf("notifications.keep = %v", v)
	}
	if v, _ := findEntry(t, resp.Settings, "files.extra_roots").Value.([]any); len(v) != 2 || v[1] != "/data/b" {
		t.Errorf("files.extra_roots = %v", v)
	}
	// A wildcard key has a row once it exists.
	e := findEntry(t, resp.Settings, "ai.providers.claude.model")
	if e.Pattern != "ai.providers.*.model" || e.Value != "some-model" {
		t.Errorf("wildcard row = %+v", e)
	}
	cfg, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatalf("the file no longer loads: %v", err)
	}
	if cfg.Int("notifications.keep") != 80 || cfg.String("user.name") != "Kate" || cfg.Bool("replies.notify") {
		t.Error("the values did not reach the file")
	}
}

func TestEveryFormValueCanBeSavedBack(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var resp settingsResponse
	b.get("/api/settings", &resp)
	for _, e := range resp.Settings {
		if e.Value == nil {
			continue
		}
		st, body := b.post("/api/settings", map[string]any{"key": e.Path, "value": e.Value, "confirm_sensitive": true})
		if st != http.StatusOK {
			t.Errorf("saving %s back as %v: %d %s", e.Path, e.Value, st, body)
		}
	}
}

func TestSettingsValidationAndSensitiveConfirm(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()

	for _, c := range []struct {
		name string
		body map[string]any
		want int
	}{
		{"unknown key", map[string]any{"key": "no.such.key", "value": 1}, http.StatusNotFound},
		{"wrong type", map[string]any{"key": "notifications.keep", "value": "many"}, http.StatusBadRequest},
		{"below the minimum", map[string]any{"key": "ui.web_port", "value": 80}, http.StatusBadRequest},
		{"not in the enum", map[string]any{"key": "dictation.insert", "value": "carrier-pigeon"}, http.StatusBadRequest},
		{"config version", map[string]any{"key": "version", "value": 2}, http.StatusForbidden},
		{"plugin keys are not set here", map[string]any{"key": "plugins.mail.enabled", "value": true}, http.StatusNotFound},
	} {
		if st, body := b.post("/api/settings", c.body); st != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, st, body, c.want)
		}
	}
	if strings.Contains(r.configText(), "carrier") || strings.Contains(r.configText(), "no.such") {
		t.Error("a refused value reached the file")
	}

	// A sensitive key needs the extra confirm.
	before := r.configText()
	st, body := b.post("/api/settings", map[string]any{"key": "permissions.act", "value": "deny"})
	if st != http.StatusConflict || !strings.Contains(body, `"needs_confirm":true`) {
		t.Errorf("sensitive without confirm: %d %s, want 409 needs_confirm", st, body)
	}
	if r.configText() != before {
		t.Error("a sensitive key changed without the confirm")
	}
	if st, body := b.post("/api/settings", map[string]any{"key": "permissions.act", "value": "deny", "confirm_sensitive": true}); st != http.StatusOK {
		t.Errorf("sensitive with confirm: %d %s", st, body)
	}
	if !strings.Contains(r.configText(), `act = "deny"`) {
		t.Errorf("config:\n%s", r.configText())
	}
}

func TestRestartKeysAreTracked(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var res struct {
		Reload        string   `json:"reload"`
		RestartNeeded []string `json:"restart_needed"`
	}
	st, body := b.post("/api/settings", map[string]any{"key": "user.name", "value": "Kate"})
	if st != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil || res.Reload != "live" || len(res.RestartNeeded) != 0 {
		t.Errorf("a live key: %d %s", st, body)
	}
	st, body = b.post("/api/settings", map[string]any{"key": "ui.web_port", "value": 7500})
	if st != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil || res.Reload != "restart" || len(res.RestartNeeded) != 1 {
		t.Errorf("a restart key: %d %s", st, body)
	}
	var s StatusView
	b.get("/api/status", &s)
	if len(s.RestartNeeded) != 1 || !strings.Contains(s.RestartNeeded[0], "ui.web_port") {
		t.Errorf("status restart_needed = %v", s.RestartNeeded)
	}
	var resp settingsResponse
	b.get("/api/settings", &resp)
	if len(resp.RestartNeeded) != 1 {
		t.Errorf("settings restart_needed = %v", resp.RestartNeeded)
	}
}

func TestPermissionsPage(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var v PermissionsView
	b.get("/api/permissions", &v)
	if len(v.Levels) != 4 || v.Levels[0].Level != "read" || v.Levels[3].Level != "destructive" {
		t.Fatalf("levels = %+v", v.Levels)
	}
	policy := map[string]string{}
	for _, l := range v.Levels {
		policy[l.Level] = l.Policy
		if l.Explain == "" || l.Title == "" || !l.Sensitive {
			t.Errorf("level %+v lacks words or the sensitive flag", l)
		}
	}
	if policy["read"] != "auto" || policy["act"] != "auto" || policy["outward"] != "confirm" || policy["destructive"] != "confirm" {
		t.Errorf("policies = %v", policy)
	}
	if len(v.Options) != 3 {
		t.Errorf("options = %+v", v.Options)
	}
	// permissions.trusted_opens is shown only when this Footman has the key.
	if _, ok := config.Lookup("permissions.trusted_opens"); ok != (v.TrustedOpens != nil) {
		t.Errorf("trusted_opens shown = %v, but the key exists = %v", v.TrustedOpens != nil, ok)
	}
}

func TestPermissionsPageShowsTrustedOpensWhenTheKeyExists(t *testing.T) {
	min := 0.0
	extra := config.Key{Path: "permissions.trusted_opens", Type: config.StringList, Default: []string{}, Description: "Sites it may open.", Reload: config.Live, Min: &min}
	r := newRig(t, func(o *rigOpts) {
		o.rpc = func(inner RPC) RPC { return schemaPlus{RPC: inner, keys: []config.Key{extra}} }
	})
	b := r.browser()
	b.login()
	var v PermissionsView
	b.get("/api/permissions", &v)
	if v.TrustedOpens == nil || v.TrustedOpens.Path != "permissions.trusted_opens" || v.TrustedOpens.Description != "Sites it may open." {
		t.Errorf("trusted_opens = %+v", v.TrustedOpens)
	}
}

// schemaPlus adds keys to the schema, as another change to Footman would.
type schemaPlus struct {
	RPC
	keys []config.Key
}

func (s schemaPlus) Call(ctx context.Context, method string, params, result any) error {
	if err := s.RPC.Call(ctx, method, params, result); err != nil {
		return err
	}
	if res, ok := result.(*api.SchemaResult); ok && method == "config.schema" {
		res.Keys = append(res.Keys, s.keys...)
	}
	return nil
}

func TestPerPluginPolicyOverrides(t *testing.T) {
	r := newRig(t, func(o *rigOpts) {
		o.plugins = &fakePlugins{list: []PluginView{{ID: "mail", Name: "Mail", Installed: true, State: "on"}, {ID: "signal", Name: "Signal", State: "available"}}}
	})
	b := r.browser()
	b.login()

	var v PermissionsView
	b.get("/api/permissions", &v)
	if len(v.Plugins) != 1 || v.Plugins[0].ID != "mail" || len(v.Plugins[0].Overrides) != 0 {
		t.Fatalf("plugins = %+v (only installed ones are listed)", v.Plugins)
	}

	body := map[string]any{"plugin": "mail", "level": "outward", "policy": "deny"}
	if st, _ := b.post("/api/permissions/override", body); st != http.StatusConflict {
		t.Errorf("without the confirm: %d, want 409", st)
	}
	if strings.Contains(r.configText(), "plugins") {
		t.Error("an unconfirmed override reached the file")
	}
	body["confirm_sensitive"] = true
	if st, out := b.post("/api/permissions/override", body); st != http.StatusOK {
		t.Fatalf("override: %d %s", st, out)
	}
	cfg, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	tbl, _ := cfg.Plugin("mail")["permissions"].(map[string]any)
	if tbl["outward"] != "deny" {
		t.Errorf("plugins.mail.permissions = %v", tbl)
	}
	b.get("/api/permissions", &v)
	if v.Plugins[0].Overrides["outward"] != "deny" {
		t.Errorf("overrides = %+v", v.Plugins[0].Overrides)
	}
	// The Plugins page gets the same, for its control per plugin (ADR-0081).
	var pl struct {
		Policies *PluginPolicies `json:"policies"`
	}
	b.get("/api/plugins", &pl)
	if pl.Policies == nil || pl.Policies.Overrides["mail"]["outward"] != "deny" || len(pl.Policies.Levels) != 4 || len(pl.Policies.Options) != 3 {
		t.Fatalf("plugins page policies = %+v", pl.Policies)
	}
	// An empty policy removes the plugin's own, so it follows the global
	// one again; it needs the confirm too.
	follow := map[string]any{"plugin": "mail", "level": "outward", "policy": ""}
	if st, _ := b.post("/api/permissions/override", follow); st != http.StatusConflict {
		t.Errorf("follow global without the confirm: %d, want 409", st)
	}
	follow["confirm_sensitive"] = true
	if st, out := b.post("/api/permissions/override", follow); st != http.StatusOK {
		t.Fatalf("follow global: %d %s", st, out)
	}
	if strings.Contains(r.configText(), "outward") {
		t.Errorf("the plugin's own policy is still in the file:\n%s", r.configText())
	}
	b.get("/api/plugins", &pl)
	if pl.Policies == nil || len(pl.Policies.Overrides["mail"]) != 0 {
		t.Errorf("after follow global, policies = %+v", pl.Policies)
	}

	for _, bad := range []map[string]any{
		{"plugin": "../x", "level": "act", "policy": "auto", "confirm_sensitive": true},
		{"plugin": "mail", "level": "root", "policy": "auto", "confirm_sensitive": true},
		{"plugin": "mail", "level": "act", "policy": "yolo", "confirm_sensitive": true},
	} {
		if st, _ := b.post("/api/permissions/override", bad); st != http.StatusBadRequest {
			t.Errorf("%v: %d, want 400", bad, st)
		}
	}
}

// The Running commands card (ADR-0076) shows commands.shell, commands.allow
// and commands.timeout with their descriptions; switching commands on needs
// the extra confirm, like every sensitive setting.
func TestPermissionsPageRunningCommands(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var v PermissionsView
	b.get("/api/permissions", &v)
	var paths []string
	for _, e := range v.Commands {
		paths = append(paths, e.Path)
		if e.Description == "" {
			t.Errorf("%s has no description", e.Path)
		}
	}
	if strings.Join(paths, ",") != "commands.shell,commands.allow,commands.timeout" {
		t.Fatalf("commands card = %v", paths)
	}
	if v.Commands[0].Value != "off" || !v.Commands[0].Sensitive || v.Commands[0].VoiceSettable {
		t.Errorf("commands.shell = %+v", v.Commands[0])
	}
	if st, body := b.post("/api/settings", map[string]any{"key": "commands.shell", "value": "ask"}); st != http.StatusConflict || !strings.Contains(body, "needs_confirm") {
		t.Errorf("switching commands on without the confirm: %d %s", st, body)
	}
	if st, body := b.post("/api/settings", map[string]any{"key": "commands.shell", "value": "ask", "confirm_sensitive": true}); st != http.StatusOK {
		t.Errorf("switching commands on with the confirm: %d %s", st, body)
	}
	if st, _ := b.post("/api/settings", map[string]any{"key": "commands.allow", "value": []string{"uptime; rm -rf ~"}, "confirm_sensitive": true}); st == http.StatusOK {
		t.Error("an allowed command with a shell operator was saved")
	}
}

// The Your voice card (ADR-0077): its settings, the status (unavailable
// here: the test daemon has no recognizer), and the voice actions passed to
// the daemon. Loosening a speaker setting needs the page's confirm.
func TestPermissionsPageYourVoice(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var v PermissionsView
	b.get("/api/permissions", &v)
	if v.Voice == nil {
		t.Fatal("no Your voice card")
	}
	var paths []string
	for _, e := range v.Voice.Settings {
		paths = append(paths, e.Path)
		if !e.Sensitive || !e.VoiceSettable {
			t.Errorf("%s: sensitive %v, voice settable %v", e.Path, e.Sensitive, e.VoiceSettable)
		}
	}
	if strings.Join(paths, ",") != "speaker.mode,speaker.threshold,speaker.guest_minutes,speaker.adapt" {
		t.Errorf("voice card = %v", paths)
	}
	if v.Voice.Status == nil || v.Voice.Status.Available {
		t.Errorf("status = %+v, want present and unavailable", v.Voice.Status)
	}
	if st, body := b.post("/api/settings", map[string]any{"key": "speaker.mode", "value": "limit"}); st != http.StatusConflict || !strings.Contains(body, "needs_confirm") {
		t.Errorf("changing speaker.mode without the confirm: %d %s", st, body)
	}
	if st, body := b.post("/api/voice/enroll-start", map[string]any{}); st != http.StatusServiceUnavailable || !strings.Contains(body, "not available") {
		t.Errorf("enroll-start = %d %s", st, body)
	}
	if st, body := b.post("/api/voice/guests-end", map[string]any{}); st != http.StatusOK || !strings.Contains(body, `"ended":0`) {
		t.Errorf("guests-end = %d %s", st, body)
	}
	if st, _ := b.post("/api/voice/delete-everything", map[string]any{}); st != http.StatusNotFound {
		t.Errorf("unknown voice action = %d", st)
	}
}

// Offered names (the providers) get rows before they are set, and the key
// that picks one lists them, with the names in use, as choices.
func TestOfferedNamesGetRows(t *testing.T) {
	keys := config.Schema()
	values := map[string]any{"ai.providers.myproxy.url": "http://localhost:9000/v1"}
	list := settingEntries(keys, values, map[string][]string{"ai.providers": {"ollama", "claude"}})
	e := findEntry(t, list, "ai.providers.ollama.model")
	if e.Pattern != "ai.providers.*.model" || e.Value != nil {
		t.Errorf("offered row = %+v", e)
	}
	if e := findEntry(t, list, "ai.providers.myproxy.url"); e.Value != "http://localhost:9000/v1" {
		t.Errorf("set row = %+v", e)
	}
	if got := findEntry(t, list, "ai.provider").Choices; strings.Join(got, ",") != "claude,myproxy,ollama" {
		t.Errorf("choices = %v", got)
	}
	// Without offered names nothing is added.
	for _, e := range settingEntries(keys, values, nil) {
		if strings.HasPrefix(e.Path, "ai.providers.ollama.") {
			t.Errorf("row %s without an offer", e.Path)
		}
	}
}
