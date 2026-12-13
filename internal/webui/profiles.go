package webui

import (
	"net/http"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/config"
)

// The Profiles card of the Settings page (ADR-0085): named sets of settings
// laid over the rest of config.toml. A profile's settings are edited with
// POST /api/settings and the key profiles.<name>.<key>; these handlers list,
// create, remove and switch profiles.

func (s *Server) profilesGet(w http.ResponseWriter, r *http.Request) {
	var res api.ProfilesResult
	if !s.call(w, r, "profiles.list", nil, &res) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": res.Active, "profiles": res.Profiles, "restart_needed": s.restartList()})
}

// profileCreateRequest is the body of POST /api/profiles.
type profileCreateRequest struct {
	Name string `json:"name"`
}

func (s *Server) profileCreate(w http.ResponseWriter, r *http.Request) {
	var req profileCreateRequest
	if !decode(w, r, &req) {
		return
	}
	if !config.ValidProfileName(req.Name) {
		writeError(w, http.StatusBadRequest, "a profile name is lower-case letters and digits, words joined by hyphens (work, deep-work), at most 32 characters")
		return
	}
	var res api.ProfilesResult
	if !s.call(w, r, "profiles.create", api.ProfileParams{Name: req.Name}, &res) {
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// profileSwitchRequest is the body of the activate and remove requests.
type profileSwitchRequest struct {
	// ConfirmSensitive says the person confirmed a switch that loosens a
	// security-sensitive setting.
	ConfirmSensitive bool `json:"confirm_sensitive"`
}

// profileName is the {name} of the path: a profile's name, or "normal" for
// none (the file's own settings) when activating.
func profileName(w http.ResponseWriter, r *http.Request, allowNormal bool) (string, bool) {
	name := r.PathValue("name")
	if allowNormal && name == "normal" {
		return "", true
	}
	if !config.ValidProfileName(name) {
		writeError(w, http.StatusBadRequest, "not a profile name: "+name)
		return "", false
	}
	return name, true
}

// profileActivate switches to a profile, or with the name "normal" (when no
// profile has that name) back to the file's own settings. A switch that
// loosens a security-sensitive setting answers 409 with needs_confirm and the
// changes until the person confirms it, as a sensitive setting does.
func (s *Server) profileActivate(w http.ResponseWriter, r *http.Request) {
	var req profileSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	name, ok := profileName(w, r, true)
	if !ok {
		return
	}
	if name == "" {
		// A profile may be called normal; then it is that one.
		var list api.ProfilesResult
		if !s.call(w, r, "profiles.list", nil, &list) {
			return
		}
		for _, p := range list.Profiles {
			if p.Name == "normal" {
				name = "normal"
			}
		}
	}
	var dry api.ProfileSwitchResult
	if !s.call(w, r, "profiles.switch", api.ProfileSwitchParams{Name: name, DryRun: true}, &dry) {
		return
	}
	if dry.Loosens && !req.ConfirmSensitive {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         "switching loosens " + dry.LoosensKey + ": confirm the switch",
			"needs_confirm": true,
			"changes":       dry.Changes,
		})
		return
	}
	var res api.ProfileSwitchResult
	if !s.call(w, r, "profiles.switch", api.ProfileSwitchParams{Name: name}, &res) {
		return
	}
	if len(res.Restart) > 0 {
		s.needsRestart("the profile changed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": res.Active, "changes": res.Changes, "restart": res.Restart, "restart_needed": s.restartList()})
}

// profileRemove removes a profile. Removing the one in force puts the file's
// own settings back, so it is judged as that switch.
func (s *Server) profileRemove(w http.ResponseWriter, r *http.Request) {
	var req profileSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	name, ok := profileName(w, r, false)
	if !ok {
		return
	}
	var list api.ProfilesResult
	if !s.call(w, r, "profiles.list", nil, &list) {
		return
	}
	if list.Active == name {
		var dry api.ProfileSwitchResult
		if !s.call(w, r, "profiles.switch", api.ProfileSwitchParams{Name: "", DryRun: true}, &dry) {
			return
		}
		if dry.Loosens && !req.ConfirmSensitive {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":         name + " is in force, and removing it loosens " + dry.LoosensKey + ": confirm",
				"needs_confirm": true,
				"changes":       dry.Changes,
			})
			return
		}
		if len(dry.Restart) > 0 {
			defer s.needsRestart("the profile changed")
		}
	}
	var res api.ProfilesResult
	if !s.call(w, r, "profiles.delete", api.ProfileParams{Name: name}, &res) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": res.Active, "profiles": res.Profiles, "restart_needed": s.restartList()})
}

// profileUnsetRequest is the body of POST /api/profiles/{name}/unset.
type profileUnsetRequest struct {
	Key              string `json:"key"`
	ConfirmSensitive bool   `json:"confirm_sensitive"`
}

// profileUnset takes a setting out of a profile. When the profile is in
// force the file's own value applies again, which loosens a sensitive
// setting as often as it tightens it, so a sensitive one asks first.
func (s *Server) profileUnset(w http.ResponseWriter, r *http.Request) {
	var req profileUnsetRequest
	if !decode(w, r, &req) {
		return
	}
	name, ok := profileName(w, r, false)
	if !ok {
		return
	}
	k, err := config.ProfileSetting(req.Key)
	if err != nil {
		writeError(w, http.StatusBadRequest, req.Key+": "+err.Error())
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
	if !s.call(w, r, "config.unset", api.ConfigUnsetParams{Key: config.ProfilesPrefix + "." + name + "." + req.Key}, &res) {
		return
	}
	if res.Reload == string(config.Restart) {
		s.needsRestart(req.Key + " changed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": req.Key, "reload": res.Reload, "restart_needed": s.restartList()})
}
