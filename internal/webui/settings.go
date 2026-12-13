package webui

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/config"
)

// SettingEntry is one row of the generated settings form: a schema key with
// its current value. A key with a "*" in its path (ai.providers.*.model)
// has one entry per name that exists in the config file, with Pattern set to
// the schema path.
type SettingEntry struct {
	config.Key
	// Value is the current value (the default when nothing is set).
	Value any `json:"value"`
	// Pattern is the schema path when Path is one concrete name of a
	// wildcard key.
	Pattern string `json:"pattern,omitempty"`
}

// hiddenSettings are schema keys the form does not offer: the config format
// version is the program's to change, and the profile in force is switched
// in the Profiles card, which checks what the switch loosens (ADR-0085).
var hiddenSettings = []string{"version", config.ActiveProfileKey}

// settingEntries builds the form's rows from the schema and the values.
func settingEntries(keys []config.Key, values map[string]any) []SettingEntry {
	var out []SettingEntry
	for _, k := range keys {
		if slices.Contains(hiddenSettings, k.Path) {
			continue
		}
		if !strings.Contains(k.Path, "*") {
			v, ok := values[k.Path]
			if !ok {
				v = k.Default
			}
			out = append(out, SettingEntry{Key: k, Value: v})
			continue
		}
		// One row per concrete key that is set.
		var concrete []string
		for p := range values {
			if kk, ok := config.Lookup(p); ok && kk.Path == k.Path {
				concrete = append(concrete, p)
			}
		}
		sort.Strings(concrete)
		for _, p := range concrete {
			e := SettingEntry{Key: k, Value: values[p], Pattern: k.Path}
			e.Path = p
			out = append(out, e)
		}
	}
	return out
}

// loadSettings reads the schema and the values through the local API.
func (s *Server) loadSettings(w http.ResponseWriter, r *http.Request) (keys []config.Key, values map[string]any, ok bool) {
	var sc api.SchemaResult
	if !s.call(w, r, "config.schema", nil, &sc) {
		return nil, nil, false
	}
	var cv api.ConfigValues
	if !s.call(w, r, "config.get", api.ConfigGetParams{}, &cv) {
		return nil, nil, false
	}
	if cv.Values == nil {
		cv.Values = map[string]any{}
	}
	return sc.Keys, cv.Values, true
}

func (s *Server) settingsGet(w http.ResponseWriter, r *http.Request) {
	keys, values, ok := s.loadSettings(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":        settingEntries(keys, values),
		"restart_needed":  s.restartList(),
		"restart_enabled": s.o.Restart != nil,
	})
}

// settingsSetRequest is the body of POST /api/settings.
type settingsSetRequest struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
	// ConfirmSensitive says the person confirmed a change to a key that
	// affects security or privacy.
	ConfirmSensitive bool `json:"confirm_sensitive"`
}

func (s *Server) settingsSet(w http.ResponseWriter, r *http.Request) {
	var req settingsSetRequest
	if !decode(w, r, &req) {
		return
	}
	k, ok := config.Lookup(req.Key)
	if _, inner, profile := config.ProfileKey(req.Key); profile {
		// A profile's setting (ADR-0085) is checked as the setting it
		// overlays: a sensitive one asks first, as it would loosen when
		// the profile is in force.
		pk, err := config.ProfileSetting(inner)
		if err != nil {
			writeError(w, http.StatusBadRequest, inner+": "+err.Error())
			return
		}
		k, ok = pk, true
	}
	if !ok {
		writeError(w, http.StatusNotFound, "unknown setting "+req.Key)
		return
	}
	if slices.Contains(hiddenSettings, k.Path) {
		writeError(w, http.StatusForbidden, req.Key+" is not changed here")
		return
	}
	if k.Sensitive && !req.ConfirmSensitive {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         req.Key + " affects security or privacy: confirm the change",
			"needs_confirm": true,
		})
		return
	}
	var res api.ConfigSetResult
	if !s.call(w, r, "config.set", api.ConfigSetParams{Key: req.Key, Value: req.Value}, &res) {
		return
	}
	if res.Reload == string(config.Restart) {
		s.needsRestart(req.Key + " changed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": res.Key, "value": res.Value, "reload": res.Reload, "restart_needed": s.restartList()})
}
