package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/plugins"
)

// ProfilesRule is the name of the fast-path rule for profiles. The speaker
// policy counts it as security-sensitive, like the settings rule: a guest
// or an unknown voice cannot switch profiles (ADR-0077, ADR-0085).
const ProfilesRule = "profiles"

// normalProfile is the word for "no profile": the file's own settings.
const normalProfile = "normal"

// SwitchProfile switches to the profile called name, or to none ("") so the
// file's own settings apply again (ADR-0085). The switch is judged as one
// change per setting it changes: if every one tightens security or touches
// only ordinary settings, it is made at once; if one loosens a
// security-sensitive setting, it becomes a click confirmation and is made,
// as asked, only on Allow; and one that voice may never make (letting the AI
// run commands) is refused, to be made on the settings page.
func (s *Settings) SwitchProfile(name string) (string, Status) {
	cfg := s.Store.Current()
	if name != "" && !cfg.HasProfile(name) {
		return s.noProfile(cfg, name), Invalid
	}
	cur := cfg.ActiveProfile()
	if cur == name {
		if name == "" {
			return "You're already on your normal settings.", Changed
		}
		return capital(profileLabel(name)) + " is already on.", Changed
	}
	to, err := cfg.WithProfile(name)
	if err != nil {
		return fmt.Sprintf("I can't switch: %v.", err), Invalid
	}
	changes := config.ProfileChanges(cfg, to)
	verdict, key, why := config.SwitchVerdict(changes)
	target := profileTarget(name)
	switch verdict {
	case config.VoiceAllowed:
		return s.switchTo(name, "voice", "switched by voice", config.VoiceAllowed)
	case config.VoiceNever:
		return fmt.Sprintf("I won't switch to %s by voice because it would change %s, and %s. Switch on the Settings page instead.",
			target, spoken(key), why), Refused
	}
	reason := fmt.Sprintf("switching to %s would change %s from %s to %s, and %s", target, key, show(cfg.Get(key)), show(to.Get(key)), why)
	if s.Confirm == nil {
		return fmt.Sprintf("I won't switch to %s by voice because it would loosen %s, and I can't ask for a confirmation right now. Switch on the Settings page instead.",
			target, spoken(key)), Refused
	}
	id, err := s.Confirm.AskSetting(ConfirmRequest{Key: config.ActiveProfileKey, Old: cur, New: name, Reason: reason},
		func(allowed bool, how string) {
			var text string
			switch {
			case allowed:
				// Judged again: the profile may have been edited since
				// the click was asked for, and a click never lets voice
				// make a change it may never make (ADR-0076).
				text, _ = s.switchTo(name, how, "switched by voice, confirmed by click", config.VoiceNeedsClick)
			case how == "timeout":
				text = fmt.Sprintf("Nobody confirmed the switch to %s in time, so I left things as they were.", target)
			default:
				text = fmt.Sprintf("The switch to %s was not allowed, so I left things as they were.", target)
			}
			if s.Told != nil {
				s.Told(text)
			}
		})
	if err != nil {
		return fmt.Sprintf("I won't switch to %s by voice because it would loosen %s, and asking for a confirmation failed: %v.", target, spoken(key), err), Refused
	}
	return fmt.Sprintf("I won't switch to %s by voice because it would loosen %s. Click Allow on the notification, or run footman confirm allow %s, to go ahead.",
		target, spoken(key), id), Refused
}

// switchTo makes name the profile in force and says what changed: the
// settings that take effect only after a restart are named. The switch is
// judged again against the config as it is now, and is not made when its
// verdict is stricter than allowed (VoiceAllowed for a switch by voice
// alone, VoiceNeedsClick after a click): the file may have changed since
// the switch was judged, by a hand edit or on the settings page.
func (s *Settings) switchTo(name, how, reason string, allowed config.Verdict) (string, Status) {
	cfg := s.Store.Current()
	to, err := cfg.WithProfile(name)
	if err != nil {
		return fmt.Sprintf("I couldn't switch: %v.", err), Invalid
	}
	changes := config.ProfileChanges(cfg, to)
	if v, key, why := config.SwitchVerdict(changes); v > allowed {
		return fmt.Sprintf("I didn't switch to %s because it would now change %s, and %s. Switch on the Settings page instead.",
			profileTarget(name), spoken(key), why), Refused
	}
	old := cfg.ActiveProfile()
	if _, err := s.Store.Set(config.ActiveProfileKey, name); err != nil {
		return fmt.Sprintf("I couldn't switch to %s: %v.", profileTarget(name), err), Invalid
	}
	if s.Bus != nil {
		bus.Publish(s.Bus, SettingChanged, SettingChange{Key: config.ActiveProfileKey, Old: old, New: name, Actor: ActorOwner, How: how, Reason: reason})
		for _, c := range changes {
			bus.Publish(s.Bus, SettingChanged, SettingChange{
				Key: c.Key, Old: ValueText(c.Old), New: ValueText(c.New), Actor: ActorOwner, How: how, Reason: reason,
			})
		}
	}
	reply := capital(profileLabel(name)) + " is on."
	if name == "" {
		reply = "Back to your normal settings."
	}
	var started *config.Config
	if st, ok := s.Store.(interface{ Started() *config.Config }); ok {
		started = st.Started()
	}
	return reply + RestartNote(config.RestartChanges(started, changes)), Changed
}

// RestartNote is the sentence that names the settings a profile switch
// changed that take effect only after Footman restarts, or "".
func RestartNote(changes []config.ProfileChange) string {
	var keys []string
	for _, c := range changes {
		if c.Reload == config.Restart {
			keys = append(keys, spoken(c.Key))
		}
	}
	switch len(keys) {
	case 0:
		return ""
	case 1:
		return " " + capital(keys[0]) + " takes effect after Footman restarts."
	}
	if len(keys) > 3 {
		keys = append(keys[:3], fmt.Sprintf("%d more", len(keys)-3))
	}
	return " " + capital(strings.Join(keys[:len(keys)-1], ", ")) + " and " + keys[len(keys)-1] + " take effect after Footman restarts."
}

// ProfileStatus answers "what profile is on".
func (s *Settings) ProfileStatus() string {
	cfg := s.Store.Current()
	names := cfg.Profiles()
	if len(names) == 0 {
		return "You have no profiles. Add one on the Settings page."
	}
	cur := "You're on your normal settings."
	if a := cfg.ActiveProfile(); a != "" {
		cur = capital(profileLabel(a)) + " is on."
	}
	return cur + " Your profiles are " + joinAnd(names) + "."
}

func (s *Settings) noProfile(cfg *config.Config, name string) string {
	names := cfg.Profiles()
	if len(names) == 0 {
		return fmt.Sprintf("I don't have a profile called %s. Add profiles on the Settings page.", strings.ReplaceAll(name, "-", " "))
	}
	return fmt.Sprintf("I don't have a profile called %s. Your profiles are %s.", strings.ReplaceAll(name, "-", " "), joinAnd(names))
}

// profileLabel is how a profile is said: "work mode", "deep work mode".
func profileLabel(name string) string {
	return strings.ReplaceAll(name, "-", " ") + " mode"
}

// profileTarget is what a switch goes to, said aloud.
func profileTarget(name string) string {
	if name == "" {
		return "your normal settings"
	}
	return profileLabel(name)
}

func joinAnd(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = strings.ReplaceAll(n, "-", " ")
	}
	if len(out) == 1 {
		return out[0]
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// spokenProfile maps what was said for a profile ("deep work", "Normal")
// onto a profile name in cfg, "" for the normal settings. "Normal",
// "default" and "none" are the normal settings unless a profile has that
// name.
func spokenProfile(cfg *config.Config, words []string) (string, bool) {
	name := strings.Join(words, "-")
	if name == "" {
		return "", false
	}
	if cfg.HasProfile(name) {
		return name, true
	}
	switch name {
	case normalProfile, "default", "none", "off", "usual", "regular":
		return "", true
	}
	return "", false
}

// profileFromValue reads a value given for profiles.active by the AI or
// "set profiles active to work" into a profile name, "" for none.
func (s *Settings) profileFromValue(text string) (string, bool) {
	var words []string
	for _, w := range strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(text)) {
		if n := dictation.Norm(w); n != "" && n != "mode" && n != "profile" {
			words = append(words, n)
		}
	}
	if len(words) == 0 {
		return "", true
	}
	return spokenProfile(s.Store.Current(), words)
}

var (
	// profileOn are the words before a profile's name that switch to it.
	profileOn = [][]string{
		{"switch", "to"}, {"switch", "into"}, {"change", "to"}, {"go", "to"}, {"go", "into"}, {"put", "me", "in"},
		{"turn", "on"}, {"switch", "on"}, {"enter"}, {"start"}, {"use"}, {"activate"}, {"enable"},
	}
	// profileOnBare are the words after which a profile's bare name, with
	// no "mode" or "profile" after it, switches to it ("switch to work").
	// Other verbs ("start", "use", "go to", "enable") need "mode" or
	// "profile", since they begin other commands too.
	profileOnBare = [][]string{
		{"switch", "to"}, {"switch", "into"}, {"change", "to"}, {"go", "into"}, {"put", "me", "in"}, {"activate"},
	}
	// profileOff are the words before a profile's name that leave it.
	profileOff = [][]string{
		{"turn", "off"}, {"switch", "off"}, {"leave"}, {"exit"}, {"end"}, {"quit"}, {"disable"},
		{"get", "out", "of"}, {"come", "out", "of"},
	}
	// profileNormal are whole commands that go back to the normal settings.
	profileNormal = []string{
		"back to normal", "go back to normal", "switch back to normal", "change back to normal",
		"return to normal", "normal mode", "normal settings", "normal profile", "default mode", "default settings",
		"back to my normal settings", "back to normal settings", "back to the normal settings",
	}
	// profileAsk are whole commands that ask which profile is on.
	profileAsk = []string{
		"what profile is on", "what profile is active", "which profile is on", "which profile is active",
		"what mode am i in", "which mode am i in", "what profile am i in", "which profile am i in",
		"what profiles do i have", "list profiles", "list my profiles", "show profiles", "what are my profiles",
	}
)

// ProfileRule is the fast-path rule for profiles (ADR-0085): "work mode",
// "switch to gaming mode", "activate the home profile", "turn off work
// mode", "back to normal" and "what profile is on". It only matches a name
// that is a profile in the config, so "dark mode" and the like fall through
// to the next rule or the AI. "Normal" means no profile, unless one is
// called that.
func ProfileRule(s *Settings) FastRule {
	return FastRule{Name: ProfilesRule, Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		if anyVoiceMay(text) {
			// "Quiet mode" and the like work for any voice through the
			// rules that handle them; a profile of that name must not
			// inherit that (ADR-0077).
			return nil, false
		}
		var words []string
		for _, t := range strings.Fields(strings.ReplaceAll(text, "-", " ")) {
			if n := dictation.Norm(t); n != "" {
				words = append(words, n)
			}
		}
		words = dropWords(words, "please", "now")
		if len(words) == 0 {
			return nil, false
		}
		run := func(f func() string) (FastAction, bool) {
			return func(context.Context, *Pipeline) (string, error) { return f(), nil }, true
		}
		cfg := s.Store.Current()
		if len(cfg.Profiles()) == 0 && !slices.Contains(profileAsk, strings.Join(words, " ")) {
			return nil, false
		}
		whole := strings.Join(words, " ")
		if slices.Contains(profileAsk, whole) {
			return run(s.ProfileStatus)
		}
		if slices.Contains(profileNormal, whole) {
			name := ""
			for _, w := range []string{normalProfile, "default"} {
				// A profile may be called normal or default; then
				// "back to normal" or "default settings" is that one.
				if slices.Contains(words, w) && cfg.HasProfile(w) {
					name = w
				}
			}
			return run(func() string { r, _ := s.SwitchProfile(name); return r })
		}

		// "<verb> [the|my] <name> [mode|profile]" and "<name> mode [on|off]".
		off, verb, bare, onOff, rest := false, false, false, false, words
		if n := len(rest); n > 1 && (rest[n-1] == "on" || rest[n-1] == "off") {
			off, verb, onOff, rest = rest[n-1] == "off", true, true, rest[:n-1]
			rest, _ = stripPrefix(rest, [][]string{{"turn"}, {"switch"}})
		} else if r, ok := stripPrefix(rest, profileOn); ok {
			_, bare = stripPrefix(words, profileOnBare)
			verb, rest = true, r
		} else if r, ok := stripPrefix(rest, profileOff); ok {
			off, verb, rest = true, true, r
			bare = cfg.ActiveProfile() == strings.Join(dropWords(rest, "the", "my"), "-")
		}
		rest = dropWords(rest, "the", "my")
		suffix := false
		if n := len(rest); n > 1 && (rest[n-1] == "mode" || rest[n-1] == "profile") {
			suffix, rest = true, rest[:n-1]
		}
		if !verb && !suffix {
			return nil, false
		}
		if !suffix && (onOff || !bare || !cfg.HasProfile(strings.Join(rest, "-"))) {
			// A name without "mode" or "profile" is a profile only after
			// "switch to" and the like, and only when one is called that,
			// so "start dictation", "use Klaus", "go to Konsole" or "music
			// off" reach their own rules even with a profile of that
			// name. Leaving one by its bare name ("leave work") works
			// only while it is on. "Switch to normal" without "mode" is
			// left to other rules.
			return nil, false
		}
		name, ok := spokenProfile(cfg, rest)
		if !ok {
			return nil, false
		}
		if off {
			return run(func() string {
				if name == "" || s.Store.Current().ActiveProfile() != name {
					if name == "" {
						return "You're on your normal settings."
					}
					return capital(profileLabel(name)) + " isn't on."
				}
				r, _ := s.SwitchProfile("")
				return r
			})
		}
		return run(func() string { r, _ := s.SwitchProfile(name); return r })
	}}
}
