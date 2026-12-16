package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// ProfilesPrefix is the table that holds profiles: [profiles.<name>] tables
// of settings laid over the rest of the file, and profiles.active, the one in
// force (ADR-0085).
const ProfilesPrefix = "profiles"

// ActiveProfileKey names the profile in force; empty means none (the
// settings as the rest of the file has them).
const ActiveProfileKey = ProfilesPrefix + ".active"

// profileNameRe is the shape of a profile name: lower-case words joined by
// hyphens, so "deep work mode" said aloud finds [profiles.deep-work].
var profileNameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// ValidProfileName reports whether name may name a profile: lower-case
// letters and digits, words joined by hyphens, at most 32 characters, and
// not "active", which is the key of the profile in force.
func ValidProfileName(name string) bool {
	return len(name) <= 32 && profileNameRe.MatchString(name) && name != "active"
}

// ProfileKey splits a profile setting, profiles.<name>.<key>, into the
// profile's name and the setting it overlays. ok is false for any other path,
// including a name that is not a valid profile name. The setting is not
// checked; see ProfileSetting.
func ProfileKey(path string) (name, key string, ok bool) {
	rest, found := strings.CutPrefix(path, ProfilesPrefix+".")
	if !found {
		return "", "", false
	}
	name, key, found = strings.Cut(rest, ".")
	if !found || key == "" || !ValidProfileName(name) {
		return "", "", false
	}
	return name, key, true
}

// ProfileSetting returns the schema entry of a setting a profile may hold,
// or an error saying why it may not, to follow the key: an unknown key, a secret (a profile
// switch must never move a secret), the config version, profiles.* itself
// and plugin settings (not yet).
func ProfileSetting(key string) (Key, error) {
	switch {
	case isPlugin(key):
		return Key{}, errors.New("plugin settings can't be in a profile yet")
	case key == "version" || key == ProfilesPrefix || strings.HasPrefix(key, ProfilesPrefix+"."):
		return Key{}, errors.New("can't be in a profile")
	}
	k, ok := Lookup(key)
	if !ok {
		return Key{}, errors.New(unknownMsg(key))
	}
	if k.Type == Secret {
		return Key{}, errors.New("holds a secret, which can't be in a profile")
	}
	return k, nil
}

// ActiveProfile returns the name of the profile in force, or "".
func (c *Config) ActiveProfile() string { return c.String(ActiveProfileKey) }

// Profiles lists the profiles in the file, sorted.
func (c *Config) Profiles() []string {
	out := make([]string, 0, len(c.profiles))
	for n := range c.profiles {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// HasProfile reports whether the file has a profile called name.
func (c *Config) HasProfile(name string) bool {
	_, ok := c.profiles[name]
	return ok
}

// Profile returns a copy of the settings a profile overlays, by key, or nil
// when there is no such profile. An empty profile gives an empty map.
func (c *Config) Profile(name string) map[string]any {
	p, ok := c.profiles[name]
	if !ok {
		return nil
	}
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = cloneValue(v)
	}
	return out
}

// Target is the key to write so that a change to the setting at path takes
// effect: profiles.<active>.<path> when the profile in force overlays it, and
// otherwise path itself. A change written to the file's own value would be
// hidden by the profile.
func (c *Config) Target(path string) string {
	if a := c.ActiveProfile(); a != "" {
		if _, ok := c.profiles[a][path]; ok {
			return ProfilesPrefix + "." + a + "." + path
		}
	}
	return path
}

// WithProfile returns the config as it would be with the profile called name
// in force ("" for none): the file's own values with that profile's laid over
// them. c is not changed.
func (c *Config) WithProfile(name string) (*Config, error) {
	if name != "" && !c.HasProfile(name) {
		return nil, fmt.Errorf("no profile called %s", name)
	}
	out := &Config{values: map[string]any{}, base: c.base, plugins: c.plugins, profiles: c.profiles}
	for k, v := range c.base {
		out.values[k] = v
	}
	out.values[ActiveProfileKey] = name
	for k, v := range c.profiles[name] {
		out.values[k] = v
	}
	return out, nil
}

// overlay records the file's own values and lays the active profile over
// them. It is called once, when the config is built.
func (c *Config) overlay() {
	c.base = make(map[string]any, len(c.values))
	for k, v := range c.values {
		c.base[k] = v
	}
	for k, v := range c.profiles[c.ActiveProfile()] {
		c.values[k] = v
	}
}

// ProfileChange is one setting a profile switch changes.
type ProfileChange struct {
	Key    string `json:"key"`
	Old    any    `json:"old"`
	New    any    `json:"new"`
	Reload Reload `json:"reload"`
	// Loosens: the change makes Footman less strict (see SwitchVerdict).
	Loosens bool `json:"loosens,omitempty"`
}

// ProfileChanges lists the settings that differ between from and to, by key,
// leaving out profiles.active itself. Both are usually the same file with
// different profiles in force (WithProfile).
func ProfileChanges(from, to *Config) []ProfileChange {
	keys := map[string]bool{}
	for k := range from.values {
		keys[k] = true
	}
	for k := range to.values {
		keys[k] = true
	}
	delete(keys, ActiveProfileKey)
	var out []ProfileChange
	for k := range keys {
		o, n := from.values[k], to.values[k]
		if fmt.Sprint(o) == fmt.Sprint(n) {
			continue
		}
		sk, _ := Lookup(k)
		v, _ := profileVerdict(k, o, n)
		out = append(out, ProfileChange{Key: k, Old: cloneValue(o), New: cloneValue(n), Reload: sk.Reload, Loosens: v != VoiceAllowed})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// SwitchVerdict decides whether a profile switch that makes changes may be
// made by voice (ADR-0085). It is VoiceChange applied to every change, with
// one difference: an ordinary setting that is not voice-settable (the
// microphone, a hotkey) does not hold the switch back, since the owner chose
// it when writing the profile. A change that loosens a security-sensitive
// setting makes the switch VoiceNeedsClick; one that voice may never make
// (letting the AI run commands, where "what's my public IP" asks) makes it
// VoiceNever, so it is switched only in the settings page. key and reason
// name the first change that decided it.
func SwitchVerdict(changes []ProfileChange) (v Verdict, key, reason string) {
	v = VoiceAllowed
	for _, c := range changes {
		cv, why := profileVerdict(c.Key, c.Old, c.New)
		if cv > v {
			v, key, reason = cv, c.Key, why
		}
	}
	return v, key, reason
}

// profileVerdict is VoiceChange for one setting a profile switch changes.
func profileVerdict(path string, old, new any) (Verdict, string) {
	k, v, why := VoiceChange(path, old, new)
	if v == VoiceNeedsClick && !guarded(k) {
		return VoiceAllowed, ""
	}
	if v == VoiceUnknown {
		return VoiceNeedsClick, "it is not a setting Footman knows"
	}
	return v, why
}

// guarded reports whether k is a setting whose loosening needs a click: one
// marked security-sensitive, or one under a never-by-voice prefix
// (permissions, plugins, remote access, providers, what the AI may see).
func guarded(k Key) bool {
	if k.Sensitive || k.Type == Secret || slices.Contains(neverChangeByVoice, k.Path) || neverLoosen(k.Path) {
		return true
	}
	for _, p := range neverByVoice {
		if k.Path == strings.TrimSuffix(p, ".") || strings.HasPrefix(k.Path, p) {
			return true
		}
	}
	return false
}

// RestartPending lists the restart-only settings whose value in now differs
// from their value in started, the config the daemon started with: what a
// restart would change (ADR-0085). A setting changed and then changed back
// is not in it. Sorted.
func RestartPending(started, now *Config) []string {
	if started == nil || now == nil {
		return nil
	}
	keys := map[string]bool{}
	for k := range started.values {
		keys[k] = true
	}
	for k := range now.values {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if sk, ok := Lookup(k); !ok || sk.Reload != Restart {
			continue
		}
		if fmt.Sprint(started.values[k]) != fmt.Sprint(now.values[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// RestartChanges keeps the changes that take effect only after a restart
// and that a restart would make: a restart-only setting going back to the
// value the daemon started with needs none. A nil started keeps every
// restart-only change.
func RestartChanges(started *Config, changes []ProfileChange) []ProfileChange {
	var out []ProfileChange
	for _, c := range changes {
		if c.Reload != Restart {
			continue
		}
		if started != nil && fmt.Sprint(started.values[c.Key]) == fmt.Sprint(c.New) {
			continue
		}
		out = append(out, c)
	}
	return out
}
