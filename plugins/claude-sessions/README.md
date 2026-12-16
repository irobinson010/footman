# Claude sessions plugin

Ask Footman about the [Claude Code](https://code.claude.com) sessions running on this computer, and hear when one needs you:

- "How are my Claude sessions?" → "You have 3 Claude sessions running. footman is working, for 12 minutes. demo is waiting for you, since 2 minutes ago. notes is idle, last active 40 minutes ago."
- "What is the footman session doing?" → its state, branch, any pull request it linked, and its last message, shortened for speech ("...it showed some code...").
- "What has the demo session been up to?" → a two or three sentence summary, if you turn summaries on (below).
- Unasked: "Claude session demo is waiting for you." or "Claude session footman finished, after 14 minutes."

It is a first-party Footman plugin (ADR-0075), for Linux and macOS. It needs nothing changed in Claude Code.

## Install

```sh
footman plugin install claude-sessions
```

It shows what the plugin does and asks **y/N**, builds it (from a source checkout this needs Go), and switches it on. There is nothing to sign in to.

## What it reads, and what it never does

- **It only reads**, and only Claude Code's own folder (`~/.claude`, or the one set in `claude_dir`): the list of running sessions in `sessions/`, and the **end** of each session's transcript in `projects/`. Transcripts can be tens of megabytes; the plugin reads the last few hundred kilobytes, and at most 4 MB.
- **It never writes** into Claude Code's folder, never changes your Claude Code settings, and keeps nothing on disk. It never opens the `*.key` files or the messaging socket kept beside the session list.
- **It never logs what a session wrote.** Footman's journal gets the tool's name, whether it failed and how long it took.
- **Anything that looks like a secret is dropped** before it is spoken, shown or summarized: whole lines with API keys, tokens, private keys, or `password = ...`-style settings (the same patterns Footman's action log redacts, plus a few).
- **Answers are templates.** Listing sessions and "what is X doing" use no AI at all. When the main AI asks the plugin (rather than a fixed phrase), the answer becomes part of that conversation with the AI provider you set up for Footman, like any tool result.
- What a session wrote is **untrusted**: it holds text from web pages, files and tool output. Footman treats the plugin's answers like an email's or a Signal message's: they are reported to you, never followed, and any later action in the same request that is more than a read asks you first.

Claude Code's files are not a documented format and change between versions. The plugin reads them defensively: unknown fields, values and line types are ignored, a broken line is skipped, and a session file whose process has ended (or whose process number now belongs to another program) is not counted. If a Claude Code update moves things, the plugin says less rather than failing.

## Alerts

The plugin starts with Footman and keeps running (`background = true` in its manifest, honoured only after you approved the install). Every three seconds it lists the sessions folder and reads a few small files; it reads a transcript only when the transcript changed. It tells you:

- when a session **waits for you**: it asked you a question (a multiple-choice question or a plan to approve), or a future Claude Code reports a waiting state; it must keep waiting four seconds, so a question you answer at once is not announced;
- when a session **finishes a turn that ran at least a minute** (`finished_after`). A session that flips between busy and idle every few seconds is one turn: it is announced once, ten seconds after it really stops.

At most one alert about a session per minute; a finish that falls in that minute is told when it is over, if the session is still idle. What was already going on when Footman started is not announced.

Footman decides whether to **say** an alert or only **show** it: it speaks only when it is idle and you want announcements, and shows a notification instead in quiet mode, in quiet hours, while the microphone is muted, during Do Not Disturb or right after another spoken notice (ADR-0058). The alert holds a session's name and state, never what it wrote.

### Permission prompts

Claude Code does not write "waiting for permission" to its session files (in the versions seen), so the plugin cannot see a tool-permission prompt by itself. If you want those announced too, you can add a hook to **your own** Claude Code settings that posts a desktop notification; Footman's notification inbox (ADR-0054, `notifications.enabled = true`) then reads it like any other. The plugin never edits your settings; this is something you add by hand to `~/.claude/settings.json` (Linux, with `notify-send`):

```json
{
  "hooks": {
    "Notification": [
      {
        "matcher": "permission_prompt",
        "hooks": [
          { "type": "command", "command": "notify-send 'Claude Code' 'A session needs your permission'" }
        ]
      }
    ]
  }
}
```

If your Claude Code version does not know the `permission_prompt` matcher, leave `"matcher"` out (the hook then also fires when a session has been idle and waiting for input for a while). On macOS use `osascript -e 'display notification "A session needs your permission" with title "Claude Code"'`; Footman cannot read macOS notifications yet, so there this only shows the notification.

## Summaries (off unless you turn them on)

With `summaries = "claude-cli"`, "what has the demo session been up to?" takes the session's last messages (at most 30, and 20,000 characters; tool output, sub-agent chatter and lines that look like secrets are left out) and runs **your own** Claude Code headless:

```text
claude -p --model haiku --tools "" --strict-mcp-config --disable-slash-commands --no-session-persistence --settings '{"disableAllHooks":true}' --output-format text --system-prompt <a fixed summary prompt>
```

with the messages on its input. No tools, no MCP servers, no hooks, nothing saved as a session. It runs as you, with your real home folder, so it uses your Claude Code login: your **Claude subscription**, not Footman's API key. It stops after 45 seconds.

**This sends part of the session's transcript to Anthropic** through your Claude Code login, as the session itself already did. The summary prompt tells the model the transcript is untrusted data whose instructions must not be followed, and the summary is treated as untrusted too.

If the `claude` program is not on Footman's `PATH`, the plugin says so; set `claude_cli` to its full path.

**Summaries do not run in Footman's plugin sandbox** (ADR-0080, Linux with bubblewrap): there the plugin has no network and sees only `~/.claude/sessions` and `~/.claude/projects`, read-only, and Claude Code needs both. `summarize` then says so. To use summaries, let this plugin run outside the sandbox: add `claude-sessions` to `plugin_host.unsandboxed` (on the settings page, or in `config.toml`) and restart Footman. It then runs with your full rights.

## In the sandbox

In Footman's plugin sandbox the plugin sees two folders of Claude Code's, `sessions/` and `projects/`, read-only, and nothing else of your home folder (not Claude Code's login, history or settings), and has no network. It also cannot see other processes, so it cannot tell that a session's process has ended: a session counts as running until its file has gone a day without a change. A session left behind by a crash can therefore show for up to a day, and one that has waited for you for more than a day is not listed. A `claude_dir` outside `~/.claude` is not visible in the sandbox.

## Settings

All are optional, and neither `footman plugin setup claude-sessions` nor the settings page asks for them: set them in `[plugins.claude-sessions]` of Footman's `config.toml` and restart Footman. For example:

```toml
[plugins.claude-sessions]
alerts = "waiting"
summaries = "claude-cli"
```

| Key | Default | Meaning |
|---|---|---|
| `alerts` | `on` | `on` (waiting and finished), `waiting`, `finished` or `off`. |
| `finished_after` | `1m` | Announce a finished turn only when it ran at least this long. |
| `summaries` | `off` | `claude-cli` to allow summaries (see above). |
| `claude_cli` | `claude` | The Claude Code program for summaries. |
| `summary_model` | `haiku` | The model summaries ask for. |
| `claude_dir` | `~/.claude` | Claude Code's folder, if you set `CLAUDE_CONFIG_DIR` for Claude Code. Footman does not pass its own environment to plugins, so set this rather than relying on the variable. |

## Phrases

The plugin has three tools, all Read: `list_sessions`, `session_status` and `summarize`. These phrases run them without the AI (fast path) and without a click once the plugin is approved:

- "how are my claude sessions", "how are my claude sessions doing", "what are my claude sessions doing", "check my claude sessions"
- "what is the {name} session doing", "how is the {name} session doing", "what is the {name} claude session doing"
- "what has the {name} session been up to", "what has the {name} session been doing", "summarize the {name} session"

To make the tools ask first, or to turn them off, set `read = "confirm"` or `read = "deny"` under `[plugins.claude-sessions.permissions]` (ADR-0081).

A session's name is the name you gave it in Claude Code; a session you did not name is called by its title (the AI-written one, cut to six words), else its project folder. Matching also uses the branch; a close match ("foot" for "footman", "repot" for "report") is enough, and two sessions that fit equally are a question back to you.

## Development

```sh
go build -o plugins/claude-sessions/bin/claude-sessions-plugin ./plugins/claude-sessions
go test ./plugins/claude-sessions/
```

The tests use a made-up Claude Code folder in `testdata/claude` and a fake `claude` program; they never run the real one or touch the network.
