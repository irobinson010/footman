package permissions_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
)

func TestGuardDefaults(t *testing.T) {
	g := permissions.NewGuard(nil)
	names := []struct {
		name string
		want bool
	}{
		{"Password", true},
		{"Enter your password:", true},
		{"PASSWORD", true},
		{"New passcode", true},
		{"PIN", true},
		{"Enter PIN", true},
		{"Confirm pin code", true},
		{"API key", true},
		{"API-key", true},
		{"Your api   key here", true},
		{"Card number", true},
		{"CVV", true},
		{"Security code", true},
		{"Client secret", true},
		{"Access token", true},
		// Whole words only: neighbours that merely contain one do not match.
		{"Passport", false},
		{"Pass", false},
		{"Passwords", false},
		{"Pinterest", false},
		{"Spinner", false},
		{"Tokens remaining", false},
		{"Secretary", false},
		{"Security", false},
		{"Card", false},
		{"Number", false},
		{"Code", false},
		{"Send", false},
		{"", false},
	}
	for _, c := range names {
		if got := g.SensitiveName(c.name); got != c.want {
			t.Errorf("SensitiveName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestGuardRoleAndApp(t *testing.T) {
	g := permissions.NewGuard(nil)
	for _, role := range []string{"password text", "PASSWORD_TEXT", "AXSecureTextField", "IsPassword", "password-text"} {
		if !permissions.SensitiveRole(role) {
			t.Errorf("SensitiveRole(%q) = false", role)
		}
	}
	for _, role := range []string{"text", "entry", "push button", "terminal", ""} {
		if permissions.SensitiveRole(role) {
			t.Errorf("SensitiveRole(%q) = true", role)
		}
	}
	for _, app := range []string{"KeePassXC", "keepassxc", "org.keepassxc.KeePassXC", "Bitwarden", "1Password", "KWalletManager", "kwalletmanager5", "Seahorse", "org.gnome.seahorse.Application"} {
		if !g.SensitiveApp(app) {
			t.Errorf("SensitiveApp(%q) = false", app)
		}
	}
	for _, app := range []string{"Kate", "Firefox", "Thunderbird", "Horse Racing", ""} {
		if g.SensitiveApp(app) {
			t.Errorf("SensitiveApp(%q) = true", app)
		}
	}
	// An element is sensitive by role, name or app; a window by app or title.
	if !g.SensitiveElement("Firefox", "password text", "Login") || !g.SensitiveElement("Firefox", "text", "Your PIN") ||
		!g.SensitiveElement("KeePassXC", "text", "Title") || g.SensitiveElement("Kate", "text", "Document") {
		t.Error("SensitiveElement gave a wrong answer")
	}
	if !g.SensitiveWindow("KeePassXC", "Main") || !g.SensitiveWindow("Kate", "Enter password") || g.SensitiveWindow("Kate", "notes.txt") {
		t.Error("SensitiveWindow gave a wrong answer")
	}
}

// The words and apps come from config, so the owner's own list applies.
func TestGuardFromConfig(t *testing.T) {
	cfg := mustParse(t, "version = 1\n[handsfree]\nsecret_words = [\"iban\", \"social security number\"]\ndeny_apps = [\"Signal\"]\n")
	g := permissions.NewGuard(cfg)
	if !g.SensitiveName("IBAN") || !g.SensitiveName("Your social security number") {
		t.Error("configured words did not apply")
	}
	if g.SensitiveName("Password") {
		t.Error("the default words were still applied after the owner replaced them")
	}
	if !g.SensitiveApp("signal-desktop") || g.SensitiveApp("KeePassXC") {
		t.Error("configured apps did not apply")
	}
}

func TestScreenSnippet(t *testing.T) {
	long := strings.Repeat("word ", 60) // 300 characters
	text := long + "NEEDLE " + long
	start := strings.Index(text, "NEEDLE")
	s := permissions.ScreenSnippet(text, start, start+len("NEEDLE"))
	if !strings.Contains(s, "NEEDLE") {
		t.Fatalf("snippet lost the match: %q", s)
	}
	if n := utf8.RuneCountInString(strings.Trim(s, "…")); n > 6+2*permissions.ScreenContext {
		t.Errorf("snippet is %d characters, want at most %d", n, 6+2*permissions.ScreenContext)
	}
	if !strings.HasPrefix(s, "…") || !strings.HasSuffix(s, "…") {
		t.Errorf("snippet %q doesn't show it was cut", s)
	}
	// A short text comes back whole, on one line.
	if got := permissions.ScreenSnippet("a\nfind me\nb", 2, 9); got != "a find me b" {
		t.Errorf("short snippet = %q", got)
	}
	// Out-of-range offsets are clamped.
	if got := permissions.ScreenSnippet("abc", -5, 99); got != "abc" {
		t.Errorf("clamped snippet = %q", got)
	}
}

func TestScreenSnippetRedacts(t *testing.T) {
	key := "sk-" + strings.Repeat("a1B2", 8)
	text := "the key is " + key + " keep it safe"
	start := strings.Index(text, "key is")
	s := permissions.ScreenSnippet(text, start, start+6)
	if strings.Contains(s, "a1B2a1B2") || !strings.Contains(s, permissions.Redacted) {
		t.Errorf("snippet leaks a secret: %q", s)
	}
	// A secret cut by the edge of the context is dropped whole, never half shown.
	pad := strings.Repeat("x ", 40) // 80 characters
	text = "NEEDLE " + pad[:permissions.ScreenContext-3] + key
	got := permissions.ScreenSnippet(text, 0, 6)
	if strings.Contains(got, "sk-") {
		t.Errorf("half a secret is shown: %q", got)
	}
}

func TestScreenCaps(t *testing.T) {
	long := strings.Repeat("lorem ipsum ", 1000)
	got := permissions.ScreenText(long)
	if n := utf8.RuneCountInString(got); n > permissions.ScreenMaxChars+1 || !strings.HasSuffix(got, "…") {
		t.Errorf("ScreenText is %d characters: ...%q", n, got[len(got)-10:])
	}
	if got := permissions.ScreenText("short"); got != "short" {
		t.Errorf("short text changed: %q", got)
	}
	m, dropped := permissions.CapMatches(make([]int, 27))
	if len(m) != 20 || dropped != 7 {
		t.Errorf("CapMatches = %d kept, %d dropped", len(m), dropped)
	}
	if m, dropped := permissions.CapMatches(make([]int, 5)); len(m) != 5 || dropped != 0 {
		t.Errorf("CapMatches under the cap = %d, %d", len(m), dropped)
	}
	e, dropped := permissions.CapElements(make([]string, 100))
	if len(e) != 60 || dropped != 40 {
		t.Errorf("CapElements = %d kept, %d dropped", len(e), dropped)
	}
}

func TestIsTerminal(t *testing.T) {
	for _, app := range []string{"Konsole", "org.kde.konsole", "gnome-terminal-server", "Alacritty", "kitty", "foot", "XTerm", "WezTerm"} {
		if !permissions.IsTerminal(app, "") {
			t.Errorf("IsTerminal(%q) = false", app)
		}
	}
	if !permissions.IsTerminal("whatever", "terminal") {
		t.Error("a terminal role was not recognised")
	}
	for _, app := range []string{"Kate", "Firefox", "Footman", "Thunderbird", ""} {
		if permissions.IsTerminal(app, "text") {
			t.Errorf("IsTerminal(%q) = true", app)
		}
	}
}

func TestEffectiveLevel(t *testing.T) {
	for _, c := range []struct {
		own       plugins.Permission
		drives    bool
		untrusted bool
		want      plugins.Permission
	}{
		{plugins.Act, true, true, plugins.Outward},
		{plugins.Read, true, true, plugins.Outward},
		{plugins.Act, true, false, plugins.Act},
		{plugins.Act, false, true, plugins.Act},
		{plugins.Destructive, true, true, plugins.Destructive},
		{plugins.Outward, true, true, plugins.Outward},
	} {
		got := permissions.EffectiveLevel(plugins.ToolSpec{Name: "x", Permission: c.own, Drives: c.drives}, c.untrusted)
		if got != c.want {
			t.Errorf("EffectiveLevel(%s, drives=%v, untrusted=%v) = %s, want %s", c.own, c.drives, c.untrusted, got, c.want)
		}
	}
}

// The gate asks as Outward, with the detail of what will be driven, and honours
// outward = "deny"; a clean task keeps the tool's own level.
func TestGateDrivesTool(t *testing.T) {
	args := json.RawMessage(`{"app":"Thunderbird","target":"Send","keys":"Ctrl+Return"}`)
	spec := plugins.ToolSpec{Name: "click", Permission: plugins.Act, Drives: true}

	fc := &fakeConfirmer{d: permissions.Decision{Allowed: true, How: permissions.HowVoice}}
	g := &permissions.Gate{Confirmer: fc}
	if how, err := g.Decide(context.Background(), spec, args, false); err != nil || how != permissions.HowAuto || len(fc.asked()) != 0 {
		t.Fatalf("clean: how %q err %v asked %d", how, err, len(fc.asked()))
	}
	if _, err := g.Decide(context.Background(), spec, args, true); err != nil {
		t.Fatal(err)
	}
	r := fc.asked()[0]
	if r.Level != plugins.Outward || r.ClickOnly || !strings.Contains(r.Title, "outward") {
		t.Errorf("request = %+v, want an Outward, voice-answerable one", r)
	}
	for _, want := range []string{"drives the screen", "app: Thunderbird", "target: Send", "keys: Ctrl+Return", `"target": "Send"`} {
		if !strings.Contains(r.Detail, want) {
			t.Errorf("detail %q lacks %q", r.Detail, want)
		}
	}

	deny := &permissions.Gate{Config: func() *config.Config { return mustParse(t, "version = 1\n[permissions]\noutward = \"deny\"\n") }, Confirmer: fc}
	n := len(fc.asked())
	if _, err := deny.Decide(context.Background(), spec, args, true); err == nil || !strings.Contains(err.Error(), "permissions.outward") || len(fc.asked()) != n {
		t.Errorf("outward deny: err %v, asked %d more", err, len(fc.asked())-n)
	}
	// Untainted, deny on outward does not touch an Act tool.
	if _, err := deny.Decide(context.Background(), spec, args, false); err != nil {
		t.Errorf("clean task refused: %v", err)
	}
}

// Screen tools log the operation, app, role and counts, never typed text,
// field contents or element names.
func TestScreenLogArgs(t *testing.T) {
	got := permissions.ScreenLogArgs(json.RawMessage(`{"op":"type","app":"Kate","role":"text","count":3,"text":"my secret diary entry","name":"Dear Diary"}`))
	for _, want := range []string{`"op":"type"`, `"app":"Kate"`, `"role":"text"`, `"count":3`} {
		if !strings.Contains(got, want) {
			t.Errorf("log args %q lack %s", got, want)
		}
	}
	if strings.Contains(got, "diary") || strings.Contains(got, "Diary") {
		t.Errorf("log args leak text: %q", got)
	}
	if got := permissions.ScreenLogArgs(json.RawMessage(`not json`)); got != "" {
		t.Errorf("non-object args logged %q", got)
	}
}

func TestActionLogDropsScreenText(t *testing.T) {
	r := newRig(t, "", nil)
	args := json.RawMessage(`{"op":"type","app":"Kate","text":"dear diary, my pin is 4921"}`)
	bus.Publish(r.bus, core.ToolCalled, core.ToolRan{Turn: 1, Name: "type_text", Args: args, Result: "typed 26 characters in Kate", Drives: true, Confirmation: permissions.HowAuto})
	bus.Publish(r.bus, core.ToolCalled, core.ToolRan{Turn: 2, Name: "weather", Args: json.RawMessage(`{"city":"Lyon"}`), Result: "sunny", Confirmation: permissions.HowAuto})
	es := r.entries()
	if len(es) != 2 {
		t.Fatalf("%d entries, want 2", len(es))
	}
	if strings.Contains(es[0].Args, "diary") || !strings.Contains(es[0].Args, `"app":"Kate"`) || !strings.Contains(es[0].Args, `"op":"type"`) {
		t.Errorf("screen tool args logged as %q", es[0].Args)
	}
	if !strings.Contains(es[1].Args, "Lyon") {
		t.Errorf("an ordinary tool's args were dropped: %q", es[1].Args)
	}
}
