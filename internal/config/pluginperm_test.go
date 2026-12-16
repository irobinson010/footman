package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginPermissionKey(t *testing.T) {
	for _, c := range []struct {
		path      string
		id, level string
		ok        bool
	}{
		{"plugins.email.permissions.outward", "email", "outward", true},
		{"plugins.claude-sessions.permissions.act", "claude-sessions", "act", true},
		{"plugins.signal.permissions.read", "signal", "read", true},
		{"plugins.signal.permissions.destructive", "signal", "destructive", true},
		{"plugins.signal.permissions.root", "", "", false},
		{"plugins.signal.permissions", "", "", false},
		{"plugins.signal.enabled", "", "", false},
		{"plugins.Signal.permissions.read", "", "", false},
		{"plugins.-x.permissions.read", "", "", false},
		{"plugins.email.permissions.outward.extra", "", "", false},
		{"permissions.outward", "", "", false},
		{"plugin.email.permissions.outward", "", "", false},
	} {
		id, level, ok := PluginPermissionKey(c.path)
		if id != c.id || level != c.level || ok != c.ok {
			t.Errorf("PluginPermissionKey(%q) = %q, %q, %v; want %q, %q, %v", c.path, id, level, ok, c.id, c.level, c.ok)
		}
	}
}

// A plugin's own policy replaces the global one at its level only, and only
// for that plugin.
func TestConfigPluginPolicy(t *testing.T) {
	c, err := Parse([]byte(`version = 1
[permissions]
outward = "confirm"
act = "deny"
[plugins.email]
enabled = true
[plugins.email.permissions]
outward = "auto"
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		id, level string
		want      string
		own       bool
	}{
		{"email", "outward", "auto", true},
		{"email", "act", "deny", false},
		{"email", "read", "auto", false},
		{"signal", "outward", "confirm", false},
		{"", "outward", "confirm", false},
	} {
		if p, own := c.PluginPolicy(x.id, x.level); p != x.want || own != x.own {
			t.Errorf("PluginPolicy(%q, %q) = %q, %v; want %q, %v", x.id, x.level, p, own, x.want, x.own)
		}
	}
}

// The config validator reserves [plugins.<id>.permissions]: only the four
// levels, each auto, confirm or deny, and the error names the line.
func TestPluginPermissionsValidated(t *testing.T) {
	for _, c := range []struct {
		src  string
		line int
		key  string
	}{
		{"[plugins.email.permissions]\nroot = \"auto\"\n", 2, "plugins.email.permissions.root"},
		{"[plugins.email.permissions]\noutward = \"yes\"\n", 2, "plugins.email.permissions.outward"},
		{"[plugins.email.permissions]\nread = true\n", 2, "plugins.email.permissions.read"},
		{"[plugins.email]\npermissions = \"auto\"\n", 2, "plugins.email.permissions"},
	} {
		_, err := Parse([]byte(c.src))
		var es Errors
		if !errors.As(err, &es) || len(es) != 1 || es[0].Line != c.line || es[0].Key != c.key {
			t.Errorf("%q: %v; want one error on line %d for %s", c.src, err, c.line, c.key)
		}
	}
	if _, err := Parse([]byte("[plugins.email.permissions]\nread = \"auto\"\nact = \"confirm\"\ndestructive = \"deny\"\noutward = \"deny\"\n")); err != nil {
		t.Errorf("a full table: %v", err)
	}
}

// Tightening a plugin's own policy works by voice; loosening it needs a
// click. The old value is the policy in force (the global one while the
// plugin has none of its own), as core.Settings passes it.
func TestVoiceChangePluginPolicy(t *testing.T) {
	const key = "plugins.email.permissions.outward"
	for _, c := range []struct {
		old, new string
		want     Verdict
	}{
		{"auto", "confirm", VoiceAllowed},
		{"auto", "deny", VoiceAllowed},
		{"confirm", "deny", VoiceAllowed},
		{"confirm", "confirm", VoiceAllowed},
		{"deny", "confirm", VoiceNeedsClick},
		{"deny", "auto", VoiceNeedsClick},
		{"confirm", "auto", VoiceNeedsClick},
	} {
		k, v, why := VoiceChange(key, c.old, c.new)
		if v != c.want {
			t.Errorf("%s -> %s: %v (%s), want %v", c.old, c.new, v, why, c.want)
		}
		if k.Path != key || !k.Sensitive {
			t.Errorf("key = %+v", k)
		}
	}
	if _, v, why := VoicePolicy(key); v != VoiceNeedsClick || !strings.Contains(why, "email") {
		t.Errorf("VoicePolicy = %v, %q", v, why)
	}
	// Any other plugin key is still unknown to voice.
	if _, v, _ := VoicePolicy("plugins.email.host"); v != VoiceUnknown {
		t.Errorf("plugins.email.host: %v, want VoiceUnknown", v)
	}
}

func TestParseValuePluginPolicy(t *testing.T) {
	const key = "plugins.signal.permissions.outward"
	for text, want := range map[string]string{
		"deny": "deny", "Never.": "deny", "ask me first": "confirm", "confirm": "confirm", "auto": "auto", "just do it": "auto",
		"Deny": "deny", "Confirm.": "confirm", "AUTO": "auto",
	} {
		if v, err := ParseValue(key, text); err != nil || v != want {
			t.Errorf("ParseValue(%q) = %v, %v; want %q", text, v, err, want)
		}
	}
	if _, err := ParseValue(key, "sometimes"); err == nil {
		t.Error("sometimes: no error")
	}
}

func TestUnset(t *testing.T) {
	src := `version = 1
# Kate's settings
[permissions]
outward = "confirm"

[plugins.email]
enabled = true

[plugins.email.permissions]
# my own
outward = "deny" # never send mail
act = "confirm"
`
	d, err := ParseDoc([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Unset("plugins.email.permissions.outward"); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(src, "outward = \"deny\" # never send mail\n", "", 1)
	if got := string(d.Bytes()); got != want {
		t.Errorf("after Unset:\n%s\nwant:\n%s", got, want)
	}
	// Not in the file: nothing changes.
	if err := d.Unset("plugins.email.permissions.read"); err != nil || string(d.Bytes()) != want {
		t.Errorf("unset of a missing key: %v\n%s", err, d.Bytes())
	}
	// A schema key goes back to its default.
	if err := d.Unset("permissions.outward"); err != nil {
		t.Fatal(err)
	}
	c, err := Parse(d.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if p, own := c.PluginPolicy("email", "outward"); p != "confirm" || own {
		t.Errorf("email outward = %q, own %v", p, own)
	}
	if p, own := c.PluginPolicy("email", "act"); p != "confirm" || !own {
		t.Errorf("email act = %q, own %v", p, own)
	}

	// Inline tables are refused, and the doc is left as it was.
	inline := "[plugins.email]\npermissions = { outward = \"deny\" }\n"
	d, err = ParseDoc([]byte(inline))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"plugins.email.permissions.outward", "plugins.email.permissions"} {
		if err := d.Unset(key); err == nil {
			t.Errorf("Unset(%s) in an inline table: no error", key)
		}
	}
	if string(d.Bytes()) != inline {
		t.Errorf("a refused Unset changed the doc:\n%s", d.Bytes())
	}
	// A dotted key at the root is removed whole.
	d, err = ParseDoc([]byte("version = 1\nplugins.email.permissions.act = \"deny\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Unset("plugins.email.permissions.act"); err != nil || string(d.Bytes()) != "version = 1\n" {
		t.Errorf("root dotted key: %v\n%q", err, d.Bytes())
	}
}

func TestUnsetFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := UnsetFile(p, "plugins.email.permissions.act"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("UnsetFile created the file: %v", err)
	}
	if err := SetFile(p, "plugins.email.permissions.act", "deny"); err != nil {
		t.Fatal(err)
	}
	if err := UnsetFile(p, "plugins.email.permissions.act"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, own := c.PluginPolicy("email", "act"); own {
		t.Error("the plugin's own policy is still set")
	}
}

func TestPluginIDsAreSorted(t *testing.T) {
	c, err := Parse([]byte("version = 1\n[plugins.signal]\nenabled = true\n[plugins.email]\nenabled = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.PluginIDs(), ","); got != "email,signal" {
		t.Errorf("PluginIDs = %q", got)
	}
}
