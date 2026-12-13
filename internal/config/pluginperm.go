package config

import (
	"regexp"
	"slices"
	"strings"
)

// PermissionLevels are the four permission levels, in the order the config
// lists them (design §14).
var PermissionLevels = []string{"read", "act", "destructive", "outward"}

// pluginIDRe is the shape of a plugin id (the manifest's rule, ADR-0053).
var pluginIDRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// PluginPermissionKey splits a per-plugin policy key,
// plugins.<id>.permissions.<level>, into the plugin id and the level
// (ADR-0058, ADR-0081). ok is false for any other path, including a level
// that is not one of PermissionLevels or an id that is not a plugin id.
func PluginPermissionKey(path string) (id, level string, ok bool) {
	rest, found := strings.CutPrefix(path, PluginsPrefix+".")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 || parts[1] != "permissions" || !pluginIDRe.MatchString(parts[0]) || len(parts[0]) > 32 || !slices.Contains(PermissionLevels, parts[2]) {
		return "", "", false
	}
	return parts[0], parts[2], true
}

// pluginPermissionKey is the schema-like Key of a per-plugin policy, for the
// settings-by-voice code: a string of auto, confirm or deny that is
// security-sensitive.
func pluginPermissionKey(path, id, level string) Key {
	return Key{
		Path:        path,
		Type:        String,
		Enum:        permLevels,
		Default:     "",
		Description: "The " + id + " plugin's own policy for " + level + " actions; unset, it follows permissions." + level + " (ADR-0081).",
		Reload:      Live,
		Sensitive:   true,
	}
}

// PluginPolicy is the policy for one plugin's tools at a level (read, act,
// destructive or outward): the plugin's own plugins.<id>.permissions.<level>
// when it is set, with own true, and otherwise the global
// permissions.<level>. An empty id (a built-in tool) always gets the global
// policy. It does not apply the rules that sit on top of the policy (the
// untrusted-content rule, the not-approved rule, the speaker policy): the
// permission gate and the pipeline do.
func (c *Config) PluginPolicy(id, level string) (policy string, own bool) {
	if id != "" {
		table, _ := c.Plugin(id)["permissions"].(map[string]any)
		if p, _ := table[level].(string); slices.Contains(permLevels, p) {
			return p, true
		}
	}
	return c.String("permissions." + level), false
}
