# 0015. Security: confirmations and untrusted content

- Status: Accepted
- Date: 2026-11-24

## Context
Voice can come from anyone or from played-back audio, and the AI reads untrusted content (web pages, messages, files).

## Decision
(1) Security-sensitive changes need a **physical click**, never voice. (2) Unknown speakers need a **click to allow** (once speaker recognition ships). (3) After untrusted content enters a task's context, **every outward or destructive action in that task needs confirmation**, whatever the config says. (4) A break-glass stop is always available (see ADR-0016).

## Consequences
Some extra clicks, in exchange for strong protection against spoofing and prompt injection.

## Amendment (ADR-0047)
Rule (3) now covers **Act** actions too: once untrusted content is in a task, every tool call except a Read one needs confirmation. A spoken yes can answer an Act or Outward confirmation; a Destructive one, and security-sensitive changes (rule 1), still need the physical click.

## Amendment (ADR-0046, section 9)
Rule (3) also covers **tools that drive the screen**. A tool that presses keys, clicks or types into other applications carries `ToolSpec.Drives`; pressing a key or clicking can send mail, submit a form or delete a file, whatever the tool's own level. Once untrusted content is in a task, the gate treats every `Drives` tool as **Outward** (a Destructive one stays Destructive), so `permissions.outward = "deny"` refuses it and any other policy asks, and the confirmation shows exactly what will be clicked, pressed or typed, and where. A fresh utterance starts a clean task, and deterministic voice commands are not AI tasks, so neither is tainted. Plugin tools never set `Drives` (plugins do not drive the screen directly, ADR-0053 section 8). The `screen` context item, the sensitive-field guard and the limits on screen text sent to the AI are in ADR-0046 section 9.

## Amendment (#215): every setting has a decision
Rule (1) depends on the schema's `Sensitive` flag (`internal/config/schema.go`), and a review found keys that matter for security or privacy without it, so a profile switch or the settings page could loosen them without a click. Every schema key now has a recorded decision, and `internal/config/sensitive_test.go` lists them all: a new key without a decision, a flag that differs from it, or a `Tightens` case it does not name fails the test.

**What makes a key sensitive.** It changes, in the looser direction: where data goes (the AI provider, its address or account, a worker, a request's address); what the AI may see or remember, or what is kept on disk and for how long; what may run or be reached (commands, plugins, the sandbox, a listening address, files searched); or whether a safety feature is there at all (the action log, the deny lists, the click before a large edit, the tray's microphone indicator, the settings page that answers confirmations). An ordinary key changes only how Footman sounds, listens or looks for the owner, and anything it gives the AI is the owner's own words.

**The rules that follow from the flag**, the same wherever the change comes from:
- **Voice and the AI** (`Settings.Set`, the `set_setting` tool, ADR-0039): a sensitive change that tightens, by `config.Tightens`, is applied at once; any other change of a sensitive key is a click-only confirmation, or refused outright for `commands.*` and `net.public_ip_url` (ADR-0076). A secret is never set by voice.
- **A profile switch** (ADR-0085): judged key by key the same way; a sensitive key that would loosen makes the whole switch need a click.
- **The settings page** (ADR-0072): every change of a sensitive key, either way, needs the page's extra confirm.
- **`VoiceSettable` on a sensitive key** now means exactly "voice may tighten it at once": such a key has a direction in `Tightens`, and one with a direction is voice-settable. `commands.*` are the exception (tightened by voice, never loosened by it, so not voice-settable).

| Keys | Sensitive | Voice | Tightens when | Why |
|---|---|---|---|---|
| `version`, `user.*`, `personas.*` | no | yes (not `version`) | | Names, language, persona. `user.location` is the owner's own words, given to the AI like any request. |
| `input.*`, `audio.*`, `speech.stt.*`, `speech.vad.*`, `speech.tts.*`, `speech.unload_after`, `speech.wake.boost`, `.threshold`, `.extra`, `.verify`, `.earcon`, `speech.followup.*` | no | some | | How Footman listens and speaks. Wake-word tuning and its second check are about accuracy; who may speak is `speaker.*`. |
| `speech.wake.debug` | **yes** | no | | On, speech that was not a command is written to the journal. |
| `dictation.*` | no | some | | Where and how dictated text goes. The terminal Enter rule holds whatever `terminal_mode` says (ADR-0032). |
| `keys.deny` | yes | **yes** | chords only added | A safety list: chords never pressed by voice. |
| `replies.*` | no | yes | | Whether replies are spoken or shown. |
| `notifications.*` | no | some | | ADR-0054: off by default, read-only, and the AI sees notification text only through a tool the owner's words call. |
| `ai.mode` | yes | yes | towards `offline` | Where AI requests may go (ADR-0082). |
| `ai.web_search` | yes | yes | off | Search queries go to the provider (ADR-0044). |
| `ai.provider` | **yes** | no | | Which service gets the owner's words. `ai.mode` bounds it only when it is not `cloud` (the default), and a preset the owner never set up (`openai`, `openrouter`) still has an address and is sent the request, with no key. No direction without the provider's address. This supersedes ADR-0085, which listed it as ordinary. |
| `ai.context.*` | no | yes | | Short-term memory, in memory only, of turns already sent to the same provider (ADR-0052). |
| `ai.providers.*.*` | **yes** | no | | `url` and `model` decide which service gets the owner's words (a gateway routes by model), `api_key` which account, `effort` what it costs. No safe direction. |
| `ai.budget.*` | **yes** | no | | A spending limit is a safety limit against a runaway or injected task. Enforced since ADR-0088. Raising a limit spends more, so it needs a click; lowering one is harmless but has no voice path either. |
| `context.local`, `context.cloud` | yes | **yes** | items only removed | What the AI may see (ADR-0043, ADR-0046). |
| `handsfree.secret_words`, `.deny_apps` | yes | **yes** | entries only added | What hands-free control never reads or types into. |
| `handsfree.large_edit_chars` | yes | **yes** | lower | Above it, an edit needs a click (ADR-0060). |
| `handsfree.clipboard_apps` | yes | **yes** | apps only removed | The clipboard round trip reads an app's whole text (ADR-0069). |
| `handsfree.recipes_file`, `handsfree.accessibility` | yes | no | | Key sequences sent to apps; screen reading switched on desktop-wide. |
| `handsfree.replace_all_confirm`, `.edit_mode`, `.max_numbers`, `.numbers_timeout` | no | some | | How edits and badges behave; risky edits are `large_edit_chars`. |
| `files.extra_roots` | yes | **yes** | folders only removed | Widens what file search, and so the AI, can find and open (ADR-0067). |
| `files.exclude` | yes | **yes** | entries only added | The reverse. |
| `files.search_timeout`, `.max_entries` | no | no | | How long a search runs, inside the same folders. |
| `reading.ai_max_chars` | yes | **yes** | lower | How much highlighted text goes to the AI (ADR-0070). |
| `reading.max_chars`, `.terminal_lines` | no | no | | Spoken locally, never sent. |
| `memory.enabled` | yes | yes | off | What the AI remembers between sessions. |
| `history.transcripts` | **yes** | yes | off | What the owner said, kept on disk. |
| `history.retention_days` | **yes** | yes | fewer days | How long it is kept. |
| `permissions.read`, `.act`, `.destructive`, `.outward` | yes | yes | towards `deny` | The gate's policy (ADR-0038). |
| `permissions.trusted_opens` | yes | **yes** | off | Opening links from untrusted content without asking (ADR-0073). |
| `permissions.action_log` | yes | **yes** | on | The record of what Footman did. |
| `permissions.action_log_retention_days` | **yes** | no | | Shorter loses the record, longer keeps more; no safe direction. |
| `speaker.*` | yes | yes | stricter mode, higher threshold, fewer guest minutes, adapt off | Who may speak to Footman (ADR-0077). |
| `commands.shell`, `.allow` | yes | no | towards `off`, entries only removed | What the AI may run; never loosened by voice (ADR-0076). |
| `commands.timeout` | **yes** | no | shorter | How long what it runs may run; never loosened by voice (ADR-0076). |
| `net.public_ip_url` | yes | no | | Where a request goes; never changed by voice (ADR-0076). |
| `jobs.max_concurrent` | no | yes | | How many jobs run at once. |
| `jobs.worker` | **yes** | no | | Which agent, and which company, gets a task and the code. |
| `jobs.code_edits.new_branch`, `.show_diff` | **yes** | **yes** | on | A worker's edits stay off the owner's branch and are shown for review. |
| `plugin_host.*` | yes | no | | Which plugins load and the sandbox (ADR-0053, ADR-0080). |
| `coaching.enabled` | no | yes | | Local dictation statistics. |
| `coaching.retention_days` | no | yes | | Counts only, never text or audio; `footman coaching forget` deletes them. |
| `coaching.fillers` | no | yes | | Which words are counted. |
| `ui.web` | **yes** | **yes** | off | The settings page is a local server that can change sensitive settings and answer confirmations (ADR-0072). |
| `ui.web_port` | no | no | | Always loopback. |
| `web.listen` | yes | no | | A listening address beyond loopback is remote access. |
| `ui.tray` | **yes** | **yes** | on | The tray shows whether the microphone is listening or recording, and stops everything (design §29). |
| `profiles.active` | no | | | A switch is judged by the settings it changes (ADR-0085). |
| `plugins.<id>.permissions.*` | yes | yes | towards `deny` | A plugin's own policy (ADR-0081); not a schema key, decided in `PluginPermissionKey`. |

Bold marks what this amendment changed. By voice and the AI, turning transcripts on, keeping them longer or changing `ai.provider` now needs a click; the other newly sensitive keys already needed one by voice, as keys that were not voice-settable or under a never-by-voice prefix. Several tightenings that needed a click now apply at once: adding a denied chord or an excluded folder, dropping a search folder or a clipboard app, a lower edit or AI text limit, trusted opens off, the tray or the code-edit safeguards on, the settings page off. A profile switch that loosens any newly sensitive key now needs a click, and the settings page asks for its confirm on each of them. Nothing else changes.
