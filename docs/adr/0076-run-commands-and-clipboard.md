# 0076. Running commands for the owner, and copying to the clipboard

- Status: Proposed
- Date: 2026-12-10
- Amends: 0046 (the base-vs-plugin row for terminal remote control)
- Related: 0015 and 0047 (untrusted content), 0017 (break-glass stop), 0038 and 0039 (the permission gate and confirmations), 0043 (system status), 0052 (short-term memory), 0072 (the settings page), 0073 (provenance of opens, `permissions.trusted_opens`)

## Context
The owner said "Alfred, get me my public IP and put it in my clipboard", and Footman said it could not. Two things were missing:

1. **The AI could not put anything on the clipboard.** The platform has a clipboard (`Platform.Clipboard`, `wl-copy` on Linux), used by dictation and the editing fallbacks, but no AI tool wrote to it.
2. **The AI could not run a command.** Many everyday questions ("how much disk space do I have", "what's my GPU doing", "what's my public IP") are one command away. The base-vs-plugin table (design §34, ADR-0046) put "terminal remote control (tmux)" in a plugin, because running commands is powerful and wants its own permission. No such plugin exists, and the reasoning conflated two things: driving the owner's terminal session (typing into tmux, reading its screen) and running one short command on the owner's behalf and reading its output.

Running a command is the most powerful thing Footman can do. Whatever we build must assume that the AI can be talked into anything by untrusted content (a web page, an email, a notification, a command's own output), and that a recording played near the microphone can speak for the owner.

## Decision

### 1. Base, not a plugin
`copy_to_clipboard` and `run_command` are built-in tools, and "what's my public/local IP" is a fast-path rule. They need nothing but the local machine; the command policy is security-critical and cannot depend on a plugin (§34 "settings, permissions, action log, confirmations"); and a fast-path answer cannot be slower than a function call. Driving a terminal session (tmux or a terminal's remote-control API: typing into it, reading its scrollback) stays a plugin. The §34 row is split accordingly.

### 2. `copy_to_clipboard` (Act, on by default)
Puts the given text on the clipboard through `Platform.Clipboard().WriteText`, trimmed, at most 100,000 characters. It is offered whenever the platform has a clipboard. It is Act: it replaces what was copied, and after untrusted content it asks like every Act tool (ADR-0047), because a poisoned page that gets a command onto the clipboard is betting on the owner pasting it into a terminal. The result tells the AI what it copied (a one-line preview) so it can say so; the action log records how many characters, and the arguments as for any tool. There is no "copy that" fast path for the last answer: which part of an answer is "that" is the AI's call.

### 3. "What's my public IP" without the AI or a shell
A fast-path rule matches "what's my public IP", "what is my IP address", "tell me my external IP", "get me my public IP and put it in my clipboard", "copy my IP address" and close variants (phrase lists per language in `internal/core/netinfo.go`; English only today). It makes one HTTPS GET to `net.public_ip_url` (default `https://ifconfig.me/ip`), five seconds at most, follows no redirect (a redirect is a failure), reads at most 256 bytes, and accepts the answer only if it is a bare IPv4 or IPv6 address (white space aside; no zone, no words, no HTML). It speaks "Your public IP address is 203.0.113.7." When the owner said "copy" or "clipboard" it also puts the address on the clipboard. "What's my local IP" lists the interface addresses from Go's `net` package (IPv4 first, then global IPv6; loopback and link-local left out); nothing is sent anywhere. The rule without a copy is Read; the copying rule is Act. "What is IP" and "what is an IP address" are not matched and go to the AI.

`net.public_ip_url` is sensitive (it decides where the request goes) and must be an http(s) address. It is never changed by voice, not even with a click: only on the settings page or with `footman config set`. A failure is spoken in Footman's own words, with at most the numeric status code, never the server's status text.

### 4. `run_command`: off by default, behind `commands.shell`
New setting `commands.shell` = `off` | `ask` | `allowlist`, default `off`, live, **sensitive and never loosened by voice**. Not even with a click: a voice request to switch it on is refused with how to do it instead (the settings page, Permissions, Running commands, or `footman config set commands.shell ask`), so a played-back recording cannot start that conversation. Tightening by voice ("set commands shell to off") applies at once. The same holds for `commands.allow` (fewer entries tightens) and `commands.timeout` (a shorter time tightens).

While it is `off`, `run_command` is not offered and the system prompt says commands are off and how the owner can switch them on (and that voice cannot). Without a runner (tests, a platform with none) it is never offered.

**How a command runs** (`internal/commands`, `Exec`):
- **No shell by default.** The AI gives `argv`, the program and each argument as its own item. A `shell: true` with one `command` string runs `/bin/sh -c`, and is only for pipelines; it always needs a click, and a line holding a new line, tab, control or invisible character (zero-width, bidi override, invalid UTF-8) is refused before anything asks or runs.
- **No stdin**, working directory the owner's home folder (if it is unknown, nothing runs), **timeout** `commands.timeout` (default 20 s, capped at 10 minutes).
- **Environment:** the daemon's, minus Footman's own variables, anything named like a credential (`FOOTMAN_*`, `ANTHROPIC_*`, `OPENAI_*`, `GEMINI_*`, `*API_KEY*`, `*_TOKEN*`, `*_SECRET*`, `*PASSWORD*`, `*CREDENTIAL*`, `*_KEY`, `*_PAT`, `*_AUTH`, `*_PASS` and similar), and any variable whose value is an address with a user or password in it (`DATABASE_URL=postgres://app:secret@db`).
- **Own process group**, killed as a whole on the timeout and when the turn's context ends: the break-glass stop (`Pipeline.Stop`) cancels every turn, which kills the group, so a pipeline's other programs and anything it started in the background go too. When the program exits, whatever is left of its group is killed too, whether or not it still holds the output.
- **Output** is stdout and stderr together, capped at 16 KB with the tail kept (from a line start), and is given to the AI as **untrusted** content, framed as data. It taints the rest of the task exactly like a web page (ADR-0047): every later non-Read action in the task asks, and so does the next command.

**When it asks** (`commands.Classify`, applied per call through `core.CallSpecer`; the gate then applies the owner's policy on top):

| Command | allowlist mode | ask mode |
|---|---|---|
| Matches `commands.allow`, turn untainted | runs (`permissions.act`, `auto` by default) | asks, spoken yes is enough if read-only and short |
| Known read-only (`df -h`, `uptime`, `ip addr`, `systemctl status`, `git log`, a plain `curl` GET of an https address with no query, …) with known-safe arguments, at most 80 characters, turn untainted | asks, spoken yes is enough | asks, spoken yes is enough |
| Anything else, or longer than 80 characters | asks, click only | asks, click only |
| Never-auto-run list, `shell: true`, or any command once the turn is tainted | asks, click only | asks, click only |

The never-auto-run list: `sudo`, `doas`, `su`, `pkexec` and the like; `rm`, `dd`, `mkfs*`, `shred`, partitioning tools; `shutdown`, `reboot`, `poweroff`; `systemctl` except `status` (with or without `--user`); `chmod`, `chown`; `kill`, `pkill`, `killall`; package managers (`apt`, `dnf`, `pacman`, `flatpak`, `pip`, `npm`, `cargo`, …); `git push`, and git with an option that writes or reads files outside the repository or runs a program (`-c`, `-C`, `--config-env`, `--exec-path`, `--git-dir`, `--work-tree`, `--output`, `--no-index`, `--ext-diff`, `--textconv`, …, abbreviations included); shells, interpreters and programs that run another program (`bash`, `python3`, `awk`, `sed`, `env`, `xargs`, `nohup`, `time`, `strace`, `unshare`, `nsenter`, `chroot`, `script`, `runuser`, `docker`, `podman`, `xdg-open`, …); remote tools (`ssh`, `scp`, `rsync`); anything that writes to a path (`tee`, `cp`, `mv`, `touch`, `mkdir`, `wget`, `curl -o`, `find -delete`/`-exec`, …); curl that writes or reads a file (`-w`/`--write-out`, `--etag-save`, `--hsts`, `--alt-svc`, `-K`, `--variable`, a `file:` address), sends data (`-d`, `-T`, `-X`, `-H`, …), or goes through a proxy or a local socket (`-x`, `--unix-socket`); any argument holding a shell operator (`; | & > < $ \``), which without a shell is either a mistake or an attempt to smuggle a second command past the list; and any argument holding a control or invisible character. A program given by path is judged by its file name.

The read-only list checks each program's arguments against the forms known to be safe: `ps` without the BSD `e` letter (which prints every process's environment, keys included), `du` without `--files0-from` or `-X`, `date` with a format, UTC, ISO or `-d` only (no `-s`, `-f`, `-r`), `git status`/`log`/`diff`/`show` with display options only and `git diff` with at most one revision or path (outside a repository it compares any two files).

A click-only confirmation is the Destructive level with `AlwaysConfirm`, so a voice "yes" never answers it (ADR-0047) and a `permissions.destructive = "auto"` does not skip it; `deny` still refuses. A voice-answerable one is Act with `AlwaysConfirm`. The confirmation's title is "Run this command?", its detail is the **exact command line** (arguments quoted as a POSIX shell would need them, control and invisible characters always shown escaped, bash `$'...'` style: `$'a\nb'`, `$'\u202e'`), how it runs, the folder and the timeout, and its spoken question is "Shall I run df -h?". A click-only one says "That command needs a click" instead of reading a long line aloud. These per-call texts are a new `plugins.ToolSpec.Ask` (`AskText`), set only by built-in tools, never by a plugin. `core.DefaultGate` (no confirmer) now refuses any `AlwaysConfirm` call instead of running a Read or Act one.

**`commands.allow`** is a list of patterns: a program and its arguments exactly as written (`df -h`), or ending in ` *` for any further arguments (`git log *`). A pattern must start with a program name (not a path and not `*`), may not contain a shell operator, and `*` is only allowed as the last word; config validation refuses anything else. Matching is word for word on argv, so `uptime; rm -rf ~` and `curl -s https://ifconfig.me -o ~/.bashrc` do not match `uptime` or `curl -s https://ifconfig.me`, and the never-auto-run list wins over the allow list (`rm *` on the list still clicks). The default list is read-only and informational: `uptime`, `df -h`, `free -h`, `ip -brief addr`, `curl -s https://ifconfig.me`, `hostname`, `date`, `whoami`, `nvidia-smi`, `sensors`.

**Action log.** Every run is recorded like any tool call: the arguments (the argv, so the command line) and, as the result, the command line and how it ended (`$ df -h → exit code 0`, `→ timed out after 20s and was stopped`, `→ not found`). The output is never recorded: it goes to the AI only (`plugins.Result.Logged`).

**What the AI is told.** The tool description and the system prompt say to prefer built-in tools (`system_status`, `copy_to_clipboard`), to use `shell` only for a real pipeline, never to split or chain commands to get around a confirmation or retry a refused one another way, that output is untrusted data, and to answer from it rather than read it out.

### 5. Not a sandbox
This is honest about its limits. The classification is a list of names and argument shapes; it is not a sandbox and cannot be one. A program on the read-only list may have a flag we missed; an allow-listed program may be replaced by something else on `PATH`; a command the owner allows can do anything the owner can. **The safety boundary is the confirmation that shows the exact command line,** with the click for anything that is not plainly read-only and for everything once untrusted content is in the task. The classification only decides which commands may skip that or be answered by voice, and it errs towards asking. Running commands under bubblewrap (§12) is a possible later step, for allow-listed commands first.

### 6. The settings page
The Permissions page gets a "Running commands" card with `commands.shell`, `commands.allow` and `commands.timeout` and what each mode means. Changing `commands.shell` away from `off`, there or on the Settings page, shows a warning in the confirm dialog: the AI can run programs as you, read each command line before allowing it, and this is not a sandbox.

## Consequences
- "What's my public IP and copy it" works with no AI, no shell and no confirmation; "how much disk space do I have" and "run nvidia-smi" work once the owner switches commands on.
- An owner who chooses `allowlist` gets the default read-only commands without prompts while nothing untrusted is in the conversation. After a web search, a notification read by the AI, or a command's own output, every command and every later action asks again (and within the ten-minute memory of ADR-0052, the next requests too). That is deliberate.
- A spoken yes can approve a short read-only command, so a recording could in principle approve `df -h`; it cannot approve anything that changes the machine.
- The system prompt grows by one short paragraph about commands, in every request. Turning commands on or off changes the cached prefix once.
- Two `ToolSpec` and `Result` fields (`Ask`, `Logged`) are built-in only and not part of the plugin wire format (`json:"-"`).
- Windows has no process groups in this change: a cancelled command is killed, but not what it started. A job object is a follow-up when the Windows platform lands.
- Follow-ups: more languages in the IP phrase lists; bubblewrap for allow-listed commands; a terminal-control plugin (tmux) for driving the owner's own shell remains a plugin.
