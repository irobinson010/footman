package core_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/speaker"
	sfake "github.com/irobinson010/footman/internal/speech/fake"
)

// profilesConfig has three profiles: work tightens, gaming changes ordinary
// settings (one of them only after a restart), and relaxed loosens a
// permission.
const profilesConfig = `version = 1

[permissions]
act = "confirm"

[profiles.work]
replies.speak = "never"
permissions.act = "deny"

[profiles.gaming]
input.wake_word = false
input.dictate.key = "F9"

[profiles.relaxed]
permissions.act = "auto"

[profiles.deep-work]
notifications.enabled = false

[profiles.agent]
commands.shell = "allowlist"
`

func profilesRig(t *testing.T) *settingsRigT {
	t.Helper()
	return settingsRigFor(t, profilesConfig)
}

func lastReply(t *testing.T, sub *bus.Subscription[core.Reply]) string {
	t.Helper()
	return await(t, sub, func(core.Reply) bool { return true }).Text
}

func TestProfileSwitchByVoiceAppliesLive(t *testing.T) {
	sr := profilesRig(t)
	r, st := sr.rig, sr.st
	rep := bus.Subscribe(r.bus, core.Replied, 8)
	changed := bus.Subscribe(r.bus, core.SettingChanged, 16)

	// Work mode only tightens: it applies at once, without the AI.
	r.submit(core.TriggerWake, "Work mode.")
	if got := lastReply(t, rep); got != "Work mode is on." {
		t.Errorf("reply %q", got)
	}
	if st.cur.ActiveProfile() != "work" || st.cur.String("replies.speak") != "never" || st.cur.String("permissions.act") != "deny" {
		t.Fatalf("after work mode: active=%q speak=%s act=%s", st.cur.ActiveProfile(), st.cur.String("replies.speak"), st.cur.String("permissions.act"))
	}
	seen := map[string]core.SettingChange{}
	for range 3 {
		c := await(t, changed, func(core.SettingChange) bool { return true })
		seen[c.Key] = c
	}
	if c := seen["permissions.act"]; c.Old != "confirm" || c.New != "deny" || c.How != "voice" {
		t.Errorf("permissions.act change %+v", c)
	}
	if c := seen[config.ActiveProfileKey]; c.New != "work" {
		t.Errorf("profiles.active change %+v", c)
	}

	// Asking which one is on.
	r.submit(core.TriggerWake, "what profile is on")
	if got := lastReply(t, rep); !strings.Contains(got, "Work mode is on.") || !strings.Contains(got, "deep work") {
		t.Errorf("reply %q", got)
	}
	if len(r.ai.Requests()) != 0 {
		t.Error("went to the AI")
	}
}

func TestProfileSwitchSaysWhatNeedsARestart(t *testing.T) {
	sr := profilesRig(t)
	rep := bus.Subscribe(sr.bus, core.Replied, 8)
	sr.submit(core.TriggerWake, "switch to gaming mode")
	got := lastReply(t, rep)
	if !strings.HasPrefix(got, "Gaming mode is on.") || !strings.Contains(got, "Input dictate key takes effect after Footman restarts.") {
		t.Errorf("reply %q", got)
	}
	if strings.Contains(got, "wake word") {
		t.Errorf("a live setting was called restart-only: %q", got)
	}
	if sr.st.cur.Bool("input.wake_word") {
		t.Error("the wake word is still on")
	}
}

// A restart-only setting is compared with the value Footman started with,
// not the file's: going back to it needs no restart, and is not called one.
func TestProfileSwitchBackNeedsNoRestart(t *testing.T) {
	sr := profilesRig(t)
	rep := bus.Subscribe(sr.bus, core.Replied, 8)
	sr.submit(core.TriggerWake, "switch to gaming mode")
	if got := lastReply(t, rep); !strings.Contains(got, "Input dictate key takes effect after Footman restarts.") {
		t.Fatalf("reply %q", got)
	}
	sr.submit(core.TriggerWake, "back to normal")
	if got := lastReply(t, rep); got != "Back to your normal settings." {
		t.Errorf("reply %q, want no restart note: the dictate key is the one Footman started with", got)
	}
}

// Leaving a profile that tightened, or entering one that loosens, loosens a
// sensitive setting: it needs a click, and nothing changes before it.
func TestProfileLooseningNeedsClick(t *testing.T) {
	sr := profilesRig(t)
	r, st := sr.rig, sr.st
	rep := bus.Subscribe(r.bus, core.Replied, 8)
	r.submit(core.TriggerWake, "activate the relaxed profile")
	got := lastReply(t, rep)
	if !strings.Contains(got, "won't switch to relaxed mode") || !strings.Contains(got, "permissions act") || !strings.Contains(got, "footman confirm allow 1") {
		t.Errorf("reply %q", got)
	}
	reqs := sr.conf.requests()
	if len(reqs) != 1 || reqs[0].Key != config.ActiveProfileKey || reqs[0].New != "relaxed" || !strings.Contains(reqs[0].Reason, "permissions.act from confirm to auto") {
		t.Fatalf("requests %+v", reqs)
	}
	if st.cur.ActiveProfile() != "" || st.cur.String("permissions.act") != "confirm" {
		t.Fatal("switched before the click")
	}
	sr.conf.answer(t, 0, true, "click")
	if st.cur.ActiveProfile() != "relaxed" || st.cur.String("permissions.act") != "auto" {
		t.Errorf("after Allow: active=%q act=%s", st.cur.ActiveProfile(), st.cur.String("permissions.act"))
	}
	if told := <-sr.told; told != "Relaxed mode is on." {
		t.Errorf("told %q", told)
	}

	// Into work mode (tightening) by voice, then back to normal needs a
	// click again; denied, nothing changes.
	r.submit(core.TriggerWake, "work mode")
	if st.cur.ActiveProfile() != "work" {
		t.Fatalf("active = %q", st.cur.ActiveProfile())
	}
	_ = lastReply(t, rep)
	r.submit(core.TriggerWake, "back to normal")
	if got := lastReply(t, rep); !strings.Contains(got, "won't switch to your normal settings") {
		t.Errorf("reply %q", got)
	}
	sr.conf.answer(t, 1, false, "click")
	if st.cur.ActiveProfile() != "work" {
		t.Error("switched although denied")
	}
	if told := <-sr.told; !strings.Contains(told, "was not allowed") {
		t.Errorf("told %q", told)
	}
}

func TestProfileVoiceNeverLetsTheAIRunCommands(t *testing.T) {
	sr := profilesRig(t)
	rep := bus.Subscribe(sr.bus, core.Replied, 8)
	sr.submit(core.TriggerWake, "agent mode")
	if got := lastReply(t, rep); !strings.Contains(got, "Switch on the Settings page") {
		t.Errorf("reply %q", got)
	}
	if len(sr.conf.requests()) != 0 || sr.st.cur.ActiveProfile() != "" {
		t.Error("a switch that lets the AI run commands was offered or made by voice")
	}
}

func TestProfilePhrases(t *testing.T) {
	for _, c := range []struct {
		say, active, want string
	}{
		{"work mode", "", "work"},
		{"Alfred, work mode.", "", "work"},
		{"switch to work mode please", "", "work"},
		{"switch to work", "", "work"},
		{"go into gaming mode", "", "gaming"},
		{"turn on the gaming profile", "", "gaming"},
		{"gaming mode on", "", "gaming"},
		{"use my work profile", "", "work"},
		{"deep work mode", "", "deep-work"},
		{"enter deep-work mode", "", "deep-work"},
		{"back to normal", "deep-work", ""},
		{"normal mode", "deep-work", ""},
		{"turn off deep work mode", "deep-work", ""},
		{"turn deep work mode off", "deep-work", ""},
		{"leave deep work mode", "deep-work", ""},
		{"turn off gaming mode", "deep-work", "deep-work"}, // not on: nothing changes
	} {
		t.Run(c.say, func(t *testing.T) {
			sr := profilesRig(t)
			if c.active != "" {
				if _, err := sr.st.Set(config.ActiveProfileKey, c.active); err != nil {
					t.Fatal(err)
				}
			}
			sr.p.SetWakeWords([]string{"alfred"})
			sr.submit(core.TriggerWake, c.say)
			if got := sr.st.cur.ActiveProfile(); got != c.want {
				t.Errorf("active = %q, want %q", got, c.want)
			}
			if len(sr.ai.Requests()) != 0 {
				t.Error("went to the AI")
			}
		})
	}
	// Names that are no profile fall through to the AI.
	for _, say := range []string{"dark mode", "airplane mode on", "go to sleep", "what is work"} {
		sr := profilesRig(t)
		sr.ai.Queue(lfake.Reply{Text: "Sorry, I can't."})
		sr.submit(core.TriggerWake, say)
		if len(sr.ai.Requests()) != 1 {
			t.Errorf("%q: handled locally", say)
		}
		if sr.st.cur.ActiveProfile() != "" {
			t.Errorf("%q switched to %s", say, sr.st.cur.ActiveProfile())
		}
	}
}

// The AI switches through set_setting with profiles.active, under the same
// rules.
func TestProfileSwitchThroughSetSetting(t *testing.T) {
	sr := profilesRig(t)
	if reply, st := sr.s.Set(config.ActiveProfileKey, "Gaming"); st != core.Changed || !strings.HasPrefix(reply, "Gaming mode is on.") {
		t.Errorf("%q %v", reply, st)
	}
	if reply, st := sr.s.Set(config.ActiveProfileKey, "relaxed"); st != core.Refused || !strings.Contains(reply, "Click Allow") {
		t.Errorf("%q %v", reply, st)
	}
	if reply, st := sr.s.Set(config.ActiveProfileKey, "party"); st != core.Invalid || !strings.Contains(reply, "no profile") && !strings.Contains(reply, "don't have a profile") {
		t.Errorf("%q %v", reply, st)
	}
	if reply, st := sr.s.Set(config.ActiveProfileKey, "none"); st != core.Changed || !strings.HasPrefix(reply, "Back to your normal settings.") {
		t.Errorf("%q %v", reply, st)
	}
}

// A voice Footman does not know cannot switch profiles in limit mode, and a
// guest cannot either: switching changes settings (ADR-0077).
func TestStrangerCannotSwitchProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(profilesConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st := &fileStore{path: path, cur: cfg, started: cfg}
	v := newVoiceRig(t, speaker.ModeLimit, func(d *core.Deps, c *core.Config) {
		s := &core.Settings{Store: st, Bus: d.Bus}
		c.FastRules = append([]core.FastRule{core.ProfileRule(s)}, c.FastRules...)
	})
	rep := bus.Subscribe(v.bus, core.Replied, 8)
	v.wakeAs(noahVoice, "work mode")
	if got := lastReply(t, rep); !strings.Contains(got, "don't know your voice") {
		t.Errorf("reply %q", got)
	}
	if st.cur.ActiveProfile() != "" {
		t.Fatal("an unknown voice switched profiles")
	}
	if _, err := v.rec.AllowGuest(v.rec.Identify(context.Background(), sfake.Voice(noahVoice, 3*time.Second)).Voice); err != nil {
		t.Fatal(err)
	}
	v.wakeAs(noahVoice, "work mode")
	if st.cur.ActiveProfile() != "" {
		t.Fatal("a guest switched profiles")
	}
	v.wakeAs(kateVoice, "work mode")
	if st.cur.ActiveProfile() != "work" {
		t.Error("the owner could not switch")
	}
}

// A switch allowed after a click is judged again when the click comes: a
// profile edited meanwhile to let the AI run commands is not switched to,
// since voice may never make that change, even with a click (ADR-0076).
func TestProfileClickRejudgesTheSwitch(t *testing.T) {
	sr := profilesRig(t)
	rep := bus.Subscribe(sr.bus, core.Replied, 8)
	sr.submit(core.TriggerWake, "relaxed mode")
	if got := lastReply(t, rep); !strings.Contains(got, "Click Allow") {
		t.Fatalf("reply %q", got)
	}
	if err := config.SetFile(sr.st.path, "profiles.relaxed.commands.shell", "allowlist"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(sr.st.path)
	if err != nil {
		t.Fatal(err)
	}
	sr.st.cur = cfg
	sr.conf.answer(t, 0, true, "click")
	if told := <-sr.told; !strings.Contains(told, "didn't switch") || !strings.Contains(told, "commands shell") {
		t.Errorf("told %q", told)
	}
	if sr.st.cur.ActiveProfile() != "" || sr.st.cur.String("commands.shell") != "off" {
		t.Errorf("switched: active=%q shell=%s", sr.st.cur.ActiveProfile(), sr.st.cur.String("commands.shell"))
	}
}

// A setting changed by voice while a profile is in force is judged against
// the value in force, the profile's, and is written into the profile.
func TestVoiceSettingInProfileJudgedAgainstProfile(t *testing.T) {
	sr := profilesRig(t)
	if _, err := sr.st.Set(config.ActiveProfileKey, "work"); err != nil {
		t.Fatal(err)
	}
	// The file's own value is confirm; work mode's is deny. Confirm is
	// looser than what is in force, so it needs a click.
	if reply, st := sr.s.Set("permissions.act", "confirm"); st != core.Refused || !strings.Contains(reply, "Click Allow") {
		t.Fatalf("%q %v", reply, st)
	}
	sr.conf.answer(t, 0, true, "click")
	<-sr.told
	if got := sr.st.cur.Profile("work")["permissions.act"]; got != "confirm" {
		t.Errorf("work mode's permissions.act = %v", got)
	}
	// Tightening goes into the profile too, at once.
	if _, st := sr.s.Set("permissions.act", "deny"); st != core.Changed {
		t.Fatal("tightening refused")
	}
	if got := sr.st.cur.Profile("work")["permissions.act"]; got != "deny" {
		t.Errorf("work mode's permissions.act = %v", got)
	}
	cfg, err := sr.st.cur.WithProfile("")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.String("permissions.act"); got != "confirm" {
		t.Errorf("the file's own permissions.act = %s", got)
	}
}

// Verbs that begin other commands need "mode" or "profile" before a bare
// name counts as a profile, and leaving one by its bare name works only
// while it is on.
func TestProfileBareNamesDoNotShadowOtherCommands(t *testing.T) {
	for _, c := range []struct {
		say, active string
		local       bool
		want        string
	}{
		{"start work", "", false, ""},
		{"use gaming", "", false, ""},
		{"go to work", "", false, ""},
		{"enable gaming", "", false, ""},
		{"gaming on", "", false, ""},
		{"work off", "work", false, "work"},
		{"quit gaming", "", false, ""},
		{"start work mode", "", true, "work"},
		{"activate gaming", "", true, "gaming"},
		{"leave deep work", "deep-work", true, ""},
	} {
		t.Run(c.say, func(t *testing.T) {
			sr := profilesRig(t)
			if c.active != "" {
				if _, err := sr.st.Set(config.ActiveProfileKey, c.active); err != nil {
					t.Fatal(err)
				}
			}
			if !c.local {
				sr.ai.Queue(lfake.Reply{Text: "Sorry, I can't."})
			}
			sr.submit(core.TriggerWake, c.say)
			if got := sr.st.cur.ActiveProfile(); got != c.want {
				t.Errorf("active = %q, want %q", got, c.want)
			}
			if local := len(sr.ai.Requests()) == 0; local != c.local {
				t.Errorf("handled locally = %v", local)
			}
		})
	}
}

// A profile called default is what "default settings" means.
func TestProfileCalledDefault(t *testing.T) {
	sr := settingsRigFor(t, "version = 1\n\n[profiles.default]\nreplies.speak = \"never\"\n")
	sr.submit(core.TriggerWake, "default settings")
	if got := sr.st.cur.ActiveProfile(); got != "default" {
		t.Errorf("active = %q", got)
	}
}
