package webui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
)

type profilesView struct {
	Active   string `json:"active"`
	Profiles []struct {
		Name     string         `json:"name"`
		Settings map[string]any `json:"settings"`
	} `json:"profiles"`
	RestartNeeded []string `json:"restart_needed"`
}

func (r *rig) loaded(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatalf("the file no longer loads: %v\n%s", err, r.configText())
	}
	return c
}

func TestProfilesOnTheSettingsPage(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()

	// Create two profiles and give them settings.
	for _, n := range []string{"work", "gaming"} {
		if st, body := b.post("/api/profiles", map[string]any{"name": n}); st != http.StatusOK {
			t.Fatalf("create %s: %d %s", n, st, body)
		}
	}
	if st, _ := b.post("/api/profiles", map[string]any{"name": "Bad Name"}); st != http.StatusBadRequest {
		t.Errorf("a bad name: %d", st)
	}
	if st, _ := b.post("/api/profiles", map[string]any{"name": "work"}); st != http.StatusBadRequest {
		t.Errorf("a second work profile: %d", st)
	}
	set := func(key string, v any, confirm bool) (int, string) {
		return b.post("/api/settings", map[string]any{"key": key, "value": v, "confirm_sensitive": confirm})
	}
	if st, body := set("profiles.work.replies.speak", "never", false); st != http.StatusOK {
		t.Fatalf("set: %d %s", st, body)
	}
	// A sensitive setting in a profile asks first, as on its own.
	if st, body := set("profiles.work.permissions.act", "deny", false); st != http.StatusConflict || !strings.Contains(body, "needs_confirm") {
		t.Errorf("sensitive without confirm: %d %s", st, body)
	}
	if st, body := set("profiles.work.permissions.act", "deny", true); st != http.StatusOK {
		t.Fatalf("sensitive: %d %s", st, body)
	}
	if st, body := set("profiles.gaming.input.dictate.key", "F9", false); st != http.StatusOK {
		t.Fatalf("set: %d %s", st, body)
	}
	if st, body := set("profiles.gaming.permissions.act", "auto", true); st != http.StatusOK {
		t.Fatalf("set: %d %s", st, body)
	}
	for _, bad := range []struct {
		key string
		v   any
	}{{"profiles.work.ai.providers.claude.api_key", "keychain:x"}, {"profiles.work.nope", 1}, {"profiles.work.replies.speak", "shout"}} {
		if st, _ := set(bad.key, bad.v, true); st == http.StatusOK {
			t.Errorf("set %s worked", bad.key)
		}
	}
	var v profilesView
	b.get("/api/profiles", &v)
	if v.Active != "" || len(v.Profiles) != 2 || v.Profiles[1].Name != "work" || v.Profiles[1].Settings["permissions.act"] != "deny" {
		t.Fatalf("profiles = %+v", v)
	}
	if !strings.Contains(r.configText(), "# my settings") {
		t.Error("comments lost")
	}

	// Switching to work only tightens: no confirm needed, and it is live.
	st, body := b.post("/api/profiles/work/activate", nil)
	if st != http.StatusOK {
		t.Fatalf("activate work: %d %s", st, body)
	}
	if c := r.loaded(t); c.ActiveProfile() != "work" || c.String("permissions.act") != "deny" || c.String("replies.speak") != "never" {
		t.Errorf("after work: active=%q act=%s", c.ActiveProfile(), c.String("permissions.act"))
	}

	// The form's edits of a key the profile holds go into the profile.
	if st, body := set("replies.speak", "always", false); st != http.StatusOK {
		t.Fatalf("set: %d %s", st, body)
	}
	c := r.loaded(t)
	normal, err := c.WithProfile("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Profile("work")["replies.speak"] != "always" || normal.String("replies.speak") != "when-voice" {
		t.Errorf("work = %v\n%s", c.Profile("work"), r.configText())
	}

	// Gaming loosens permissions.act (deny → auto): it asks, with the
	// changes, and names the restart-only key once made.
	st, body = b.post("/api/profiles/gaming/activate", nil)
	if st != http.StatusConflict || !strings.Contains(body, "needs_confirm") || !strings.Contains(body, `"permissions.act"`) {
		t.Fatalf("loosening switch without confirm: %d %s", st, body)
	}
	if r.loaded(t).ActiveProfile() != "work" {
		t.Fatal("switched before the confirm")
	}
	st, body = b.post("/api/profiles/gaming/activate", map[string]any{"confirm_sensitive": true})
	if st != http.StatusOK {
		t.Fatalf("activate gaming: %d %s", st, body)
	}
	var res struct {
		Active        string   `json:"active"`
		Restart       []string `json:"restart"`
		RestartNeeded []string `json:"restart_needed"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if res.Active != "gaming" || len(res.Restart) != 1 || res.Restart[0] != "input.dictate.key" || len(res.RestartNeeded) == 0 {
		t.Errorf("switch result %s", body)
	}

	// Taking a setting out, and back to normal.
	if st, body := b.post("/api/profiles/gaming/unset", map[string]any{"key": "permissions.act"}); st != http.StatusConflict {
		t.Errorf("unset of a sensitive key without confirm: %d %s", st, body)
	}
	if st, body := b.post("/api/profiles/gaming/unset", map[string]any{"key": "permissions.act", "confirm_sensitive": true}); st != http.StatusOK {
		t.Errorf("unset: %d %s", st, body)
	}
	if _, ok := r.loaded(t).Profile("gaming")["permissions.act"]; ok {
		t.Error("still in the profile")
	}
	st, body = b.post("/api/profiles/normal/activate", nil)
	if st != http.StatusOK {
		t.Fatalf("back to normal: %d %s", st, body)
	}
	// The dictate key is back to the one Footman started with, so the
	// restart banner goes away.
	res.Restart, res.RestartNeeded = nil, nil
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Restart) != 0 || len(res.RestartNeeded) != 0 {
		t.Errorf("back to normal still asks for a restart: %s", body)
	}
	if c := r.loaded(t); c.ActiveProfile() != "" {
		t.Errorf("active = %q", c.ActiveProfile())
	}

	// Removing the profile in force that tightened asks first.
	if st, body := b.post("/api/profiles/work/activate", nil); st != http.StatusOK {
		t.Fatalf("activate work: %d %s", st, body)
	}
	if st, body := b.post("/api/profiles/work/remove", nil); st != http.StatusConflict {
		t.Errorf("remove the active work profile without confirm: %d %s", st, body)
	}
	if st, body := b.post("/api/profiles/work/remove", map[string]any{"confirm_sensitive": true}); st != http.StatusOK {
		t.Fatalf("remove: %d %s", st, body)
	}
	if st, body := b.post("/api/profiles/gaming/remove", nil); st != http.StatusOK {
		t.Fatalf("remove gaming: %d %s", st, body)
	}
	b.get("/api/profiles", &v)
	if v.Active != "" || len(v.Profiles) != 0 {
		t.Errorf("profiles = %+v", v)
	}
	if c := r.loaded(t); c.String("permissions.act") != "auto" {
		t.Errorf("permissions.act = %s", c.String("permissions.act"))
	}
	if st, _ := b.post("/api/profiles/work/remove", nil); st != http.StatusBadRequest {
		t.Errorf("removing a missing profile: %d", st)
	}
	// The form does not offer profiles.active, which skips the check.
	if st, _ := set(config.ActiveProfileKey, "work", true); st != http.StatusForbidden {
		t.Errorf("profiles.active through the form: %d", st)
	}
}
