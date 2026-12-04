package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/plugins"
)

func TestSettingsUIRuleMatches(t *testing.T) {
	rule := core.SettingsUIRule()
	if rule.Permission != plugins.Act {
		t.Errorf("permission = %v, want Act", rule.Permission)
	}
	cases := []struct {
		say     string
		matches bool
	}{
		{"open settings", true},
		{"Open Footman settings.", true},
		{"open the settings page", true},
		{"show settings", true},
		{"show plugins", true},
		{"show me the plugins", true},
		{"open permissions", true},
		{"open the action log", true},
		{"open footman's settings", true},
		// Not this page: other apps and ordinary commands.
		{"open system settings", false},
		{"open plugins folder", false},
		{"open firefox", false},
		{"show me the weather", false},
		{"settings", false},
		{"open", false},
	}
	for _, c := range cases {
		_, ok := rule.Match(c.say)
		if ok != c.matches {
			t.Errorf("Match(%q) = %v, want %v", c.say, ok, c.matches)
		}
	}
}

func TestSettingsUIRuleOpensTheRightSection(t *testing.T) {
	cases := []struct{ say, section string }{
		{"Footman, open settings", core.SectionSettings},
		{"footman show plugins", core.SectionPlugins},
		{"footman open permissions", core.SectionPermissions},
		{"footman show the action log", core.SectionActions},
	}
	for _, c := range cases {
		t.Run(c.say, func(t *testing.T) {
			r := newRig(t, func(_ *core.Deps, cfg *core.Config) {
				cfg.FastRules = append([]core.FastRule{core.SettingsUIRule()}, core.DefaultFastRules(nil)...)
			})
			var got []string
			r.p.SetSettingsOpener(func(_ context.Context, section string) error {
				got = append(got, section)
				return nil
			})
			r.submit(core.TriggerWake, c.say)
			equal(t, "sections", got, []string{c.section})
			equal(t, "spoken", spoken(r.tts), []string{"Opening the settings page."})
			if opened := r.launcher().Opened(); len(opened) != 0 {
				t.Errorf("the rule launched %v itself; only the opener may", opened)
			}
			if len(r.ai.Requests()) != 0 {
				t.Error("the command went to the AI")
			}
		})
	}
}

func TestSettingsUIRuleWhenSwitchedOffOrMissing(t *testing.T) {
	r := newRig(t, func(_ *core.Deps, cfg *core.Config) {
		cfg.FastRules = []core.FastRule{core.SettingsUIRule()}
	})
	r.p.SetSettingsOpener(func(context.Context, string) error { return core.ErrSettingsOff })
	r.submit(core.TriggerWake, "footman open settings")
	equal(t, "spoken", spoken(r.tts), []string{"The settings page is switched off, so set ui.web to true and restart me."})

	if err := newRig(t, nil).p.OpenSettings(""); err == nil {
		t.Error("OpenSettings with no opener succeeded")
	}
	r.p.SetSettingsOpener(func(context.Context, string) error { return errors.New("boom") })
	if err := r.p.OpenSettings("plugins"); err == nil || err.Error() != "boom" {
		t.Errorf("OpenSettings error = %v, want boom", err)
	}
}
