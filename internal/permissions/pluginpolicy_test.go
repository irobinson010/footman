package permissions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/speaker"
)

// TestPluginPolicyTable covers a plugin's own policy (ADR-0081) × the global
// policy × untrusted content × whether the plugin is approved × the speaker
// verdict, at every level. The speaker policy runs before the gate, at the
// tool's own level, as the pipeline applies it (ADR-0077); the gate then
// reads plugins.<id>.permissions.<level> before permissions.<level>. An own
// policy only stands in for the global one: it never lifts the untrusted
// content rule (ADR-0047), the question every call of an unapproved plugin
// asks (ADR-0053), click-only Destructive (ADR-0047) or the speaker limits.
func TestPluginPolicyTable(t *testing.T) {
	const none = ""
	type outcome int
	const (
		runs    outcome = iota // allowed without asking
		asks                   // asked, and the confirmer said yes
		denied                 // the policy is deny
		refused                // the speaker policy refused it; the gate never ran
	)
	names := map[outcome]string{runs: "runs", asks: "asks", denied: "denied", refused: "refused by voice"}
	levels := []plugins.Permission{plugins.Read, plugins.Act, plugins.Outward, plugins.Destructive}
	voices := []speaker.Who{speaker.Owner, speaker.Guest, speaker.Unknown}
	for _, level := range levels {
		for _, own := range []string{none, "auto", "confirm", "deny"} {
			for _, global := range []string{"auto", "confirm", "deny"} {
				for _, untrusted := range []bool{false, true} {
					for _, approved := range []bool{true, false} {
						for _, who := range voices {
							name := fmt.Sprintf("%s/own=%q/global=%s/untrusted=%v/approved=%v/%s", level, own, global, untrusted, approved, who)
							t.Run(name, func(t *testing.T) {
								src := fmt.Sprintf("version = 1\n[permissions]\n%s = %q\n", level, global)
								if own != none {
									src += fmt.Sprintf("[plugins.email]\nenabled = true\n[plugins.email.permissions]\n%s = %q\n", level, own)
								}
								cfg := mustParse(t, src)
								fc := &fakeConfirmer{d: permissions.Decision{Allowed: true, How: permissions.HowClick}}
								g := &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: fc}
								spec := plugins.ToolSpec{Name: "email__send", Permission: level, Plugin: "email", AlwaysConfirm: !approved}

								// What should happen, rule by rule.
								policy := global
								if own != none {
									policy = own
								}
								want := runs
								switch {
								// The speaker policy, at the tool's own level; an
								// unapproved plugin's tools are security-sensitive.
								case speaker.Decide(speaker.ModeLimit, who, level, !approved) != speaker.Allow:
									want = refused
								case policy == "deny":
									want = denied
								case policy == "confirm":
									want = asks
								case untrusted && level != plugins.Read:
									want = asks
								case !approved:
									want = asks
								}

								got := refused
								var err error
								if speaker.Decide(speaker.ModeLimit, who, level, !approved) == speaker.Allow {
									var how string
									how, err = g.Decide(context.Background(), spec, json.RawMessage(`{"contact":"Kate","text":"running late"}`), untrusted)
									switch {
									case errors.Is(err, permissions.ErrDenied):
										got = denied
									case err != nil:
										t.Fatalf("Decide: %v", err)
									case how == permissions.HowAuto:
										got = runs
									case how == permissions.HowClick:
										got = asks
									default:
										t.Fatalf("how = %q", how)
									}
								}
								if got != want {
									t.Fatalf("%s, want %s", names[got], names[want])
								}

								// The rules an own policy can never lift.
								if got == runs && ((untrusted && level != plugins.Read) || !approved) {
									t.Errorf("ran without asking although untrusted=%v approved=%v", untrusted, approved)
								}
								if who != speaker.Owner && level != plugins.Read && (level != plugins.Act || !approved) && got != refused {
									t.Errorf("a %s voice got past the speaker policy at %s: %s", who, level, names[got])
								}
								reqs := fc.asked()
								if got != asks {
									if len(reqs) != 0 {
										t.Errorf("asked %d times, want none", len(reqs))
									}
									if got == denied && !strings.Contains(err.Error(), keyFor(own, level)) {
										t.Errorf("error %q does not name %s", err, keyFor(own, level))
									}
									return
								}
								if len(reqs) != 1 {
									t.Fatalf("asked %d times, want once", len(reqs))
								}
								r := reqs[0]
								if r.ClickOnly != (level == plugins.Destructive) || r.Level != level {
									t.Errorf("request level %s, click only %v", r.Level, r.ClickOnly)
								}
								if policy == "confirm" && !untrusted && !strings.Contains(r.Reason, keyFor(own, level)) {
									t.Errorf("reason %q does not name %s", r.Reason, keyFor(own, level))
								}
							})
						}
					}
				}
			}
		}
	}
}

// keyFor is the key whose policy applied: the plugin's own when it has one.
func keyFor(own string, level plugins.Permission) string {
	if own != "" {
		return "plugins.email.permissions." + level.String()
	}
	return "permissions." + level.String()
}

// Another plugin, and a built-in tool of the same name, keep the global
// policy.
func TestPluginPolicyIsThePluginsOwn(t *testing.T) {
	cfg := mustParse(t, "version = 1\n[permissions]\noutward = \"confirm\"\n[plugins.email.permissions]\noutward = \"auto\"\n")
	g := &permissions.Gate{Config: func() *config.Config { return cfg }}
	for _, c := range []struct {
		plugin string
		want   error
	}{
		{"email", nil},
		{"signal", permissions.ErrNoConfirmer},
		{"", permissions.ErrNoConfirmer},
	} {
		spec := plugins.ToolSpec{Name: "send", Permission: plugins.Outward, Plugin: c.plugin}
		if _, err := g.Decide(context.Background(), spec, nil, false); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
			t.Errorf("plugin %q: %v, want %v", c.plugin, err, c.want)
		}
	}
	if p, ok := permissions.PluginPolicy(cfg, "email", plugins.Outward); p != "auto" || !ok {
		t.Errorf("PluginPolicy = %q, %v", p, ok)
	}
	if _, ok := permissions.PluginPolicy(cfg, "email", plugins.Act); ok {
		t.Error("PluginPolicy found a policy for act")
	}
}
