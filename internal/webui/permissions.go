package webui

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/permissions"
)

// PolicyOptions are the policies a level can have, with what each means.
var PolicyOptions = []PolicyOption{
	{Value: "auto", Label: "Just do it", Explain: "Footman goes ahead without asking."},
	{Value: "confirm", Label: "Ask me first", Explain: "Footman asks, and waits for Allow or Deny (or your spoken yes or no)."},
	{Value: "deny", Label: "Never", Explain: "Footman refuses, whoever asks."},
}

// PolicyOption is one choice of policy.
type PolicyOption struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	Explain string `json:"explain"`
}

// LevelView is one permission level and the policy for it.
type LevelView struct {
	Level   string `json:"level"`
	Key     string `json:"key"`
	Title   string `json:"title"`
	Explain string `json:"explain"`
	Policy  string `json:"policy"`
	// Sensitive keys need an extra confirm in the page to change.
	Sensitive bool `json:"sensitive"`
}

// levels are the four permission levels in the order the page lists them,
// with what each covers in plain words (design §29).
var levels = []struct{ level, title, explain string }{
	{"read", "Reading", "Looking something up without changing anything: the time, the weather, reading your notifications aloud."},
	{"act", "Doing things on this computer", "Opening apps and sites, typing and clicking for you, changing the volume, switching windows. It changes things, but you can undo them."},
	{"outward", "Sending things out", "Anything that leaves this computer on your behalf: a message, an email, a post."},
	{"destructive", "Deleting or overwriting", "Anything that cannot be undone, such as deleting or replacing a file."},
}

// PluginPolicyView is one plugin's own policy per level.
type PluginPolicyView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Overrides maps a level to the plugin's own policy; a level that is
	// missing follows the global policy.
	Overrides map[string]string `json:"overrides"`
}

// PermissionsView is what GET /api/permissions returns.
type PermissionsView struct {
	Levels  []LevelView           `json:"levels"`
	Options []PolicyOption        `json:"options"`
	Plugins []PluginPolicyView    `json:"plugins"`
	Pending []permissions.Pending `json:"pending"`
	// TrustedOpens is permissions.trusted_opens, present only when this
	// Footman has that key.
	TrustedOpens *SettingEntry `json:"trusted_opens,omitempty"`
	// Commands are commands.shell, commands.allow and commands.timeout,
	// for the Running commands card (ADR-0076), when this Footman has them.
	Commands []SettingEntry `json:"commands,omitempty"`
	// Voice is the Your voice card (ADR-0077), when this Footman has
	// speaker recognition settings.
	Voice *VoiceView `json:"voice,omitempty"`
}

// VoiceView is the Your voice card: whether the owner's voice is enrolled,
// the last voice heard, the guests, and the speaker.* settings.
type VoiceView struct {
	// Status is voice.status; nil when the daemon did not answer it.
	Status   *api.VoiceStatus `json:"status"`
	Settings []SettingEntry   `json:"settings"`
}

// voiceKeys are the settings the Your voice card shows, in order.
var voiceKeys = []string{"speaker.mode", "speaker.threshold", "speaker.guest_minutes", "speaker.adapt"}

// commandKeys are the settings the Running commands card shows, in order.
var commandKeys = []string{"commands.shell", "commands.allow", "commands.timeout"}

func (s *Server) permissions(w http.ResponseWriter, r *http.Request) {
	keys, values, ok := s.loadSettings(w, r)
	if !ok {
		return
	}
	v := PermissionsView{Options: PolicyOptions, Levels: levelViews(values), Plugins: []PluginPolicyView{}, Pending: []permissions.Pending{}}
	// Only when this Footman has the key (another change adds it).
	for _, e := range settingEntries(keys, values, nil) {
		if e.Path == "permissions.trusted_opens" {
			e := e
			v.TrustedOpens = &e
		}
	}
	for _, key := range commandKeys {
		for _, e := range settingEntries(keys, values, nil) {
			if e.Path == key {
				v.Commands = append(v.Commands, e)
			}
		}
	}
	for _, key := range voiceKeys {
		for _, e := range settingEntries(keys, values, nil) {
			if e.Path == key {
				if v.Voice == nil {
					v.Voice = &VoiceView{}
				}
				v.Voice.Settings = append(v.Voice.Settings, e)
			}
		}
	}
	if v.Voice != nil {
		// Best effort: without an answer the card shows only the settings.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		var st api.VoiceStatus
		if s.o.RPC.Call(ctx, "voice.status", nil, &st) == nil {
			v.Voice.Status = &st
		}
		cancel()
	}
	names := map[string]string{}
	if s.o.Plugins != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		if list, err := s.o.Plugins.List(ctx); err == nil {
			for _, p := range list {
				if p.Installed {
					names[p.ID] = p.Name
				}
			}
		}
		cancel()
	}
	over := pluginOverrides(values)
	for id := range over {
		if _, ok := names[id]; !ok {
			names[id] = id
		}
	}
	ids := make([]string, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		m := over[id]
		if m == nil {
			m = map[string]string{}
		}
		v.Plugins = append(v.Plugins, PluginPolicyView{ID: id, Name: names[id], Overrides: m})
	}
	var pend api.ConfirmListResult
	if s.call(w, r, "confirm.list", nil, &pend) {
		if pend.Requests != nil {
			v.Pending = pend.Requests
		}
	} else {
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// levelViews are the four levels with their global policies, from config
// values as config.get returns them.
func levelViews(values map[string]any) []LevelView {
	out := []LevelView{}
	for _, l := range levels {
		key := "permissions." + l.level
		pol, _ := values[key].(string)
		k, _ := config.Lookup(key)
		if pol == "" {
			pol, _ = k.Default.(string)
		}
		out = append(out, LevelView{Level: l.level, Key: key, Title: l.title, Explain: l.explain, Policy: pol, Sensitive: k.Sensitive})
	}
	return out
}

// pluginOverrides maps each plugin id that has its own policies
// ([plugins.<id>.permissions], ADR-0081) to them, level to policy, from
// config values as config.get returns them.
func pluginOverrides(values map[string]any) map[string]map[string]string {
	over := map[string]map[string]string{}
	for k, val := range values {
		id, ok := pluginPermissionsID(k)
		if !ok {
			continue
		}
		tbl, _ := val.(map[string]any)
		m := map[string]string{}
		for lvl, p := range tbl {
			if ps, _ := p.(string); ps != "" {
				m[lvl] = ps
			}
		}
		over[id] = m
	}
	return over
}

// PluginPolicies is what the Plugins page needs for each plugin's own
// permission controls (ADR-0081): the levels with their global policies, the
// choices, and each plugin's own policies by id.
type PluginPolicies struct {
	Levels    []LevelView                  `json:"levels"`
	Options   []PolicyOption               `json:"options"`
	Overrides map[string]map[string]string `json:"overrides"`
}

// pluginPolicies reads PluginPolicies from the daemon, or returns nil when
// it does not answer: the Plugins page then shows no permission controls.
func (s *Server) pluginPolicies(ctx context.Context) *PluginPolicies {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cv api.ConfigValues
	if s.o.RPC.Call(ctx, "config.get", api.ConfigGetParams{}, &cv) != nil {
		return nil
	}
	return &PluginPolicies{Levels: levelViews(cv.Values), Options: PolicyOptions, Overrides: pluginOverrides(cv.Values)}
}

// pluginPermissionsID returns the plugin id of a "plugins.<id>.permissions"
// key.
func pluginPermissionsID(key string) (string, bool) {
	m := pluginPermKey.FindStringSubmatch(key)
	if m == nil {
		return "", false
	}
	return m[1], true
}

var (
	pluginPermKey = regexp.MustCompile(`^plugins\.([a-z][a-z0-9]*(?:-[a-z0-9]+)*)\.permissions$`)
	pluginIDRe    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
)

// permissionOverrideRequest is the body of POST /api/permissions/override.
type permissionOverrideRequest struct {
	Plugin string `json:"plugin"`
	Level  string `json:"level"`
	// Policy is "auto", "confirm" or "deny", or "" to remove the plugin's
	// own policy so it follows the global one again.
	Policy           string `json:"policy"`
	ConfirmSensitive bool   `json:"confirm_sensitive"`
}

// permissionOverride sets plugins.<id>.permissions.<level>, or removes it
// (policy ""). It is security relevant, so it needs the same extra confirm
// as the global policies (ADR-0081).
func (s *Server) permissionOverride(w http.ResponseWriter, r *http.Request) {
	var req permissionOverrideRequest
	if !decode(w, r, &req) {
		return
	}
	if !pluginIDRe.MatchString(req.Plugin) {
		writeError(w, http.StatusBadRequest, "not a plugin id")
		return
	}
	if !slices.Contains([]string{"read", "act", "outward", "destructive"}, req.Level) {
		writeError(w, http.StatusBadRequest, "level must be read, act, outward or destructive")
		return
	}
	if !slices.Contains([]string{"", "auto", "confirm", "deny"}, req.Policy) {
		writeError(w, http.StatusBadRequest, "policy must be auto, confirm, deny or empty (follow the global policy)")
		return
	}
	if !req.ConfirmSensitive {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "a plugin's own policy affects security: confirm the change", "needs_confirm": true})
		return
	}
	key := "plugins." + req.Plugin + ".permissions." + req.Level
	var res api.ConfigSetResult
	if req.Policy == "" {
		if s.call(w, r, "config.unset", api.ConfigUnsetParams{Key: key}, &res) {
			writeJSON(w, http.StatusOK, map[string]any{"key": key, "policy": ""})
		}
		return
	}
	raw := []byte(`"` + req.Policy + `"`)
	if s.call(w, r, "config.set", api.ConfigSetParams{Key: key, Value: raw}, &res) {
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "policy": req.Policy})
	}
}

// confirmRequest is the body of POST /api/confirm.
type confirmRequest struct {
	ID    string `json:"id"`
	Allow *bool  `json:"allow"`
}

// confirm answers a pending confirmation with a click: the page is the owner
// at the keyboard, as `footman confirm` is.
func (s *Server) confirm(w http.ResponseWriter, r *http.Request) {
	var req confirmRequest
	if !decode(w, r, &req) {
		return
	}
	if req.ID == "" || req.Allow == nil {
		writeError(w, http.StatusBadRequest, "id and allow are required")
		return
	}
	var res api.ConfirmAnswerResult
	if s.call(w, r, "confirm.answer", api.ConfirmAnswerParams{ID: req.ID, Allow: req.Allow}, &res) {
		writeJSON(w, http.StatusOK, res)
	}
}
