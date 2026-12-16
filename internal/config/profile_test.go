package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const profilesFile = `# my settings
version = 1

[replies]
speak = "when-voice" # out loud

[permissions]
act = "auto"

[profiles]
active = "work"

# Quiet, careful work days.
[profiles.work]
replies.speak = "never"
permissions.act = "confirm"
input.dictate.key = "F9"

[profiles.gaming]
input.wake_word = false
notifications.enabled = false

[profiles.home]
`

func TestProfilesOverlayTheirSettings(t *testing.T) {
	c, err := Parse([]byte(profilesFile))
	if err != nil {
		t.Fatal(err)
	}
	if c.ActiveProfile() != "work" {
		t.Fatalf("active = %q", c.ActiveProfile())
	}
	if got := strings.Join(c.Profiles(), ","); got != "gaming,home,work" {
		t.Errorf("profiles = %s (an empty profile counts too)", got)
	}
	// The active profile's values win; the rest come from the file.
	if c.String("replies.speak") != "never" || c.String("permissions.act") != "confirm" || c.String("input.dictate.key") != "F9" {
		t.Errorf("overlay not applied: speak=%s act=%s key=%s", c.String("replies.speak"), c.String("permissions.act"), c.String("input.dictate.key"))
	}
	if !c.Bool("input.wake_word") {
		t.Error("an inactive profile's value leaked")
	}
	if p := c.Profile("gaming"); len(p) != 2 || p["input.wake_word"] != false {
		t.Errorf("gaming = %v", p)
	}
	if p := c.Profile("home"); p == nil || len(p) != 0 {
		t.Errorf("home = %v", p)
	}

	// Without a profile in force, the file's own values.
	n, err := c.WithProfile("")
	if err != nil {
		t.Fatal(err)
	}
	if n.String("replies.speak") != "when-voice" || n.String("permissions.act") != "auto" || n.ActiveProfile() != "" {
		t.Errorf("normal: speak=%s act=%s", n.String("replies.speak"), n.String("permissions.act"))
	}
	if c.String("replies.speak") != "never" {
		t.Error("WithProfile changed the config it was called on")
	}
	if _, err := c.WithProfile("nope"); err == nil {
		t.Error("switching to a missing profile worked")
	}
}

func TestProfileValidation(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"unknown key", "[profiles.work]\nreplies.loud = true\n", "profiles.work.replies.loud: unknown key"},
		{"bad type", "[profiles.work]\nreplies.speak = 3\n", "profiles.work.replies.speak: must be a string"},
		{"bad enum", "[profiles.work]\nreplies.speak = \"shout\"\n", "profiles.work.replies.speak"},
		{"secret", "[profiles.work]\nai.providers.claude.api_key = \"keychain:x\"\n", "holds a secret"},
		{"version", "[profiles.work]\nversion = 1\n", "can't be in a profile"},
		{"nested profile", "[profiles.work]\nprofiles.active = \"home\"\n", "can't be in a profile"},
		{"plugin key", "[profiles.work]\nplugins.email.enabled = true\n", "plugin settings can't be in a profile"},
		{"bad name", "[profiles.Work_Days]\nreplies.speak = \"never\"\n", "a profile name is"},
		{"reserved name", "[profiles]\nactive = \"\"\n[profiles.active2]\n[profiles.x]\nactive = 1\n", "unknown key"},
		{"not a table", "[profiles]\nwork = 3\n", "each profile needs its own table"},
		{"missing active", "[profiles]\nactive = \"work\"\n", `no profile called "work"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.src))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
	// The line of the bad key is named.
	_, err := Parse([]byte("version = 1\n\n[profiles.work]\nreplies.speak = \"shout\"\n"))
	if err == nil || !strings.Contains(err.Error(), "4:") {
		t.Errorf("err = %v, want line 4", err)
	}
}

func TestProfileChangesAndRestart(t *testing.T) {
	c, err := Parse([]byte(profilesFile))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := c.WithProfile("gaming")
	changes := ProfileChanges(c, g)
	got := map[string]ProfileChange{}
	for _, ch := range changes {
		got[ch.Key] = ch
	}
	// Leaving work puts its keys back; gaming adds its own.
	for _, k := range []string{"replies.speak", "permissions.act", "input.dictate.key", "input.wake_word"} {
		if _, ok := got[k]; !ok {
			t.Errorf("%s missing from %v", k, changes)
		}
	}
	// notifications.enabled is off in both, so it is no change.
	if len(changes) != 4 {
		t.Errorf("changes = %v", changes)
	}
	if _, ok := got[ActiveProfileKey]; ok {
		t.Error("profiles.active is listed as a change")
	}
	if got["input.dictate.key"].Reload != Restart || got["replies.speak"].Reload != Live {
		t.Errorf("reload: %+v", got)
	}
	if ch := got["permissions.act"]; ch.Old != "confirm" || ch.New != "auto" || !ch.Loosens {
		t.Errorf("permissions.act = %+v, want a loosening confirm → auto", ch)
	}
	if got["replies.speak"].Loosens || got["input.dictate.key"].Loosens {
		t.Error("an ordinary setting counted as loosening")
	}
}

func TestRestartPendingComparesWithTheStart(t *testing.T) {
	started, err := Parse([]byte(profilesFile)) // work, with input.dictate.key = "F9"
	if err != nil {
		t.Fatal(err)
	}
	gaming, _ := started.WithProfile("gaming")
	if got := RestartPending(started, gaming); strings.Join(got, ",") != "input.dictate.key" {
		t.Errorf("pending in gaming = %v", got)
	}
	changes := ProfileChanges(started, gaming)
	if got := RestartChanges(started, changes); len(got) != 1 || got[0].Key != "input.dictate.key" {
		t.Errorf("restart changes into gaming = %+v", got)
	}
	// Back to work: the dictate key is what Footman started with.
	work, _ := gaming.WithProfile("work")
	if got := RestartPending(started, work); len(got) != 0 {
		t.Errorf("pending back in work = %v", got)
	}
	if got := RestartChanges(started, ProfileChanges(gaming, work)); len(got) != 0 {
		t.Errorf("restart changes back into work = %+v", got)
	}
	// Without a start to compare with, every restart-only change counts.
	if got := RestartChanges(nil, ProfileChanges(gaming, work)); len(got) != 1 {
		t.Errorf("restart changes with no start = %+v", got)
	}
}

func TestSwitchVerdict(t *testing.T) {
	for _, c := range []struct {
		name, from, to string
		want           Verdict
		key            string
	}{
		{"ordinary settings, even ones voice can't set", `input.microphone = "usb"` + "\n" + `replies.speak = "never"`, ``, VoiceAllowed, ""},
		{"tightening only", ``, `permissions.act = "deny"` + "\n" + `speaker.mode = "owner-only"`, VoiceAllowed, ""},
		{"loosening a permission", `permissions.act = "deny"`, ``, VoiceNeedsClick, "permissions.act"},
		{"loosening what the AI may see", ``, `context.cloud = ["all"]`, VoiceNeedsClick, "context.cloud"},
		{"a provider setting", ``, `ai.mode = "cloud"` + "\n" + `ai.providers.local.model = "m"`, VoiceNeedsClick, "ai.providers.local.model"},
		{"letting the AI run commands", ``, `commands.shell = "allowlist"`, VoiceNever, "commands.shell"},
		{"never by voice wins over a click", `permissions.act = "deny"`, `commands.shell = "ask"`, VoiceNever, "commands.shell"},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := "[permissions]\nact = \"confirm\"\n[commands]\nshell = \"off\"\n[profiles.a]\n" + c.from + "\n[profiles.b]\n" + c.to + "\n"
			cfg, err := Parse([]byte(src))
			if err != nil {
				t.Fatal(err)
			}
			a, _ := cfg.WithProfile("a")
			b, _ := cfg.WithProfile("b")
			v, key, why := SwitchVerdict(ProfileChanges(a, b))
			if v != c.want || key != c.key {
				t.Errorf("verdict = %v %q (%s), want %v %q", v, key, why, c.want, c.key)
			}
			if v != VoiceAllowed && why == "" {
				t.Error("no reason given")
			}
		})
	}
}

func TestProfileEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(profilesFile), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// A new key goes into the profile's own table as a dotted key.
	if err := SetFile(path, "profiles.gaming.replies.speak", "always"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(), "[profiles.gaming]\ninput.wake_word = false\nnotifications.enabled = false\nreplies.speak = \"always\"\n") {
		t.Errorf("after set:\n%s", read())
	}
	// A profile with no settings yet gets its first one.
	if err := SetFile(path, "profiles.home.speaker.mode", "limit"); err != nil {
		t.Fatal(err)
	}
	// An existing one is changed in place.
	if err := SetFile(path, "profiles.work.replies.speak", "always"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("%v\n%s", err, read())
	}
	if c.Profile("home")["speaker.mode"] != "limit" || c.String("replies.speak") != "always" {
		t.Errorf("home = %v, speak = %s", c.Profile("home"), c.String("replies.speak"))
	}
	for _, bad := range []struct {
		key string
		v   any
	}{{"profiles.work.ai.providers.claude.api_key", "keychain:x"}, {"profiles.work.replies.speak", "shout"}, {"profiles.work.nope", true}} {
		if err := SetFile(path, bad.key, bad.v); err == nil {
			t.Errorf("set %s worked", bad.key)
		}
	}

	// Target: a key the active profile holds is written there.
	if got := c.Target("permissions.act"); got != "profiles.work.permissions.act" {
		t.Errorf("target = %s", got)
	}
	if got := c.Target("user.name"); got != "user.name" {
		t.Errorf("target = %s", got)
	}

	// Add and remove profiles; comments elsewhere are kept.
	if err := AddProfileFile(path, "deep-work"); err != nil {
		t.Fatal(err)
	}
	if err := AddProfileFile(path, "deep-work"); err == nil {
		t.Error("added the same profile twice")
	}
	if err := AddProfileFile(path, "Deep Work"); err == nil {
		t.Error("added a badly named profile")
	}
	if err := RemoveProfileFile(path, "gaming"); err != nil {
		t.Fatal(err)
	}
	// Removing the profile in force removes profiles.active with it.
	if err := RemoveProfileFile(path, "work"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveProfileFile(path, "work"); err == nil {
		t.Error("removed a missing profile")
	}
	c, err = Load(path)
	if err != nil {
		t.Fatalf("%v\n%s", err, read())
	}
	if got := strings.Join(c.Profiles(), ","); got != "deep-work,home" || c.ActiveProfile() != "" || c.String("replies.speak") != "when-voice" {
		t.Errorf("profiles = %s, active = %q, speak = %s\n%s", got, c.ActiveProfile(), c.String("replies.speak"), read())
	}
	text := read()
	if !strings.Contains(text, "# my settings") || !strings.Contains(text, "# out loud") || strings.Contains(text, "wake_word") {
		t.Errorf("after removing:\n%s", text)
	}
}

// A profile written as dotted keys under [profiles], or at the top of the
// file, can be edited like one written as its own table.
func TestEditProfilesWrittenAsDottedKeys(t *testing.T) {
	for name, src := range map[string]string{
		"under [profiles]": "version = 1\n\n[profiles]\nactive = \"work\"\n# work days\nwork.replies.speak = \"never\"\nwork.input.wake_word = false\ngaming.input.wake_word = false\n",
		"at the top":       "version = 1\nprofiles.active = \"work\"\nprofiles.work.replies.speak = \"never\"\nprofiles.work.input.wake_word = false\nprofiles.gaming.input.wake_word = false\n\n[replies]\nspeak = \"when-voice\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, step := range []struct {
				what string
				do   func() error
			}{
				{"change a setting", func() error { return SetFile(p, "profiles.work.replies.speak", "always") }},
				{"add a setting", func() error { return SetFile(p, "profiles.work.permissions.act", "deny") }},
				{"add one to another profile", func() error { return SetFile(p, "profiles.gaming.input.dictate.key", "F9") }},
				{"take one out", func() error { return UnsetFile(p, "profiles.work.input.wake_word") }},
				{"add a profile", func() error { return AddProfileFile(p, "home") }},
				{"add to the new profile", func() error { return SetFile(p, "profiles.home.replies.speak", "never") }},
				{"remove a profile", func() error { return RemoveProfileFile(p, "gaming") }},
			} {
				if err := step.do(); err != nil {
					b, _ := os.ReadFile(p)
					t.Fatalf("%s: %v\n%s", step.what, err, b)
				}
			}
			c, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			work := c.Profile("work")
			if work["replies.speak"] != "always" || work["permissions.act"] != "deny" || len(work) != 2 {
				t.Errorf("work = %v", work)
			}
			if c.Profile("home")["replies.speak"] != "never" || c.HasProfile("gaming") {
				t.Errorf("profiles = %v, home = %v", c.Profiles(), c.Profile("home"))
			}
			if c.String("permissions.act") != "deny" {
				t.Errorf("the work profile in force does not apply: permissions.act = %s", c.String("permissions.act"))
			}
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "[profiles.work]") {
				t.Errorf("the profile was written twice:\n%s", b)
			}
			if name == "under [profiles]" && !strings.Contains(string(b), "# work days\n") {
				t.Errorf("a comment was lost:\n%s", b)
			}
		})
	}
}
