# 0058. Plugin permissions: approved plugins run at their declared levels, the footman/* extensions, tool phrases

- Status: Accepted
- Date: 2026-11-30
- Implements: design §26 ("Protocol", "Permission mapping"); issue #132 (P-03); the per-plugin policy override of #89
- Amends: 0053 section 6 (the Act floor and `AlwaysConfirm` for every plugin tool)
- Amended by: 0081 (changing and removing an override, voice, the reserved `[config]` names), 0087 (three more extensions)

## Context
ADR-0053 floored every plugin tool at Act and made the gate ask on every call, because nothing vouched for a plugin's claim that a tool only reads. That made "do I have new email?" and "read my Signal messages" ask for a click each time. Since then `footman plugin install` (ADR-0056) shows the user what a plugin and each tool can do, asks y/N, and records the approval with the SHA-256 of the manifest and the program in `<data>/plugins/<id>/install.json`; the host already refuses to load an installed plugin whose files changed. That approval is the thing 0053 was waiting for.

## Decision

### 1. Who is trusted: approved plugins
A plugin is **approved** when it is installed (`Config.Installed`) and `Config.Verify` accepted it: the record exists, setup finished, and the manifest and program still match what the user approved. A **development** plugin (`plugin_host.dev_dir`) is approved only if it also has a matching record: `Config.Approve` (`install.DirVerifier`) checks the record against the development folder's own manifest and program, so a copy with a different program is not approved. With no `Verify` hook (tests) nothing is approved. `host.Status` reports it.

### 2. Permission mapping
Each tool's level is, in order (design §26): the `[[tools]]` entry of the manifest; the user's override (`Config.Override`, a per-tool level hook that nothing in the daemon sets yet); the MCP annotations; else **Act**. `destructiveHint: true` maps to Destructive, `readOnlyHint: true` to Read, `openWorldHint: true` to Outward; only an explicit `true` counts, and a tool that claims both read-only and destructive gets the cautious reading. Annotations are hints and are only as good as the approval behind them. `host.MapPermission` is the table-tested function.

Then the **approval rule**: an approved plugin keeps the level the mapping gave; anything else is floored at Act (a development plugin's "read" is not believed). Only the floor is new: levels above Act are never lowered.

### 3. What the gate does with an approved plugin's tools
`ToolSpec.AlwaysConfirm` is set only for plugins that are not approved. An approved plugin's tools go through the gate like built-in ones:
- **Read** runs without asking (`permissions.read`, default `auto`), also when untrusted content is in the task.
- **Act** follows `permissions.act`, and asks once untrusted content is in the task (ADR-0047).
- **Outward** asks, reading the message back ("Send to Kate: running late?", ADR-0047).
- **Destructive** is click-only.
- Results stay `Untrusted` (ADR-0015), errors included, so a follow-on action that is not a read asks. `ToolSpec.Drives` stays false: a plugin never drives the screen (0053 section 8).

A development plugin without a record keeps `AlwaysConfirm` and the Act floor, as before.

### 4. Per-plugin policy override (#89)
`ToolSpec` gains `Plugin` (the plugin id, set only by the host). The gate reads `plugins.<id>.permissions.<level>` (`auto`, `confirm` or `deny`) before `permissions.<level>`:

```toml
[plugins.email.permissions]
read = "auto"
act = "confirm"
outward = "deny"
```

The untrusted-content rule and the not-approved rule still apply on top, so a per-plugin `auto` can never lift them. The config validator reserves the table: unknown levels and values other than `auto|confirm|deny` are errors that name the line. Like every `plugins` key it is never settable by voice (`config.neverByVoice`), so loosening a plugin's policy is a hand edit or an API call, not a spoken one. It is not part of the plugin's own schema, and a plugin cannot declare it. What is not done: a click-confirmed "loosen" flow (the local API's `config.set` is the only other route) and a per-tool level override from the user (the `Config.Override` seam).

### 5. The extensions
`initialize` announces `capabilities.experimental.footman = {version: 1, extensions: [...]}`. The list holds only the methods this core offers this plugin, as full method names:

| Method | Offered when | Behaviour |
|---|---|---|
| `footman/confirm` | the daemon wired a confirmer (always) | `{question, detail?, destructive?}`, answered `{allowed}`. It goes through the click broker (ADR-0039), mid-task, as a notification with Allow and Deny, a spoken question and a spoken yes or no (ADR-0047). `destructive: true` makes it click-only. The question is attributed to the plugin by name ("The Mail plugin asks: ..."). Control characters are stripped and lengths capped. One question per plugin at a time, and at most 4 a minute. A failed or unanswered question is `{allowed: false}`. |
| `footman/notify` | always | `{text, title?, speak?}` as a request or as a notification. It shows a notification titled with the plugin's name; with `speak` it is first offered to the pipeline (`Pipeline.SpeakNotice`), which says it only when Footman is idle and announcements are wanted (not quiet mode, quiet hours, muted or Do Not Disturb), and otherwise it is shown. Rate limits per plugin: 6 notices a minute (past that a request gets -32001 and the notice is dropped), and one spoken line every 30 seconds (past that it is shown, not spoken). |
| `footman/events.subscribe` | the manifest has `[permissions] events = true` | `{events: [names]}`. Without the permission the call is refused with -32001 and the method is not announced. Events arrive as `footman/event` notifications `{event, data}` while the plugin runs, and the subscription ends with the process. The core offers `wake` (the wake word fired) and `inbox.changed` (the source and counts, never the text). Nothing that carries what the user said or a message's text is offered. |
| `footman/job` | **not offered** | The job manager runs AI worker tasks (`start_task`), not calls to a plugin's tool, so there is nothing to promote a call into. It answers -32601 like any unknown method, and is not announced. A future decision can add it when the job manager can supervise a plugin call. |

A plugin must call only what it was told: everything else gets -32601.

*(ADR-0087 adds `footman/notifications.list`, `footman/open_url` and `footman/secrets.set`, each offered only to a plugin whose manifest asks for it.)*

### 6. Fast-path phrases
`[[tools]].phrases` are registered with the router as fast-path rules (`core.ToolPhraseRules`), placed after the built-in rules. A phrase is words and `{name}` placeholders; each placeholder names an argument of the tool's schema and captures one to six words (`"tell {contact} {text}"`). The rule runs the tool with the tool's own spec and the captured arguments through the permission gate (`FastRule.Tool`), so an unapproved plugin still confirms and an Outward tool still reads back and asks. The reply is the tool's text, spoken as is, marked personal: not recorded in the action log or events, and no follow-up window.

A plugin cannot shadow a built-in command. A phrase is dropped, and the journal says why (`plugins: <tool>: phrase "..." ignored: ...`), when it:
- is shorter than two words, or has no word of its own;
- names a placeholder the tool does not have;
- starts like a dictation command ("dictate", "write");
- starts like a reserved phrase: the break-glass phrases ("stop everything", "cancel everything"), the dictation stop phrases, the forget phrases, the yes, no and done phrases of a confirmation, "stop", "cancel", "never mind", "start over";
- is matched by any built-in fast-path rule (checked with the phrase's own words and a sample word for each placeholder), such as "open {site}", "volume up", "play music" or "read my messages".
Built-in rules are also tried first, so a phrase that slips through still loses to a built-in match. The break-glass stop never reaches the fast path at all (ADR-0017).

### 7. The first-party plugins
- **Email** gets phrases for `check_mail` ("check my email", "do i have new email", ...) and `list_messages` ("read my email from {from}").
- **Signal** gets phrases for `read_messages` that avoid the notification inbox's: "read my signal messages" and its kin are the inbox's (Signal is a source it knows by name, ADR-0054), so the plugin's say "texts" or name no noun ("check signal", "read my signal texts", "what did {contact} say on signal"). A test registers every shipped phrase against the built-in rules.
- Signal's `--notify` now sends `footman/notify` with `speak: true`, and recognizes the extension under either its full name or `notify`. The text is still only the sender's name.

### 8. The fixture
`internal/plugins/testplugin` calls each extension on request (`ask`, `tell`, `tell_note`, `job`, `subscribe`, `events`, `extensions`), so the host tests drive them end to end, with a real `permissions.Broker` for confirm.

## Consequences
- After `footman plugin install email` and a restart, "Alfred, do I have new email?" and "read my signal texts" run without a click. Sending still reads back and asks; deleting would need a click.
- The trust is exactly the install approval: the manifest and the program the user said yes to. Change either and the plugin does not load until it is installed again. A plugin whose annotations claim "read" is believed only because the user approved the install; a plain MCP server installed from a path is trusted the same way, so the install screen's list of tools and what they can do (ADR-0056) is what the user is trusting.
- The plugin protocol has a stable `extensions` list a plugin can degrade against; `footman/job` is a documented gap.
- Not built: the sandbox, a click-confirmed loosen flow for the per-plugin policy, the user's per-tool level override in the daemon, `footman/job`, and richer events.
