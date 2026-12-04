package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/plugins"
)

// The settings page sections OpenSettings knows, in the order of the page's
// menu. An empty section opens the first one.
const (
	SectionStatus      = "status"
	SectionPlugins     = "plugins"
	SectionPermissions = "permissions"
	SectionSettings    = "settings"
	SectionActions     = "actions"
)

// Sections lists the settings page's sections.
func Sections() []string {
	return []string{SectionStatus, SectionPlugins, SectionPermissions, SectionSettings, SectionActions}
}

// SettingsOpener opens the settings page, at a section, in the user's
// browser. The daemon supplies it (ADR-0072): it makes the one-time login
// link and hands it to the platform launcher. It returns ErrSettingsOff when
// the page is switched off with ui.web.
type SettingsOpener func(ctx context.Context, section string) error

// ErrSettingsOff is returned by a SettingsOpener when the settings page is
// switched off.
var ErrSettingsOff = errors.New("the settings page is switched off (ui.web)")

// SetSettingsOpener gives the pipeline the way to open the settings page.
// Without one, "open settings" says it is not available.
func (p *Pipeline) SetSettingsOpener(f SettingsOpener) {
	p.mu.Lock()
	p.settingsOpen = f
	p.mu.Unlock()
}

// OpenSettings opens the settings page in the default browser, at section
// ("status", "plugins", "permissions", "settings" or "actions"; "" for the
// first). It is the hook the voice rule and the tray menu use. It needs no
// confirmation: it opens a page on this computer that the owner's own
// one-time link unlocks.
func (p *Pipeline) OpenSettings(section string) error {
	p.mu.Lock()
	f := p.settingsOpen
	p.mu.Unlock()
	if f == nil {
		return errors.New("the settings page is not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return f(ctx, section)
}

// settingsSections maps what is said after "show" or "open" to a section.
var settingsSections = map[string]string{
	"plugins": SectionPlugins, "plugin": SectionPlugins,
	"permissions": SectionPermissions, "permission": SectionPermissions,
	"actions": SectionActions, "action log": SectionActions, "activity": SectionActions,
	"status":   SectionStatus,
	"settings": SectionSettings, "setting": SectionSettings,
}

// SettingsUIRule matches "open settings", "open Footman settings", "show
// plugins", "open the permissions page" and close variants, and opens the
// local settings page (ADR-0072). It is the Act level and runs on the user's
// own words, so it does not ask. "System settings" and other apps are not
// matched: they open as apps.
func SettingsUIRule() FastRule {
	return FastRule{Name: "settings-ui", Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		w := dropWords(dictation.NormWords(text), "please", "the", "my", "up", "page", "screen", "window", "panel")
		rest, ok := stripPrefix(w, [][]string{{"open"}, {"show", "me"}, {"show"}, {"launch"}, {"bring"}, {"go", "to"}})
		if !ok || len(rest) == 0 {
			return nil, false
		}
		rest = dropWords(rest, "footman", "footmans", "footman's")
		section, ok := settingsSections[strings.Join(rest, " ")]
		if !ok {
			return nil, false
		}
		return func(_ context.Context, p *Pipeline) (string, error) {
			if err := p.OpenSettings(section); err != nil {
				if errors.Is(err, ErrSettingsOff) {
					return "The settings page is switched off, so set ui.web to true and restart me.", nil
				}
				return "", err
			}
			return "Opening the settings page.", nil
		}, true
	}}
}
