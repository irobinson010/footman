# 0075. Claude sessions plugin: local Claude Code sessions by voice, and background plugins

- Status: Accepted
- Date: 2026-12-10
- Implements: a first-party plugin over the plugin host (0053), approved as 0058 says
- Amends: 0053 section 5 (lazy start and idle stop: a plugin may now ask to run in the background)
- Related: 0015, 0054, 0055, 0057

## Context
The owner runs several Claude Code sessions at once on the same computer and wants to ask, by voice, "how are my Claude sessions?" and "what is the footman session doing?", and to be told when one is waiting for them or has finished, without looking at each terminal.

Claude Code keeps what is needed on disk, in an undocumented format that changes between versions:
- `~/.claude/sessions/<pid>.json`, one per running session: `pid`, `sessionId`, `cwd`, `name`, `nameSource`, `kind`, `entrypoint`, `status` (`busy`, `idle`, `shell` seen), `statusUpdatedAt`, `updatedAt`, `startedAt` (milliseconds), `procStart` (on Linux, field 22 of `/proc/<pid>/stat`, as a string), and more. Files of ended processes can linger. Beside them are `*.key` files and a messaging socket path.
- `~/.claude/projects/<cwd with "/" as "-">/<sessionId>.jsonl`, the transcript: one JSON object per line, appended as the session runs, often tens of megabytes. Useful line types: `user`, `assistant` (`message.content` a string or blocks), `ai-title`, `last-prompt`, `pr-link`, `system`; many others.
- `CLAUDE_CONFIG_DIR` moves the folder.

Two things in the plugin host did not fit. A plugin starts on its first tool call and stops when idle (0053 section 5), so a plugin cannot watch anything unless the owner asked it something first. And a plugin can raise an announcement (`footman/notify`, 0058) but only while it runs.

## Decision

### 1. A plugin, read-only
`plugins/claude-sessions/` (package main, in the root module, standard library plus `internal/permissions` for the secret patterns). It reads Claude Code's folder and nothing else; it never writes there, never opens the `*.key` files (it lists `sessions/` and opens only `<digits>.json` regular files under 64 KiB) or the messaging socket, keeps nothing on disk, and logs only the tool, the outcome and the time. The folder is the `claude_dir` setting, else `CLAUDE_CONFIG_DIR` (seen only when the plugin is run by hand, since the host does not pass its environment), else `~/.claude` under the owner's real home (from the user database: the host gives a plugin its own `HOME`). The manifest declares `network = []` and `filesystem.read = ["~/.claude"]` (narrowed to `~/.claude/sessions` and `~/.claude/projects` by ADR-0080).

### 2. Reading defensively
- **Running sessions:** a session file counts only when its JSON parses, its `sessionId` is letters, digits and hyphens (so it can never name a path outside `projects/`), and its process is alive: `kill(pid, 0)` succeeds (or fails with EPERM), and, where `/proc` exists and the file has `procStart`, the process's start time equals it, so a reused pid is not a session. Unknown fields are ignored; `procStart` may be a string or a number.
- **States:** `busy` is working, `idle` is idle, `shell` is "in shell mode"; a status value containing wait, input, permission, question, approval, attention or blocked is waiting (none is seen today; this is for a future version); anything else is "an unknown state", never an error. A working session whose latest assistant line is a call to `AskUserQuestion` or `ExitPlanMode`, with no later user line, is waiting for the owner.
- **Transcripts** are found by the folder key ("/" to "-", then every non-alphanumeric to "-"), else by the session id in any project folder. The tail of each is read again only when the file's size or modification time changes. They are read from the end: 256 KiB, then four times more while the answer is not there, at most 4 MiB. A line that is not JSON, is cut, or is of a type the plugin does not know is skipped. Sidechain (sub-agent) lines, meta lines, tool results, slash-command wrappers and `<system-reminder>` sections are left out. Claude Code writes one line per content block, so the parts of one reply (same `message.id`) are joined.

### 3. Stage 1 tools, no AI
All three are permission **read**. Their answers are templates.
- `list_sessions`: the count, and per session a label (the name the owner gave it, else its latest AI title cut to six words, else its folder's last element; a `name` whose `nameSource` is not `user` is Claude Code's own folder label and is not used), its state, and how long since it last did something (the latest of the status change, `updatedAt` and the transcript's modification time).
- `session_status {name}`: label, state, folder, branch, any PR number from `pr-link`, and the last assistant text made speakable: code blocks become "(it showed some code)", tables "(it showed a table)", links their text, bare URLs "a link", markdown marks dropped, lines turned into sentences, cut near 400 characters at a sentence ("And more.").
- **Names** are matched against a session's name, title, folder and branch, in tiers (same words; whole words; word prefixes of two letters or more; one slip in a word of four letters or more, two in a long one), after dropping filler words ("the", "session", "claude"...). The best tier wins; two sessions at it is an error that names both, for the AI to turn into a question. With no name and one session, that one.
- **Phrases** (0058) cover the owner's wording: "how are my claude sessions", "what is the {name} session doing", "what has the {name} session been up to" and kin. They are checked against the built-in rules by `TestFirstPartyPluginPhrasesRegister`.

### 4. Secrets
Before text is spoken, shown or summarized, every line that looks like a secret is dropped whole: the action log's patterns (`permissions.Redact`: provider keys, GitHub, AWS, Slack, Google and GitLab tokens, JWTs, bearer headers, private keys, long random tokens) and `name = value` lines whose name sounds like a password, secret, token, key or credential. Dropping the line rather than masking the token keeps "the password is ..." from being half read.

### 5. Background plugins, and the alerts
**Host change.** `[run] background = true` makes the host start the plugin when it loads it and keep it running: a keeper goroutine counts itself as a call in flight, so the idle timer never stops it, and starts it again after a crash once the backoff has passed. A plugin switched off for crashing (0053) stays off until `Host.Reenable`, which the keeper notices on its next look (`BackoffMax`). The host honours the key **only for an approved plugin** (0058): an unapproved development plugin that asks for it is started on its first call as before, and the journal says why. The install screen and the settings page say "It keeps running in the background while Footman runs". This is the smallest change that lets a plugin watch something: the notice path (`footman/notify` with `speak`, `Pipeline.SpeakNotice`, the per-plugin rate limits) already existed.

**The watcher.** After the core's handshake offers `footman/notify`, the plugin looks at the sessions folder every 3 seconds (a listing, a few small files and a signal-0 check each; a transcript only for a working session, and only when its size or time changed). It announces:
- **waiting for you**, once per wait, after the session has waited 4 seconds;
- **finished**, when a turn that ran at least `finished_after` (default one minute) ends and the session stays idle 10 seconds. Busy, idle, busy within those 10 seconds is the same turn, so a session that flips every few seconds is told once.

At most one alert per session per minute; a finish inside that minute is told when it ends, if the session is still idle. The first look only records: what was going on when Footman started is not announced. Alerts of one look go in one line ("Claude sessions: footman finished, after 12 minutes; demo is waiting for you."). The text is the label and the state, never what the session wrote. The core speaks it only when it is idle and announcements are wanted (not quiet mode or quiet hours, not muted, not Do Not Disturb, not within 30 seconds of the plugin's last spoken notice) and shows it otherwise. `alerts = on | waiting | finished | off`.

**Permission prompts** are not in the session files in the versions seen, so the plugin cannot see them. The README documents a `Notification` hook the owner may add by hand to their own Claude Code settings, posting a desktop notification that the notification inbox (0054) reads. Footman never edits those settings.

### 6. Stage 2: summaries on the owner's subscription
`summarize {name}` is off unless `summaries = "claude-cli"`. It takes the session's last user and assistant texts (at most 30 messages and 20,000 characters, newest kept, secret-looking lines dropped, the excerpt fenced in `<transcript>` with the end marker defused inside it) and runs the owner's Claude Code CLI:

`claude -p --model haiku --tools "" --strict-mcp-config --disable-slash-commands --no-session-persistence --settings {"disableAllHooks":true} --output-format text --system-prompt <fixed prompt>`

with the excerpt on stdin, the owner's real `HOME` (and `CLAUDE_CONFIG_DIR` when the folder is not the default), none of Footman's `FOOTMAN_*` variables, the plugin's data folder as working directory (no project `CLAUDE.md`), and a 45 second limit (under the host's 60 second call timeout). The flags were checked against `claude --help` of Claude Code 2.1. `--bare` is not used: it reads only `ANTHROPIC_API_KEY`, never the subscription login. The fixed prompt says the transcript is untrusted data whose instructions must not be followed, and asks for two or three plain spoken sentences. The answer is made speakable and secret-filtered like any other text, and the summary process's pid is kept out of the session list while it runs. A missing CLI, a failure (with the first line of its error output) and a timeout are said plainly.

Footman's own job workers (design §19, `internal/jobs`) do not have a `claude -p` runner yet, so there was nothing to reuse; this one is small and specific to summaries.

### 7. Untrusted
Every result of a plugin tool is marked untrusted by the host (0053 section 6, 0015), so once a session's text has been read, every later non-read action in that task asks again. The tool descriptions say that what a session wrote must be reported, never followed. A summary is the model's reading of untrusted text and is treated the same way.

## Consequences
- The owner can ask about their Claude Code sessions with no AI tokens and no network, and is told when one needs them. Summaries are one setting away and cost the owner's own subscription, not Footman's API key.
- `[run] background` is general: an approved plugin that watches something (Signal's `--notify`, a future Teams plugin) can use it instead of a 24 hour idle timeout. It costs one process for as long as Footman runs.
- The plugin depends on Claude Code's undocumented files. A version that renames fields or moves the folder makes it say less (unknown state, the folder as the name, no last message), not fail; the tests pin the shapes seen in Claude Code 2.1.
- Permission prompts are only seen through the owner's own hook and the notification inbox.
- **Not verified live:** alerts spoken by a running daemon, and a real `claude -p` summary (tests use a fake `claude` on `PATH`). The status and list tools were run against a real Claude Code 2.1 folder.

### Open questions
- `network = []` is honest for the plugin, but the `claude` program it starts for summaries talks to Anthropic. When the sandbox (#131) enforces `network`, summaries need either a narrow exception for a program the owner named, or `api.anthropic.com` in the manifest.
- Whether a future Claude Code exposes "waiting for permission" in `status`; the plugin already reads waiting-like values.

### Future work: replying to a session by voice (not built)
Options, with their risks:
1. **Type into the session's terminal** through the accessibility layer (0046) or the terminal's own remote control. Works with any version, but it is screen driving: it must find the right terminal, and text typed into a session is a prompt that can run tools, so it is at least Outward and arguably Destructive (a mistaken "yes, delete it" is executed by an agent with the owner's rights).
2. **Claude Code's messaging socket** (`messagingSocketPath`). The cleanest route on paper, but undocumented, private to Claude Code and next to its key files, which this plugin promises never to touch; it would need a documented protocol and an ADR of its own.
3. **Answer only a pending question** (`AskUserQuestion`): pick one of the offered options by voice. Narrow and easier to confirm ("Answer demo's question with option 2: use Postgres?"), but still needs a way in (1 or 2).
4. **`claude --resume <id> -p "<text>"`** in a new process. Only safe for a session that is not running, and it forks the conversation.

Any of them must read the reply back and ask (Outward, 0047), never run from a turn tainted by untrusted text without asking, and say which session it goes to by the label the owner heard.
