# 0085. Profiles: named sets of settings, switched by voice, judged by what they change

- Status: Accepted
- Date: 2026-12-13
- Implements: design §28 ("Profiles (phase 4)"); issue #206
- Related: 0015 (security confirmations), 0025 (the local API and who a socket client is), 0039 (click confirmations, tighten by voice and loosen by click), 0072 (the settings page), 0076 (running commands: never loosened by voice), 0077 (speaker recognition), 0081 (per-plugin permission overrides)

## Context
Design §28 promises profiles: "named sets of settings you can switch between by voice ("Alfred, work mode"), for example work, home, and gaming". Someone who works at the desk all day wants replies kept quiet, notifications off and a stricter permission policy; in the evening they want the wake word on, replies spoken and a different persona; while gaming they want the wake word off and the microphone left alone. Changing six settings one at a time, twice a day, is what people stop doing.

Three things needed deciding:

- **Where profiles live and what they may hold.** Settings already have one source of truth, `config.toml`, validated against the schema, with live reload for some keys and restart for others (design §28). A second store for profiles would need its own validation, its own edits and its own story for the settings page.
- **What a switch is, for security.** A profile is several settings changed at once. Some of them may be security-sensitive (`permissions.*`, `speaker.*`, what the AI may see), and the rule is that loosening one needs a physical click while tightening works by voice (design §29, ADR-0039). A profile must not become a way round that: "relaxed mode" that sets `permissions.outward = "auto"` is the same loosening as saying it setting by setting. Equally, leaving a profile that tightened something is a loosening.
- **Who may switch.** Speaker recognition limits what other voices may do (ADR-0077). A guest or an unknown voice must not be able to change settings through a profile when it cannot change them one by one.

## Decision

### 1. Profiles are tables in config.toml
```toml
[profiles]
active = "work"           # the profile in force; empty or absent: none

[profiles.work]
replies.speak = "never"
notifications.enabled = false
permissions.act = "confirm"
personas.default = "ashford"

[profiles.gaming]
input.wake_word = false
input.dictate.key = "F9"

[profiles.home]           # a profile may be empty
```
- A profile is a `[profiles.<name>]` table whose keys are schema keys, written as dotted keys (sub-tables such as `[profiles.work.replies]` work too). A profile may also be written as dotted keys under `[profiles]` (`work.replies.speak = "never"`) or at the top of the file; an edit adds a new setting of such a profile beside its others, since a `[profiles.work]` table after them would define the profile twice, which TOML refuses. Each value is validated exactly as the same key would be at the top of the file, and a bad one is reported with its line, as any other config error. A profile's name is lower-case letters and digits, words joined by hyphens (`work`, `deep-work`), at most 32 characters; "active" is reserved.
- A profile may hold any schema key **except** secrets (a switch must never move an API key), `version`, `profiles.*` itself and plugin settings (`[plugins.<id>]` is free-form and validated by the plugin's own manifest; not yet).
- `profiles.active` names the profile in force. It must name a profile in the file; naming one that is not there is a config error, so a typo is caught rather than silently ignored.
- **The overlay.** `config.Load` lays the active profile's values over the file's own: every reader of the config (`Config.Get`, the pipeline, the settings page, `config.get`) sees the values in force and nothing else changes for them. `Config.WithProfile(name)` gives the config as it would be with another profile in force, which is how a switch is judged before it is made.
- **Editing while a profile is in force.** A change to a key the active profile holds is written into that profile (`Config.Target`, used by the daemon's config file for `config.set`, the settings form and settings by voice), so it takes effect and is remembered for next time. A key the profile does not hold is written to the file's own value, as before. "Turn off the wake word" in gaming mode therefore changes gaming mode.

### 2. A switch is judged by what it changes
A switch is the list of settings whose value in force differs between the config now and the config with the new profile in force (`config.ProfileChanges`), including keys that go back to the file's own value as the old profile is left. `profiles.active` itself is not one of them.

Each change is judged as a voice change of that key (`config.VoiceChange`), with one difference: an ordinary setting that voice cannot set on its own (the microphone, a hotkey) does not hold a switch back, because the owner chose it when writing the profile. So:

| What the switch changes | By voice | On the settings page |
|---|---|---|
| Only ordinary settings (replies, persona, wake word, notifications, the microphone, `ai.provider`), or security settings only in the stricter direction | At once | At once |
| A security-sensitive setting in the looser direction (`permissions.*`, `speaker.*`, `context.*`, `memory.*`, `ai.mode`, `ai.providers.*`, `plugin_host.*`, `web.*`, …) | A click-only confirmation, then the switch is made as asked (ADR-0039) | The page's extra confirm, listing every change and marking the loosening ones (ADR-0072) |
| Something voice may never change, even with a click: loosening `commands.*` (ADR-0076), `net.public_ip_url` | Refused: "Switch on the Settings page instead" | The page's extra confirm |

The decision names the first change that decided it, so the reply and the confirmation say why: "I won't switch to relaxed mode by voice because it would loosen permissions act. Click Allow on the notification, or run footman confirm allow 3, to go ahead." The confirmation's reason carries the setting and both values. Going back to the normal settings ("back to normal") is a switch like any other: if work mode set `permissions.act = "deny"`, leaving it loosens, and needs a click.

The AI reaches profiles only through `set_setting` with `profiles.active`, which is judged the same way, and it cannot answer the click.

A switch is judged against the config as it is when it is made, and judged again when a click allows it: if the profile was edited in the meantime so that the switch would now do something voice may never do, the click does not make it.

**Editing a profile.** What a profile holds is judged when it comes into force, not when it is written, since only then does it change anything. So:
- A setting of a profile that is not in force may be added or changed freely by whoever may edit the file (the settings page, whose sensitive rows still ask first, the local API, a hand edit). Adding `permissions.act = "auto"` to an idle "relaxed" profile loosens nothing; switching to it later is judged against the settings in force then, and needs a click.
- A setting of the key that the profile in force holds is a change of the value in force and is judged as one: by voice, "set permissions act to confirm" in a work mode that has `deny` needs a click, even though the file's own value is `confirm`. The change is written into the profile (§1).
- Voice and the AI cannot edit profiles at all: `profiles.<name>.<key>` is not a setting `set_setting` or the settings rule knows.

### 3. Live, restart, and saying which
A switch is one edit, `profiles.active`, through the comment-preserving editor. The config watcher picks it up and applies every live setting exactly as it does after a hand edit, so a profile needs no apply code of its own. Settings marked `restart` in the schema take effect at the next start. Whether one needs a restart is judged against the value the daemon **started with**, not the file's previous value: switching to gaming mode and back to normal changes the dictate key twice, and the second switch needs no restart, since the running daemon already uses that key. The local API keeps the config it started with (`ConfigFile.Started`) and returns the list of restart-only settings now different from it (`restart_pending`), which the settings page's restart banner shows, so the banner goes away when a setting is changed back. The reply names them ("Gaming mode is on. Input dictate key takes effect after Footman restarts."), the local API returns them (`restart`), and the settings page adds them to its restart banner. Every changed setting is published as its own `settings.changed` event, so the action log shows what a switch did, key by key.

### 4. Voice phrases, without the AI
A fast-path rule (`profiles`), after the settings rule:

- "work mode", "switch to gaming mode", "go into gaming mode", "use my work profile", "activate the home profile", "turn on deep work mode", "gaming mode on", and "switch to work" when a profile is called that. A bare name, without "mode" or "profile", counts only after "switch to", "switch into", "change to", "go into", "put me in" or "activate", since "start", "use", "go to", "enable" and "<name> on" begin other commands ("start dictation", "use Klaus", "go to Konsole") that a profile of that name must not swallow; "leave work" by the bare name works only while work mode is on;
- "back to normal", "normal mode", "default settings", and "turn off / leave / exit work mode", "work mode off" when work mode is on;
- "what profile is on", "which mode am I in", "what profiles do I have".

It matches only names of profiles in the config ("normal" means none, unless a profile has that name), so "dark mode" or "airplane mode on" fall through to other rules or the AI. A phrase that any voice may say ("quiet mode", ADR-0077) is never taken as a profile, so a profile called "quiet" cannot inherit that freedom.

### 5. Who may switch
The rule is security-sensitive for the speaker policy, as the settings rule is (ADR-0077): in `limit` mode a voice Footman does not know is refused with the usual line and the owner is offered to let it in as a guest; a guest and a voice too short to check cannot switch either, tightening included. In `owner-only` mode an unknown voice is ignored. Push-to-talk and the local API are the owner at the keyboard.

### 6. The settings page and the local API
- The Settings page has a Profiles card: each profile with its settings (each one edited with the same control as on its own row, sensitive ones asking first), "Add a setting", "Take out", "Switch to it" or "Back to normal", and Remove; and a box to add a profile. `profiles.active` is not offered as a plain field, which would skip the check.
- A profile's setting is saved as any setting is (`POST /api/settings` with `profiles.<name>.<key>`). New endpoints: `GET /api/profiles`, `POST /api/profiles` (create), `POST /api/profiles/{name}/activate` (`normal` for none), `/remove` and `/unset`. A switch that loosens, removing the profile in force when that loosens, and taking a sensitive key out of a profile answer 409 with `needs_confirm` (and the changes) until confirmed.
- The local API gains `profiles.list`, `profiles.create`, `profiles.delete` and `profiles.switch` (with `dry_run`, which returns the changes, the restart-only keys and whether the switch loosens). `config.set` and `config.unset` accept `profiles.<name>.<key>`. A socket client is the owner at the keyboard (ADR-0025), so the API does not ask; the settings page does.
- Removing a profile removes its table and its keys, keeping every comment elsewhere; removing the one in force clears `profiles.active`.

## Consequences
- One place for settings stays one place: a profile is part of `config.toml`, readable and editable by hand, checked by the same validator, and edited with comments kept.
- A profile cannot loosen security more easily than the settings it holds: the switch is judged setting by setting, in both directions, and the speaker policy applies before it. `internal/config/profile_test.go` covers validation, the overlay, the changes and the verdicts; `internal/core/profiles_test.go` the phrases, live switching, restart notes, the click and the speaker policy; `internal/webui/profiles_test.go` the page's API.
- Leaving a profile that tightened something asks for a click by voice. That is deliberate (the alternative is a played-back "back to normal" loosening permissions), and is said in the reply.
- `profiles.active` is a new schema key, Live, not voice-settable on its own (switching goes through the rule). `profiles.*` methods are new in API v1; they are additive.
- Not done (later): switching automatically by time of day, by the window or app in front, by network or by calendar; plugin settings and per-plugin policies in profiles; renaming a profile from the page; a `footman profile` command (the local API covers it).
