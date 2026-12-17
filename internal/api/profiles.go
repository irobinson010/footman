package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
)

// Profile is one profile in profiles.list: its name and the settings it
// overlays, by key, in their JSON form.
type Profile struct {
	Name     string         `json:"name"`
	Settings map[string]any `json:"settings"`
}

// ProfilesResult is the result of profiles.list.
type ProfilesResult struct {
	// Active is the profile in force, "" for none.
	Active   string    `json:"active"`
	Profiles []Profile `json:"profiles"`
	// RestartPending is config.set's: the restart-only settings waiting for
	// a restart.
	RestartPending []string `json:"restart_pending"`
}

// ProfileParams are the params of profiles.create and profiles.delete.
type ProfileParams struct {
	Name string `json:"name"`
}

// ProfileSwitchParams are the params of profiles.switch.
type ProfileSwitchParams struct {
	// Name is the profile to put in force; "" for none.
	Name string `json:"name"`
	// DryRun reports what the switch would change without making it.
	DryRun bool `json:"dry_run,omitempty"`
}

// ProfileSwitchResult is the result of profiles.switch.
type ProfileSwitchResult struct {
	Active  string                 `json:"active"`
	Changes []config.ProfileChange `json:"changes"`
	// Restart lists the changed settings that take effect only after a
	// restart: those whose new value differs from the one the daemon
	// started with (one going back to it needs no restart).
	Restart []string `json:"restart"`
	// RestartPending lists every restart-only setting that would differ
	// from the one the daemon started with after the switch (after it is
	// made, unless DryRun).
	RestartPending []string `json:"restart_pending"`
	// Loosens says the switch loosens a security-sensitive setting, so
	// the settings page asks before it; LoosensKey and Reason say which
	// and why.
	Loosens    bool   `json:"loosens"`
	LoosensKey string `json:"loosens_key,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func (m *methods) profilesList(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var none struct{}
	if err := DecodeParams(params, &none); err != nil {
		return nil, err
	}
	return m.profilesOf(m.d.Config.Current()), nil
}

func (m *methods) profilesOf(cfg *config.Config) ProfilesResult {
	res := ProfilesResult{Active: cfg.ActiveProfile(), Profiles: []Profile{}, RestartPending: m.d.Config.RestartPending()}
	for _, n := range cfg.Profiles() {
		p := Profile{Name: n, Settings: map[string]any{}}
		for k, v := range cfg.Profile(n) {
			p.Settings[k] = apiValue(v)
		}
		res.Profiles = append(res.Profiles, p)
	}
	return res
}

func (m *methods) profilesCreate(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p ProfileParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	cfg, err := m.d.Config.edit(func(path string) error { return config.AddProfileFile(path, p.Name) })
	if err != nil {
		return nil, profileError(err)
	}
	return m.profilesOf(cfg), nil
}

// profilesDelete removes a profile. When it is the one in force, the file's
// own settings apply again, which may loosen security: a socket client is the
// owner at the keyboard (design §29), and the settings page asks first.
func (m *methods) profilesDelete(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p ProfileParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	old := m.d.Config.Current()
	if !slices.Contains(old.Profiles(), p.Name) {
		return nil, Errorf(CodeNotFound, "there is no profile called %q", p.Name)
	}
	cfg, err := m.d.Config.edit(func(path string) error { return config.RemoveProfileFile(path, p.Name) })
	if err != nil {
		return nil, profileError(err)
	}
	permissions.PublishConfigChanges(m.d.Bus, old, cfg, core.ActorAPI, permissions.HowAuto, "profiles.delete")
	return m.profilesOf(cfg), nil
}

func (m *methods) profilesSwitch(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p ProfileSwitchParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	old := m.d.Config.Current()
	to, err := old.WithProfile(p.Name)
	if err != nil {
		return nil, &Error{Code: CodeNotFound, Message: err.Error()}
	}
	changes := config.ProfileChanges(old, to)
	res := ProfileSwitchResult{Active: old.ActiveProfile(), Changes: changes, Restart: []string{}, RestartPending: []string{}}
	if res.Changes == nil {
		res.Changes = []config.ProfileChange{}
	}
	for _, ch := range config.RestartChanges(m.d.Config.Started(), changes) {
		res.Restart = append(res.Restart, ch.Key)
	}
	if p := config.RestartPending(m.d.Config.Started(), to); p != nil {
		res.RestartPending = p
	}
	if v, key, why := config.SwitchVerdict(changes); v != config.VoiceAllowed {
		res.Loosens, res.LoosensKey, res.Reason = true, key, why
	}
	if p.DryRun {
		return res, nil
	}
	cfg, err := m.d.Config.Set(config.ActiveProfileKey, p.Name)
	if err != nil {
		return nil, profileError(err)
	}
	res.Active = cfg.ActiveProfile()
	res.RestartPending = m.d.Config.RestartPending()
	permissions.PublishConfigChanges(m.d.Bus, old, cfg, core.ActorAPI, permissions.HowAuto, "profiles.switch")
	return res, nil
}

func profileError(err error) error {
	var ce *config.Error
	if errors.As(err, &ce) {
		return &Error{Code: CodeInvalidParams, Message: err.Error()}
	}
	return err
}

// edit runs an edit of the file under the lock and reloads it.
func (f *ConfigFile) edit(change func(path string) error) (*config.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := change(f.path); err != nil {
		return nil, err
	}
	cfg, err := config.Load(f.path)
	if err != nil {
		return nil, fmt.Errorf("reload after edit: %w", err)
	}
	f.cur = cfg
	return cfg, nil
}
