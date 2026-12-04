package permissions_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
)

// permissions.trusted_opens (ADR-0072) lets the built-in open_url and
// open_app run on the act policy with untrusted content in the task, and
// nothing else.
func TestGateTrustedOpens(t *testing.T) {
	act := func(name, plugin string) plugins.ToolSpec {
		return plugins.ToolSpec{Name: name, Plugin: plugin, Permission: plugins.Act}
	}
	args := json.RawMessage(`{"url":"https://example.com"}`)
	on := mustParse(t, "version = 1\n[permissions]\ntrusted_opens = true\n")
	off := mustParse(t, "version = 1\n")

	tests := []struct {
		name      string
		spec      plugins.ToolSpec
		on        bool
		untrusted bool
		asks      bool
	}{
		{"default asks after untrusted content", act("open_url", ""), false, true, true},
		{"default is auto without untrusted content", act("open_url", ""), false, false, false},
		{"on: open_url runs", act("open_url", ""), true, true, false},
		{"on: open_app runs", act("open_app", ""), true, true, false},
		{"on: another act tool still asks", act("quick_action", ""), true, true, true},
		{"on: a plugin's open_url still asks", act("open_url", "mail"), true, true, true},
		{"on: a destructive tool named open_url still asks", plugins.ToolSpec{Name: "open_url", Permission: plugins.Destructive}, true, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := off
			if tc.on {
				cfg = on
			}
			conf := &fakeConfirmer{d: permissions.Decision{Allowed: true}}
			g := &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: conf}
			how, err := g.Decide(context.Background(), tc.spec, args, tc.untrusted)
			if err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if asked := len(conf.asked()) > 0; asked != tc.asks {
				t.Errorf("asked = %v, want %v (how %q)", asked, tc.asks, how)
			}
			if !tc.asks && how != permissions.HowAuto {
				t.Errorf("how = %q, want auto", how)
			}
		})
	}
}

// The setting does not loosen the user's act policy: confirm and deny stand.
func TestGateTrustedOpensKeepsActPolicy(t *testing.T) {
	spec := plugins.ToolSpec{Name: "open_url", Permission: plugins.Act}
	cfg := mustParse(t, "version = 1\n[permissions]\nact = \"deny\"\ntrusted_opens = true\n")
	g := &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: &fakeConfirmer{}}
	if _, err := g.Decide(context.Background(), spec, nil, true); err == nil {
		t.Error("act = deny was overridden by trusted_opens")
	}
	cfg = mustParse(t, "version = 1\n[permissions]\nact = \"confirm\"\ntrusted_opens = true\n")
	conf := &fakeConfirmer{d: permissions.Decision{Allowed: true}}
	g = &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: conf}
	if _, err := g.Decide(context.Background(), spec, nil, true); err != nil || len(conf.asked()) != 1 {
		t.Errorf("act = confirm: err %v, asked %d", err, len(conf.asked()))
	}
}
