package manifest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
)

const full = `[plugin]
id = "troupe"
name = "Troupe"
version = "0.1.0"
description = "Queue and monitor audiobook renders"
license = "Apache-2.0"
footman = ">=0.1"

[run]
command = ["./bin/troupe-plugin"]
idle_timeout = "2m"
platforms = ["linux", "darwin"]

[permissions]
network = ["troupe.example.com:8443"]
filesystem = { read = ["~/books"], write = [] }
desktop = false
events = true
sandbox = "always"
listed_tools_only = true

[config]
url   = { type = "string", required = true, description = "Troupe server URL" }
token = { type = "secret", description = "API token" }
poll  = { type = "int", default = 5 }

[[tools]]
name = "queue_render"
permission = "act"
phrases = ["render {book}"]

[[tools]]
name = "render_status"
permission = "read"
`

func TestParseFull(t *testing.T) {
	m, err := Parse([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	if m.Plugin.ID != "troupe" || m.Plugin.Version != "0.1.0" || m.Run.Command[0] != "./bin/troupe-plugin" {
		t.Errorf("plugin = %+v run = %+v", m.Plugin, m.Run)
	}
	if time.Duration(m.Run.IdleTimeout) != 2*time.Minute {
		t.Errorf("idle = %v", time.Duration(m.Run.IdleTimeout))
	}
	if !m.Permissions.Events || m.Permissions.Sandbox != "always" || m.Permissions.Filesystem.Read[0] != "~/books" || !m.Permissions.ListedToolsOnly {
		t.Errorf("permissions = %+v", m.Permissions)
	}
	if m.Config["token"].Type != "secret" || !m.Config["url"].Required || m.Config["poll"].Default != int64(5) {
		t.Errorf("config = %+v", m.Config)
	}
	qt, ok := m.Tool("queue_render")
	if !ok || qt.Permission != plugins.Act || qt.Phrases[0] != "render {book}" {
		t.Errorf("tool = %+v %v", qt, ok)
	}
	if st, _ := m.Tool("render_status"); st.Permission != plugins.Read {
		t.Errorf("status tool = %+v", st)
	}
	if _, ok := m.Tool("nope"); ok {
		t.Error("found a tool that is not there")
	}
	if !m.SupportsPlatform("linux") || m.SupportsPlatform("windows") {
		t.Error("platform check wrong")
	}
}

func TestParseDefaults(t *testing.T) {
	m, err := Parse([]byte("[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"uvx\", \"thing\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(m.Run.IdleTimeout) != DefaultIdleTimeout || m.Permissions.Sandbox != "auto" || m.Plugin.Name != "a" || m.Permissions.ListedToolsOnly {
		t.Errorf("defaults not applied: %+v %+v", m.Run, m.Permissions)
	}
	if !m.SupportsPlatform("windows") {
		t.Error("no platform list should mean every platform")
	}
}

func TestParseErrors(t *testing.T) {
	const head = "[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n"
	tests := []struct {
		name string
		src  string
		line int // 0 = any
		want string
	}{
		{"unknown top-level key", head + "extra = 1\n", 0, "unknown key"},
		{"unknown plugin key", "[plugin]\nid = \"a\"\nversion = \"1\"\nbogus = true\n[run]\ncommand = [\"x\"]\n", 4, "unknown key plugin.bogus"},
		{"unknown tool key", head + "[[tools]]\nname = \"t\"\nlevel = \"act\"\n", 8, "unknown key"},
		{"invalid level", head + "[[tools]]\nname = \"t\"\npermission = \"root\"\n", 8, "unknown permission"},
		{"bad toml", head + "[[tools\n", 6, ""},
		{"bad duration", "[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\nidle_timeout = \"soon\"\n", 6, "invalid duration"},
		{"negative duration", head + "idle_timeout = \"-1s\"\n", 0, "negative"},
		{"no id", "[plugin]\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n", 0, "[plugin].id"},
		{"upper id", "[plugin]\nid = \"Foo\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n", 2, "[plugin].id"},
		{"no version", "[plugin]\nid = \"a\"\n[run]\ncommand = [\"x\"]\n", 0, "version is required"},
		{"no command", "[plugin]\nid = \"a\"\nversion = \"1\"\n", 0, "command is required"},
		{"command escapes", "[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"../x\"]\n", 5, "leaves the plugin folder"},
		{"bad platform", head + "platforms = [\"plan9\"]\n", 6, "unknown platform"},
		{"bad sandbox", head + "[permissions]\nsandbox = \"maybe\"\n", 7, "auto, always or never"},
		{"bad host", head + "[permissions]\nnetwork = [\"a b\"]\n", 7, "not a host"},
		{"bad source", head + "[permissions]\nnotifications = [\"*\"]\n", 7, "not a source name"},
		{"bad open host", head + "[permissions]\nopen_urls = [\"https://teams.microsoft.com\"]\n", 7, "not a host name"},
		{"bare open host", head + "[permissions]\nopen_urls = [\"localhost\"]\n", 7, "not a host name"},
		{"bad config type", head + "[config]\nk = { type = \"blob\" }\n", 7, "unknown type"},
		{"secret default", head + "[config]\nk = { type = \"secret\", default = \"x\" }\n", 7, "cannot have a default"},
		{"default mismatch", head + "[config]\nk = { type = \"int\", default = \"x\" }\n", 7, "does not match"},
		{"bad config name", head + "[config]\nBad = { type = \"string\" }\n", 7, "lowercase"},
		{"reserved permissions", head + "[config]\npermissions = { type = \"string\" }\n", 7, "Footman's own"},
		{"reserved enabled", head + "[config]\nenabled = { type = \"bool\" }\n", 7, "Footman's own"},
		{"bad footman range", "[plugin]\nid = \"a\"\nversion = \"1\"\nfootman = \"newer\"\n[run]\ncommand = [\"x\"]\n", 4, "version constraint"},
		{"duplicate tool", head + "[[tools]]\nname = \"t\"\n[[tools]]\nname = \"t\"\n", 0, "listed twice"},
		{"bad tool name", head + "[[tools]]\nname = \"has space\"\n", 0, "must be 1 to 48"},
		{"needs a missing key", head + "[config]\nk = { type = \"string\", needs = \"nope\" }\n", 7, "not another key"},
		{"needs itself", head + "[config]\nk = { type = \"string\", needs = \"k\" }\n", 7, "not another key"},
		{"needs a secret", head + "[config]\ng = { type = \"secret\" }\nk = { type = \"string\", needs = \"g\" }\n", 0, "optional, non-secret"},
		{"needs a chain", head + "[config]\na = { type = \"string\" }\nb = { type = \"string\", needs = \"a\" }\nc = { type = \"string\", needs = \"b\" }\n", 0, "one level"},
		{"empty phrase", head + "[[tools]]\nname = \"t\"\nphrases = [\" \"]\n", 0, "empty phrase"},
		{"path traversal", head + "[permissions.filesystem]\nread = [\"~/notes/../.ssh\"]\n", 7, `".." part`},
		{"relative path", head + "[permissions.filesystem]\nwrite = [\"notes\"]\n", 7, "not absolute"},
		{"whole home", head + "[permissions]\nfilesystem = { read = [\"~\"] }\n", 0, "whole home folder"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src))
			if err == nil {
				t.Fatal("no error")
			}
			var me *Error
			if !errors.As(err, &me) {
				t.Fatalf("error is %T, want *Error", err)
			}
			if tc.line != 0 && me.Line != tc.line {
				t.Errorf("line = %d, want %d (%v)", me.Line, tc.line, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err, tc.want)
			}
			if me.Line > 0 && !strings.HasPrefix(err.Error(), "footman.toml:") {
				t.Errorf("error %q does not start with the file and line", err)
			}
		})
	}
}

func TestRange(t *testing.T) {
	tests := []struct {
		rng, v string
		want   bool
	}{
		{">=0.1", "0.1.0", true},
		{">=0.1", "0.0.9", false},
		{">=0.1", "v1.2.3", true},
		{">=0.2, <1.0", "0.5.0", true},
		{">=0.2, <1.0", "1.0.0", false},
		{">0.2", "0.2.0", false},
		{"<=0.2", "0.2.0", true},
		{"0.2.1", "0.2.1", true},
		{"=0.2.1", "0.2.2", false},
		{">=0.1", "dev", true}, // a development build passes
		{">=0.1", "0.3.0-rc1+abc", true},
	}
	for _, tc := range tests {
		r, err := ParseRange(tc.rng)
		if err != nil {
			t.Fatalf("%q: %v", tc.rng, err)
		}
		if got := r.Contains(tc.v); got != tc.want {
			t.Errorf("%q contains %q = %v, want %v", tc.rng, tc.v, got, tc.want)
		}
	}
	for _, bad := range []string{"", ">=", "x", "1.2.3.4", ">=1.a"} {
		if _, err := ParseRange(bad); err == nil {
			t.Errorf("ParseRange(%q) succeeded", bad)
		}
	}
}

func TestLoad(t *testing.T) {
	if _, _, err := Load(t.TempDir()); err == nil {
		t.Error("Load of an empty folder succeeded")
	}
}

func TestAskedKeysOrder(t *testing.T) {
	const src = "[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n" +
		"[config]\nzed = { type = \"string\", required = true }\nadd = { type = \"string\", offer = true }\n" +
		"add_b = { type = \"string\", needs = \"add\" }\nadd_a = { type = \"secret\", needs = \"add\" }\nquiet = { type = \"string\" }\n"
	m, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(m.AskedKeys(), ",")
	if got != "zed,add,add_a,add_b" {
		t.Errorf("AskedKeys = %s", got)
	}
}

func TestCheckPath(t *testing.T) {
	ok := []string{"~/.claude", "~/notes/", "/srv/shared", "/run/user/1000/bus", "~/.local/share/app"}
	for _, p := range ok {
		if err := CheckPath(p); err != nil {
			t.Errorf("CheckPath(%q) = %v", p, err)
		}
	}
	bad := map[string]string{
		"":              "empty",
		"~":             "whole home folder",
		"~/":            "whole home folder",
		"~//":           "whole home folder",
		"/":             "whole computer",
		"//":            "whole computer",
		"~kate/notes":   `only "~/"`,
		"notes":         "not absolute",
		"./notes":       "not absolute",
		"~/a/../../etc": `".." part`,
		"/srv/./x":      `"." part`,
		"/proc/self":    "sets up /proc",
		"/sys":          "sets up /sys",
		"/dev/snd":      "sets up /dev",
		"~/notes\nx":    "control character",
		"/srv/x\x00y":   "control character",
	}
	for p, want := range bad {
		if err := CheckPath(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckPath(%q) = %v, want %q", p, err, want)
		}
	}
}

// ADR-0087: the inbox sources and page hosts a plugin asks for, and the
// secrets it keeps itself (a secret nobody is asked for).
func TestNotificationsOpenURLsAndKeptSecrets(t *testing.T) {
	m, err := Parse([]byte(`[plugin]
id = "teams"
version = "0.1.0"
[run]
command = ["./bin/teams-plugin"]
[permissions]
notifications = ["Teams", "Microsoft Teams"]
open_urls = ["teams.microsoft.com", "teams.cloud.microsoft"]
[config]
client_id     = { type = "string", offer = true }
password      = { type = "secret", required = true }
refresh_token = { type = "secret" }
offered       = { type = "secret", offer = true }
`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.Permissions.Notifications, ",") != "Teams,Microsoft Teams" || len(m.Permissions.OpenURLs) != 2 {
		t.Errorf("permissions = %+v", m.Permissions)
	}
	if got := m.PluginKeptKeys(); len(got) != 1 || got[0] != "refresh_token" {
		t.Errorf("kept = %v, want only refresh_token", got)
	}
}
