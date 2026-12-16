package config

import "testing"

// Tightening is allowed by voice; loosening, and keys with no safe
// direction, need a click; secrets are never set by voice (ADR-0039).
func TestVoiceChangeTightenLoosen(t *testing.T) {
	list := func(s ...string) []string { return s }
	for _, c := range []struct {
		key      string
		old, new any
		want     Verdict
	}{
		// Ordinary keys are always allowed.
		{"replies.speak", "when-voice", "never", VoiceAllowed},
		// Permission levels: towards deny tightens.
		{"permissions.destructive", "confirm", "deny", VoiceAllowed},
		{"permissions.outward", "auto", "confirm", VoiceAllowed},
		{"permissions.read", "auto", "deny", VoiceAllowed},
		{"permissions.destructive", "deny", "confirm", VoiceNeedsClick},
		{"permissions.act", "confirm", "auto", VoiceNeedsClick},
		{"permissions.act", "auto", "bogus", VoiceNeedsClick},
		// No change is never a loosening.
		{"permissions.act", "auto", "auto", VoiceAllowed},
		// The action log: on tightens, off loosens.
		{"permissions.action_log", false, true, VoiceAllowed},
		{"permissions.action_log", true, false, VoiceNeedsClick},
		{"permissions.action_log_retention_days", int64(90), int64(30), VoiceNeedsClick},
		// Memory: off tightens.
		{"memory.enabled", true, false, VoiceAllowed},
		{"memory.enabled", false, true, VoiceNeedsClick},
		// ai.mode: towards offline tightens.
		{"ai.mode", "cloud", "local-first", VoiceAllowed},
		{"ai.mode", "local-first", "offline", VoiceAllowed},
		{"ai.mode", "cloud", "offline", VoiceAllowed},
		{"ai.mode", "offline", "cloud", VoiceNeedsClick},
		{"ai.mode", "offline", "local-first", VoiceNeedsClick},
		// commands.*: never loosened by voice, not even with a click
		// (ADR-0076); towards off tightens.
		{"commands.shell", "off", "ask", VoiceNever},
		{"commands.shell", "ask", "allowlist", VoiceNever},
		{"commands.shell", "off", "allowlist", VoiceNever},
		{"commands.shell", "allowlist", "ask", VoiceAllowed},
		{"commands.shell", "ask", "off", VoiceAllowed},
		{"commands.shell", "off", "off", VoiceAllowed},
		{"commands.allow", list("uptime", "df -h"), list("uptime"), VoiceAllowed},
		{"commands.allow", list("uptime"), list("uptime", "rm *"), VoiceNever},
		{"commands.allow", list("uptime"), list("df -h"), VoiceNever},
		{"commands.timeout", "20s", "10m", VoiceNever},
		{"commands.timeout", "20s", "10s", VoiceAllowed},
		{"commands.timeout", "1m", "30s", VoiceAllowed},
		{"commands.timeout", "20s", "20s", VoiceAllowed},
		{"commands.timeout", "20s", "0s", VoiceNever},
		{"commands.timeout", "20s", "soon", VoiceNever},
		// speaker.*: tightening by voice, loosening needs a click
		// (ADR-0077), like permissions.*.
		{"speaker.mode", "off", "limit", VoiceAllowed},
		{"speaker.mode", "limit", "owner-only", VoiceAllowed},
		{"speaker.mode", "off", "owner-only", VoiceAllowed},
		{"speaker.mode", "owner-only", "limit", VoiceNeedsClick},
		{"speaker.mode", "limit", "off", VoiceNeedsClick},
		{"speaker.mode", "limit", "limit", VoiceAllowed},
		{"speaker.mode", "limit", "anyone", VoiceNeedsClick},
		{"speaker.threshold", 0.5, 0.6, VoiceAllowed},
		{"speaker.threshold", 0.5, 0.4, VoiceNeedsClick},
		{"speaker.threshold", 0.5, 0.5, VoiceAllowed},
		{"speaker.guest_minutes", int64(60), int64(30), VoiceAllowed},
		{"speaker.guest_minutes", int64(60), int64(120), VoiceNeedsClick},
		{"speaker.adapt", true, false, VoiceAllowed},
		{"speaker.adapt", false, true, VoiceNeedsClick},
		// net.public_ip_url: never by voice, not even with a click.
		{"net.public_ip_url", "https://ifconfig.me/ip", "https://example.com/ip", VoiceNever},
		{"net.public_ip_url", "https://ifconfig.me/ip", "https://ifconfig.me/ip", VoiceNever},
		// ai.web_search: off tightens by voice, on needs a click.
		{"ai.web_search", true, false, VoiceAllowed},
		{"ai.web_search", false, true, VoiceNeedsClick},
		{"ai.web_search", true, true, VoiceAllowed},
		// The notification inbox is switched on and styled by voice, as the
		// owner asked (ADR-0054); which apps it covers is a click.
		{"notifications.enabled", false, true, VoiceAllowed},
		{"notifications.announce", "sender", "full", VoiceAllowed},
		{"notifications.quiet_hours", "", "22:00-07:00", VoiceAllowed},
		{"notifications.apps", list(), list("Teams"), VoiceNeedsClick},
		{"notifications.keep", int64(50), int64(500), VoiceNeedsClick},
		// ai.provider decides which service gets the owner's words: a
		// preset such as openai is sent the request even with no key set
		// (#215).
		{"ai.provider", "ollama", "openai", VoiceNeedsClick},
		{"ai.provider", "claude", "ollama", VoiceNeedsClick},
		// user.location is plain text the user may say.
		{"user.location", "", "Raleigh", VoiceAllowed},
		// Context: removing items tightens, adding loosens.
		{"context.cloud", list("clipboard", "selection"), list("selection"), VoiceAllowed},
		{"context.cloud", list("clipboard"), list(), VoiceAllowed},
		{"context.cloud", list("all"), list("clipboard", "window_title"), VoiceAllowed},
		{"context.cloud", list(), list("clipboard"), VoiceNeedsClick},
		{"context.cloud", list("clipboard"), list("selection"), VoiceNeedsClick},
		{"context.local", list("clipboard"), list("all"), VoiceNeedsClick},
		{"context.local", list("window_title", "clipboard", "selection"), list("all"), VoiceNeedsClick}, // "all" also covers items added later
		{"context.cloud", list("system"), list(), VoiceAllowed},                                         // "stop telling the AI about my computer"
		{"context.cloud", list(), list("system"), VoiceNeedsClick},
		{"context.cloud", list("all"), list("window_title", "clipboard", "selection"), VoiceAllowed}, // all minus system
		{"context.local", list("system", "clipboard"), list("system"), VoiceAllowed},
		// The screen item (ADR-0046 section 9): "stop telling the cloud about my
		// screen" works at once, adding it needs a click, and "all" covers it.
		{"context.cloud", list("system", "screen"), list("system"), VoiceAllowed},
		{"context.cloud", list("screen"), list(), VoiceAllowed},
		{"context.cloud", list("all"), list("system", "window_title", "clipboard", "selection"), VoiceAllowed}, // all minus screen
		{"context.cloud", list("system"), list("system", "screen"), VoiceNeedsClick},
		{"context.local", list(), list("screen"), VoiceNeedsClick},
		{"context.local", list("system", "screen"), list("all"), VoiceNeedsClick},
		{"context.cloud", list("screen"), list("screen"), VoiceAllowed}, // no change
		// Sensitive-field settings: more words or apps tightens, fewer loosens.
		{"handsfree.secret_words", list("password", "PIN"), list("password", "PIN", "iban"), VoiceAllowed},
		{"handsfree.secret_words", list("password", "PIN"), list("PIN", "password", "IBAN"), VoiceAllowed},
		{"handsfree.secret_words", list("password", "PIN"), list("password"), VoiceNeedsClick},
		{"handsfree.secret_words", list("password", "PIN"), list("password", "iban"), VoiceNeedsClick},
		{"handsfree.deny_apps", list("KeePassXC"), list("KeePassXC", "Signal"), VoiceAllowed},
		{"handsfree.deny_apps", list("KeePassXC"), list(), VoiceNeedsClick},
		{"handsfree.deny_apps", list("KeePassXC", "Bitwarden"), list("Bitwarden", "Signal"), VoiceNeedsClick},
		// No safe direction: always a click.
		{"web.listen", "127.0.0.1:7878", "127.0.0.1:7879", VoiceNeedsClick},
		{"ai.providers.x.url", "", "http://x", VoiceNeedsClick},
		{"ai.budget.x.monthly_usd", 10.0, 5.0, VoiceNeedsClick},
		// Secrets: never.
		{"ai.providers.x.api_key", nil, "keychain:x", VoiceNever},
		// Unknown.
		{"no.such.key", nil, "x", VoiceUnknown},
	} {
		if _, got, why := VoiceChange(c.key, c.old, c.new); got != c.want {
			t.Errorf("%s %v → %v = %v (%s), want %v", c.key, c.old, c.new, got, why, c.want)
		} else if got == VoiceNeedsClick && why == "" {
			t.Errorf("%s: no reason given", c.key)
		}
	}
}

func TestVoicePolicyDirectionless(t *testing.T) {
	if _, v, _ := VoicePolicy("permissions.act"); v != VoiceNeedsClick {
		t.Errorf("permissions.act = %v", v)
	}
	if _, v, _ := VoicePolicy("ai.providers.x.api_key"); v != VoiceNever {
		t.Errorf("api_key = %v", v)
	}
}

func TestContextAllows(t *testing.T) {
	for _, c := range []struct {
		list []string
		item string
		want bool
	}{
		{nil, "system", false},
		{[]string{"system"}, "system", true},
		{[]string{"clipboard"}, "system", false},
		{[]string{"all"}, "system", true},
		{[]string{"all"}, "clipboard", true},
	} {
		if got := ContextAllows(c.list, c.item); got != c.want {
			t.Errorf("ContextAllows(%v, %q) = %v, want %v", c.list, c.item, got, c.want)
		}
	}
	if d := Defaults().Strings("context.cloud"); !ContextAllows(d, "system") {
		t.Errorf("context.cloud defaults to %v, want system on (ADR-0043)", d)
	}
}

func TestParseValueEnumUnderscores(t *testing.T) {
	v, err := ParseValue("context.cloud", "window title and clipboard")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := v.([]string); !ok || len(got) != 2 || got[0] != "window_title" || got[1] != "clipboard" {
		t.Errorf("got %#v", v)
	}
}

// commands.allow items must be valid patterns, and net.public_ip_url a web
// address (ADR-0076).
func TestCommandsSettingsValidate(t *testing.T) {
	for _, bad := range []string{
		"[commands]\nallow = [\"uptime; rm -rf ~\"]\n",
		"[commands]\nallow = [\"*\"]\n",
		"[commands]\nallow = [\"ls | sh\"]\n",
		"[commands]\nshell = \"on\"\n",
		"[net]\npublic_ip_url = \"ftp://example.com\"\n",
		"[net]\npublic_ip_url = \"ifconfig.me\"\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) = nil error", bad)
		}
	}
	c, err := Parse([]byte("[commands]\nshell = \"allowlist\"\nallow = [\"git log *\", \"uptime\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.String("commands.shell") != "allowlist" || len(c.Strings("commands.allow")) != 2 {
		t.Errorf("parsed %v %v", c.String("commands.shell"), c.Strings("commands.allow"))
	}
	if d := Defaults(); d.String("commands.shell") != "off" || d.String("net.public_ip_url") != "https://ifconfig.me/ip" || d.String("commands.timeout") != "20s" {
		t.Error("defaults changed")
	}
	for _, path := range []string{"speaker.mode", "speaker.threshold", "speaker.guest_minutes", "speaker.adapt"} {
		if k, _ := Lookup(path); !k.VoiceSettable || !k.Sensitive {
			t.Errorf("%s: voice settable %v, sensitive %v", path, k.VoiceSettable, k.Sensitive)
		}
	}
	if d := Defaults(); d.String("speaker.mode") != "off" || d.Float("speaker.threshold") != 0.6 || d.Int("speaker.guest_minutes") != 60 || !d.Bool("speaker.adapt") {
		t.Error("speaker defaults changed")
	}
	k, _ := Lookup("commands.shell")
	if k.VoiceSettable || !k.Sensitive {
		t.Errorf("commands.shell: voice settable %v, sensitive %v", k.VoiceSettable, k.Sensitive)
	}
}
