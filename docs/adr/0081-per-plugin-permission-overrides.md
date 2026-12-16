# 0081. Per-plugin permission overrides: where they sit among the rules, and how they change

- Status: Accepted
- Date: 2026-12-13
- Implements: design §14 ("Confirmation policy per permission level, with a per-plugin override"); issue #89
- Amends: 0058 section 4 (what was not done: changing an override other than by hand, removing one)
- Related: 0015 and 0047 (untrusted content, confirmation levels), 0038 (the permission gate), 0039 (click confirmations, tighten by voice and loosen by click), 0053 (unapproved plugins always ask), 0056 (plugin install and settings), 0072 (the settings page), 0077 (speaker recognition)

## Context
Design §14 asks for a confirmation policy per level (`permissions.read|act|destructive|outward`, each `auto`, `confirm` or `deny`) "with a per-plugin override". ADR-0058 section 4 put the first half in place: tools carry their plugin's id (`ToolSpec.Plugin`, set only by the plugin host), the gate reads `plugins.<id>.permissions.<level>` before `permissions.<level>`, and the config validator reserves the `[plugins.<id>.permissions]` table. It left out how the owner changes an override (only a hand edit or `config.set`), how one is removed, and voice.

Three things made a proper decision necessary:

- `[plugins.<id>]` is otherwise free-form: its keys come from the plugin's own manifest schema (`[config]`, ADR-0056), and each one is handed to the plugin as a `FOOTMAN_CONFIG_*` variable. Nothing stopped a manifest from declaring a `permissions` key of its own, which would have handed the user's policy to the plugin and let the plugin's setup questions write it.
- Speaker recognition (ADR-0077) added a rule that sits before the gate. An override must not be able to lift it, or the rules around it, and this needs to be stated and tested in one place.
- Loosening a plugin's policy is a security change and needs a click (ADR-0015, ADR-0039); tightening one should work by voice at once, as it does for the global levels.

## Decision

### 1. The table
```toml
[plugins.email.permissions]
read = "auto"
outward = "deny"
```
Each level is `auto`, `confirm` or `deny`. A level left out follows the global `permissions.<level>`. The config validator rejects any other level or value, naming the line (ADR-0058).

The table belongs to Footman, not the plugin. A manifest's `[config]` may not declare a key named `permissions`, nor `enabled` (whether the plugin is switched on, also Footman's); such a manifest fails to load with an error naming the line. A plugin is never handed the table and cannot ask for it.

### 2. Where it sits among the rules
For a call of a plugin's tool, in this order:

| Step | Rule | What an override changes |
|---|---|---|
| 1 | Speaker policy at the tool's own level (ADR-0077): an unknown voice may only read; a guest or a voice too short to check may read and act, but not on an unapproved plugin's tools. | Nothing. It runs in the pipeline, before the gate. |
| 2 | The policy: `plugins.<id>.permissions.<level>` when set, else `permissions.<level>`. | This step only. |
| 3 | `deny` refuses, whatever follows. | An own `deny` refuses even where the global policy is `auto`. |
| 4 | Untrusted content in the task (ADR-0015, ADR-0047): anything but a read asks. | Nothing: an own `auto` still asks. |
| 5 | An unapproved plugin (ADR-0053): every call asks. | Nothing: an own `auto` still asks. |
| 6 | The question: Destructive is click-only, and a spoken yes counts only from the owner (ADR-0047, ADR-0077). | Nothing. |

So an override can tighten anything and loosen only the policy step: it can make a plugin's Outward tools run without asking for the owner in a clean task, and nothing else. The confirmation's reason names the key that applied (`plugins.email.permissions.outward = "confirm"`), and so does a refusal, so the AI can say which setting refused it. `permissions.trusted_opens` (ADR-0073) applies to the built-in `open_url` and `open_app` only, never to a plugin's tool of the same name.

### 3. Changing it
- **The settings page.** Each installed plugin on the Plugins page has an "Its permissions" section, and the Permissions page keeps its "Per-plugin policy" card; both use the same control, a choice per level of "Follow global (…)" or one of the three policies. Every change, either way, takes the page's extra confirm, as the global levels do (ADR-0072). "Follow global" removes the key from the file. A page answer is a click: the person at the page is the owner at the keyboard.
- **Voice.** The settings-by-voice rule and the `set_setting` tool accept a plugin's own policy, by key (`plugins.email.permissions.outward`) or said aloud: "set the email plugin's outward actions to never", "what are the outward actions for the email plugin". The word "plugin" must be said and the plugin must have a table in the config (every installed plugin does), so "outward actions" alone stays the global policy. The settings page's words work as values ("ask me first", "never", "just do it"). A change that tightens, judged against the policy in force (the global one while the plugin has none of its own), applies at once; one that loosens becomes a click-only confirmation and is applied, as asked, only on Allow (ADR-0039). The AI cannot answer it. Setting a level the plugin has no policy of its own for to the global policy it already follows writes nothing: a pinned copy would not follow a later tightening of the global policy, so it would loosen without a click. Removing an override is not offered by voice: removing one can loosen, and "follow global" is a page or file change.
- **Who may.** Changing settings is security-sensitive for the speaker policy: a guest, an unknown voice and a voice too short to check cannot change any setting, tightening included (ADR-0077).
- **Removing the plugin.** `footman plugin remove` (and Remove on the Plugins page) also removes the plugin's own policies, so a plugin installed later under the same id, perhaps from someone else, does not inherit them.
- **The file and the local API.** A hand edit or `config.set` works as before; the local API gains `config.unset`, which removes one key from the file (keeping comments and everything else), so it takes its default again, or for an override the global policy. It is a socket client, the owner at the keyboard (ADR-0025).

### 4. The action log
Each level of a plugin's own policy is a setting of its own in `settings.changed` and the action log (`plugins.email.permissions.outward: confirm → deny`), not the whole table.

## Consequences
- The owner can trust one plugin more ("the email plugin may send without asking me") or less ("never let the Signal plugin delete") without touching the others, and the protections that do not depend on the owner's policy (untrusted content, unapproved plugins, click-only Destructive, speaker recognition) hold whatever it says. `internal/permissions/pluginpolicy_test.go` checks every combination of own policy, global policy, untrusted content, approval and speaker verdict at every level, and `internal/core/pluginpolicy_test.go` the same rules through the pipeline.
- A manifest that declared `[config].permissions` or `[config].enabled` no longer loads. None of the bundled plugins does.
- `config.unset` is new in API v1; it is additive.
- Not done: a policy per tool rather than per level (the `Config.Override` seam of ADR-0058), per-app policies for screen control, and naming aloud a plugin that has no table in the config yet (the `set_setting` tool, given the full key, still works for it).
