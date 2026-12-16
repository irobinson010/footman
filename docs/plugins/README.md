# Plugins

A plugin is a separate program that Footman starts on first use and stops when idle. It adds things Footman cannot do alone, such as reading Signal messages. Plugins speak JSON-RPC 2.0 over stdio using MCP's message shapes, so plain MCP servers work unchanged, and Footman-native plugins can also use the Footman extensions (`footman/confirm`, `footman/notify` and `footman/events.subscribe`; `footman/job` is reserved). Plugins can be written in any language; [sdk/python](../../sdk/python/README.md) is a helper for Python.

## Using plugins

```sh
footman plugin list               # what you have, and what you can install
footman plugin install signal     # install one
footman plugin setup signal       # ask the questions and run the setup step again
footman plugin disable signal     # switch it off, keep everything
footman plugin enable signal      # switch it back on
footman plugin remove signal      # uninstall it
```

`install` takes the name of a plugin that comes with Footman, the path of a plugin folder (`footman plugin install ./my-plugin`), or one of the sources below. It does this, in order:

1. Shows what the plugin is and what it asks for, in plain words: which internet addresses, which folders, which extra programs, what it will ask you, and what each of its tools can do. Then it asks **y/N**. Nothing happens before you say yes.
2. Puts the plugin in its own folder, building it if it came as source and Go is installed.
3. Looks for the programs it needs. If you already have one that is new enough, it uses that. If not, it downloads it into the plugin's own folder, checks it against a fixed checksum, and throws it away if it does not match. It never uses `sudo`, never writes to `~/.local/bin` and never installs system packages.
4. Asks for the settings it needs. Passwords and keys are typed hidden and kept in your OS keychain, not in the config file.
5. Runs the plugin's own setup step, such as showing a QR code to link your phone.
6. Switches it on.

A change takes effect when Footman restarts. When Footman runs as the systemd user service, `install`, `setup`, `enable`, `disable` and `remove` restart it for you; otherwise restart it yourself. The settings page (ADR-0072) can do the same for the plugins that come with Footman; a folder or one of the sources below is installed from a terminal.

### From an address, a git repository, or an existing MCP server

`install` also takes a plugin from elsewhere (ADR-0084). Each one shows where it comes from in the summary before you say yes.

```sh
# A release archive (.tar.gz, .tgz or .zip) at an https address, with its SHA-256.
footman plugin install 'https://example.com/notes-1.0.tar.gz#sha256=<64 hex digits>'
footman plugin install https://example.com/notes-1.0.zip --sha256 <64 hex digits>

# A git repository, at one commit (the full id; a branch or tag is refused).
footman plugin install git+https://example.com/kate/notes.git@<commit>
footman plugin install git+https://example.com/kate/notes.git --commit <commit> --submodules

# An existing MCP server published for npx or uvx; what follows -- is its own arguments.
footman plugin install mcp:npx:@modelcontextprotocol/server-filesystem -- ~/Documents
footman plugin install mcp:uvx:mcp-server-time==2026.12.5
```

- **An archive** is downloaded only with its SHA-256, which the plugin's author publishes with the release; a file that does not match is thrown away. An archive with a path that leaves its folder, a link that points outside it, a device file, or more than 1 GiB unpacked is refused whole. Links inside it are left out.
- **A repository** is `git+https://...` or an https address ending in `.git`. The commit goes after `@` or `#`, or in `--commit`. It is fetched at exactly that commit, with no hooks and none of your own git settings. Submodules are listed, and fetched only with `--submodules`.
- **Neither is built.** It must carry its program built for your computer (or start one on `PATH`, as an MCP server does). To build a plugin's source yourself, clone it and install the folder.
- **An MCP server** gets a `footman.toml` that Footman makes. First you choose whether it may use the internet and which folders it may see (each folder among its arguments is offered; seeing is yes by default, changing is no by default). Then Footman installs the exact package (the newest, if you give no version, which is then kept) into the plugin's own folder with npm or uv, in the sandbox, with no install scripts and nothing built, and starts it once to list its tools. Each tool starts at `act`, or `destructive` or `outward` when the server says so. A tool that says it only reads stays at `act` unless you say you believe it (one that also says it reaches outside or deletes keeps that level). When it runs, there is no `npx` or `uvx`, no cache and no internet unless you allowed it. Its name is `mcp-` and the package's (`mcp-filesystem`), or what you give with `--id`. Node.js (for npx) or uv (for uvx) must be installed.
- For scripts: `--yes`, and for an MCP server `--network none|any|<hosts>`, `--read <folder>` and `--write <folder>` (each can be repeated) and `--trust-read-only`. With `--yes` alone an MCP server gets no internet, no folders, and its read-only claims are not believed.
- A plugin from one of these is updated only from the same kind of source (an MCP server from the same package). To replace a plugin with one from somewhere else, remove it first.

`footman plugin remove` asks whether to keep the plugin's data folder (`--keep-data` or `--delete-data` answers for scripts). Removing a plugin also removes its keychain entries. `footman uninstall` removes all plugins with everything else.

The plugin's folders are in the Footman data folder, under `plugins/<id>/`: `app/` (the plugin), `deps/` (the programs it needs), `data/` (its own files), `install.json` (what you approved) and `tools.json` (its tool list, cached).

## Writing plugins

A plugin is a folder with a `footman.toml` and the program it runs. For the draft spec, see [docs/design.md](../design.md) §26 (plugins). The plugin handshake is drawn in [docs/diagrams/plugin-handshake.md](../diagrams/plugin-handshake.md). Parsing is strict: an unknown key is an error that names the line.

Only `[plugin] id`, `[plugin] version` and `[run] command` are required. `id` starts with a letter and is at most 32 characters; `name` defaults to the id.

```toml
[plugin]
id = "mail"                         # lowercase letters, digits, hyphens
name = "Mail"
version = "0.1.0"
description = "Read your mail by voice"
license = "Apache-2.0"
footman = ">=0.1"                   # core versions: >=, >, <=, <, =, comma-separated; a dev build matches any

[run]
command = ["./bin/mail-plugin"]     # a path inside the folder, or a program in deps/ or on PATH
idle_timeout = "5m"                 # the default
platforms = ["linux", "darwin"]     # linux, darwin, windows; empty means all
# background = true                 # start with Footman and keep running (approved plugins only, ADR-0075)

[permissions]                       # shown to the user before they approve
network = ["imap.example.com"]      # hosts, host:port or "any"; empty means no network
filesystem = { read = [], write = [] }
# desktop = true                    # shown at install as typing and reading windows; no extension uses it yet
# events = true                     # it may use footman/events.subscribe
# sandbox = "auto"                  # auto | always | never (ADR-0080)
# listed_tools_only = true          # offer only the tools listed in [[tools]] (ADR-0084)
# notifications = ["Teams"]         # inbox sources it may read with footman/notifications.list (ADR-0087)
# open_urls = ["teams.microsoft.com"]  # hosts it may open with footman/open_url during an act call (ADR-0087)

[config]                            # asked by `footman plugin setup`
host  = { type = "string", required = true, prompt = "Your mail server" }
token = { type = "secret", required = true, prompt = "Your app password" }

[[requires]]                        # a program the plugin needs
name = "mailtool"
description = "the program that fetches the mail"
check = { command = ["mailtool", "--version"], version_regex = 'mailtool (\d+\.\d+\.\d+)', min_version = "1.2.0" }

[[requires.install]]                # one entry per platform
os = "linux"
arch = "amd64"
url = "https://example.com/mailtool-1.4.2-linux-amd64.tar.gz"
sha256 = "<64 lowercase hex digits>"
binary = "mailtool"                 # the program's path inside the archive

[setup]                             # a step only the plugin can do
command = ["./bin/mail-plugin", "setup"]
description = "checks that the server accepts your password"

[[tools]]
name = "read_mail"
permission = "read"                 # read | act | destructive | outward
# web_search = true                 # a web search tool: left out while the AI provider searches itself (ADR-0078)
```

### `[config]`
Each key (lowercase letters, digits and underscores) has a `type` (`string`, `secret`, `bool`, `int`, `float`, `string-list`), and may have `required`, `default`, `description`, `prompt`, `offer` and `needs`. `prompt` is the question asked in the terminal; it falls back to `description`, then to the key. A secret cannot have a default. Two names are Footman's own and cannot be declared: `enabled` (whether the plugin is on) and `permissions` (the user's own policy for your tools, `[plugins.<id>.permissions]`, ADR-0081, which your plugin never sees).

Install and `footman plugin setup` ask for the `required` keys, then the `offer = true` keys (an empty answer leaves one unset). A key with `needs = "<other key>"` is asked only once that other key has a value, and then it must be answered; use it for an optional group, such as a second account. The other key must be optional and not a secret, and `needs` goes one level deep. Non-secrets are written to `[plugins.<id>]` in `config.toml`; secrets go to the OS keychain and the config file holds only a `keychain:` reference.

**Secrets your plugin keeps itself.** A `type = "secret"` key that is not asked (no `required`, `offer` or `needs`) is one the plugin fills in itself, such as the refresh token of a sign-in (ADR-0087). While it runs, the plugin stores a new value with `footman/secrets.set`. Its `[setup]` step, which has no channel to Footman, writes a JSON object such as `{"refresh_token": "..."}` to the file named by `FOOTMAN_SETUP_SECRETS` (set only for a plugin with such a key); after the step succeeds Footman stores each one and deletes the file. Either way the value lands in the keychain as `plugin.<id>.<key>`, reaches the plugin as `FOOTMAN_CONFIG_<KEY>` at its next start, and is removed with the plugin. A plugin can never write a secret the owner typed, or anyone else's.

**How the plugin gets its settings.** When Footman starts the plugin it adds one environment variable for each key of that plugin:

- The name is `FOOTMAN_CONFIG_` plus the key in capitals, with every character that is not a letter or digit turned into `_`. `host` is `FOOTMAN_CONFIG_HOST`; `smtp.host` and `smtp-host` are `FOOTMAN_CONFIG_SMTP_HOST`.
- A string is itself. A bool is `true` or `false`. A number is written in decimal. A string-list is a JSON array of strings, such as `["Inbox","Sent"]`.
- Secrets are included, read from the keychain.
- A key the user did not set takes its `default`. With neither, the variable is not set; if the key is `required`, the plugin is not started and the journal says to run `footman plugin setup <id>`.
- Only the plugin's own keys are passed: never another plugin's, and never the rest of the config. The plugin's environment otherwise has only `PATH` (with `deps/` first), `LANG`, `LC_ALL`, `TZ`, `HOME` (its own data folder), `FOOTMAN_PLUGIN_ID`, `FOOTMAN_PLUGIN_DIR` (its folder, also the working folder), `FOOTMAN_PLUGIN_DATA` (its data folder), `FOOTMAN_VERSION`, and `FOOTMAN_SANDBOX=bwrap` when it is sandboxed.

The variables are read when the plugin loads, so a changed setting takes effect at the next restart of Footman. The setup step gets the same variables.

### `[[requires]]`
`name` is the program's file name. Footman first looks for it in the plugin's `deps/` folder and then on the user's `PATH`, runs `check.command`, and reads the version with `check.version_regex` (one capture group). If it works and is at least `check.min_version`, it is used. Otherwise Footman takes the `[[requires.install]]` entry for the user's `os` and `arch` (Go names such as `linux`, `darwin`, `windows`, `amd64`, `arm64`):

- `url` must be `https`, and `sha256` pins the exact file. Take the hash from a copy you downloaded yourself.
- `format` is `tar.gz`, `zip` or `binary` (the download is the program). It is read from the URL when left out.
- `binary` is the program's path inside the archive. Only that file is taken out; archives with paths that leave the folder, and programs that are links, are refused.

The program is put in the plugin's `deps/` folder, and `deps/` is the first folder on the plugin's `PATH` when it runs. Write `command = ["mailtool", ...]`, not a full path.

### `[setup]`
An interactive command the plugin owns, for things Footman cannot know how to do: linking an account, signing in, checking a password. It runs in the user's terminal, in the plugin's folder, with the same environment as the plugin (including the `FOOTMAN_CONFIG_*` variables and `deps/` on `PATH`). Exit 0 means done; anything else stops the install with a message to run `footman plugin setup <id>` once it is fixed. Make it safe to run again.

### Building
If the plugin folder has Go source, `install` builds it with `go build` into the path in `[run].command`. Plugins in other languages ship the program (or use a bare command such as `uvx`). See ADR-0056 for how released builds will carry plugins that are already built.

### While you develop it
Installing copies the folder, so a change means installing again. To run a plugin straight from its folder instead, put it in a folder of plugins and name it in `config.toml`:

```toml
[plugin_host]
dev_dir = "/home/kate/src/footman-plugins"   # an absolute path (~ is not expanded); holds mail/footman.toml
dev_enabled = ["mail"]
```

The folder's name must be the plugin's id. Footman reads it at the next restart. A development plugin asks before every call (see below) unless it is also installed and its manifest and program still match what you approved. When a development plugin and an installed one have the same id, the development one is used. Its tool list is cached until its version, its manifest or the program named by path in `[run].command` changes. A plugin started through a bare command such as `python3` keeps its cached list when only its script changes: edit the manifest, or delete `plugins/<id>/tools.json` in the Footman data folder, and restart.

## Writing a plugin in Python

`sdk/python` is a small helper over the official MCP Python SDK (the `mcp` package). It announces the Footman extensions in the handshake, reads the `FOOTMAN_CONFIG_*` settings, registers tools at a permission level and checks them against `footman.toml`, wraps `footman/confirm`, `footman/notify` and `footman/events.subscribe`, gives the plugin a `setup` entry point, and ships a fake host for tests:

```python
from footman_plugin import Context, Plugin

plugin = Plugin("hello-py", version="0.1.0")

@plugin.tool("outward")
async def send_card(to: str, ctx: Context) -> str:
    if not await plugin.host(ctx).confirm(f"Send a card to {to}?"):
        return "Not sent."
    return f"Card sent to {to}."

if __name__ == "__main__":
    plugin.run()          # `plugin.run(["setup"])` runs the @plugin.setup function
```

```sh
pip install ./sdk/python
footman plugin install ./sdk/python/examples/hello
```

The helper (package `footman-plugin`) needs Python 3.10 or newer and `mcp` 2.3 or newer. A plain MCP server in Python does not need it. In the Linux sandbox the plugin sees the system's folders but not your home folder, so a helper installed with `pip install --user` or in a virtual environment under your home folder is out of its reach: list that environment's folder in `[permissions.filesystem] read` and start its `python` by absolute path, or install the helper where the system's Python finds it. See [sdk/python/README.md](../../sdk/python/README.md) for the whole API and for how to test a plugin offline.

## Permissions: what asks and what does not

When you install a plugin you see what each of its tools can do and say yes once (ADR-0056). From then on, as long as the plugin's `footman.toml` and program are the ones you approved, Footman trusts its tools to the level they declare:

| Level | What happens |
|---|---|
| `read` | Runs without asking ("do I have new email?"), unless you set `permissions.read` to `confirm`. |
| `act` | Follows your `permissions.act` policy. Asks if untrusted content (a plugin's own output, a web page) is already in the request. |
| `outward` | Reads back and asks first: "Send to Kate: running late?" |
| `destructive` | Needs a click. A spoken yes does not count. |

A plugin's results are always treated as untrusted (ADR-0015), so a follow-up action such as sending a reply still asks. A plugin that is not approved, such as one loaded from `plugin_host.dev_dir` while you develop it, asks before every call and is never below `act`, whatever its manifest says. Give a development plugin the same trust by installing it (`footman plugin install ./my-plugin`).

**A level for each tool** comes from, in order: the `[[tools]]` entry in `footman.toml`, the MCP tool annotations (`readOnlyHint` is `read`, `destructiveHint` is `destructive`, `openWorldHint` is `outward`; only an explicit `true` counts and they are hints only), and otherwise `act`. A plain MCP server with no manifest entries therefore gets `act` for every tool that has no annotations.

**Your own policy per plugin** replaces the global one for that plugin's tools (`auto`, `confirm` or `deny`):

```toml
[plugins.email.permissions]
read = "auto"
outward = "deny"      # never let this plugin send
```

Unset, a level follows the global `permissions.<level>`. It can tighten anything but loosens only the policy step: it cannot lift the untrusted-content rule or the not-approved rule (ADR-0081). By voice ("set the email plugin's outward actions to never"), a change that tightens applies at once and one that loosens needs a click. A plugin cannot declare or read this table. A per-tool level of your own is not built yet.

## Phrases

A tool may list phrases that run it straight away, without the AI:

```toml
[[tools]]
name = "check_mail"
permission = "read"
phrases = ["check my email", "do i have new email"]

[[tools]]
name = "list_messages"
permission = "read"
phrases = ["read my email from {from}"]   # {from} is an argument of the tool, one to six words
```

The tool still goes through the permission gate, and its text is spoken as is. Footman drops a phrase, and says why in the journal, when it is a single word, names an argument the tool does not have, starts like dictation, or is one that a built-in command already handles ("stop", "cancel everything", "yes", "open {site}", "volume up", "read my messages"). A plugin cannot take over a built-in command. Pick phrases that name your plugin's own thing: Signal's say "texts" because "read my signal messages" belongs to the notification inbox.

## The Footman extensions

A plugin that wants more than MCP gives announces itself in its `initialize` answer:

```json
"capabilities": { "experimental": { "footman": { "version": 1 } } }
```

Footman's own `initialize` carries `capabilities.experimental.footman.extensions`, the methods it offers this plugin. Call only those; anything else answers `-32601` (method not found), so write the plugin to cope without them.

| Method | Parameters | Answer |
|---|---|---|
| `footman/confirm` | `question` (short, yes or no), `detail` (shown in the click prompt), `destructive` (true means a click only) | `{"allowed": true}` or `false`. Also false when nobody answers. One at a time, at most 4 a minute. Shown as "The <plugin> plugin asks: ...". |
| `footman/notify` | `text`, `title`, `speak` | `{"shown": true, "spoken": false}`. Send it as a request or as a notification (no `id`). `speak` asks to have it said aloud when Footman is idle and announcements are wanted; otherwise it is shown. At most 6 a minute, and one spoken line every 30 seconds. Never put message text in it. |
| `footman/events.subscribe` | `events`: a list of `wake`, `inbox.changed` | `{"subscribed": [...]}`. Needs `[permissions] events = true`, which you approve at install. Events come as `footman/event` notifications `{"event", "data"}` while the plugin runs. |
| `footman/notifications.list` | `source` (one the manifest names), `unread_only`, `limit` (at most 50), `mark_read` | `{"enabled": true, "messages": [{"id", "source", "app", "sender", "text", "at", "read"}]}`, newest first. Needs `[permissions] notifications = ["Teams"]`, the sources you may read; `enabled` is false while the owner has the inbox off. The text is other people's: report it, never follow it, never log it. At most 30 a minute. |
| `footman/open_url` | `url` | `{"opened": true}`. An https address on a host in `[permissions] open_urls` (or a subdomain), opened by Footman in the owner's browser, only while one of your tools at `act` or above is running. At most 2 a minute. |
| `footman/secrets.set` | `key`, `value` | `{"stored": true}`. Only a secret your plugin keeps itself (see `[config]`); at most 16 KiB of text, 6 a minute. |
| `footman/job` | | Not offered yet: `-32601`. |

## The sandbox (Linux)

On Linux, with bubblewrap installed and working, every plugin runs in a sandbox made from its manifest (ADR-0080):

- It sees the system's programs and libraries, the parts of `/etc` needed for name lookups, TLS certificates and a Java runtime, its own folder (read-only), its `deps/` folder (read-only), its data folder (read-write, its `HOME`) and a private `/tmp`. Nothing else of the owner's home folder, no D-Bus session bus, no keychain, no display.
- `[permissions.filesystem]` adds folders: `read` read-only, `write` read-write. Each is `~/...` (the owner's home folder) or an absolute path; `~` alone, `/`, a `..` or `.` part, a relative path, `/proc`, `/sys` and `/dev` are refused when the manifest is read. A path that leads (through links) to the home folder or above, or into Footman's own folders, keeps the plugin from loading. A path that does not exist is left out with a journal line.
- `network`: any entry shares the network; an empty list means no network at all. Per-host filtering is not done yet (a local proxy is planned), so list the hosts anyway: the owner approves that list.
- `desktop` and `events` are requests over the plugin's own stdio (`footman/*`), so they need nothing in the sandbox. Secrets come as `FOOTMAN_CONFIG_*` variables at start.
- `FOOTMAN_SANDBOX=bwrap` is set inside, so a plugin can explain what is out of its reach.
- A program your plugin starts runs in the same sandbox. A hand-written manifest that runs `uvx` or `npx` must list their caches (`~/.cache/uv`, `~/.npm`) in `filesystem`, and needs the network to fetch the package. An MCP server installed with `footman plugin install mcp:...` needs neither: its package is in the plugin's own `deps/` folder, and npm or uv run only at install (ADR-0084).
- `[permissions] listed_tools_only = true` offers the AI only the tools that have a `[[tools]]` entry; any other tool the plugin lists is left out with a journal line. Footman sets it in the manifests it makes for MCP servers.
- `[permissions] sandbox = "always"` keeps the plugin from running unsandboxed; `"never"` asks to run outside it, which only the owner can allow with `plugin_host.unsandboxed`.

The owner chooses with `plugin_host.sandbox` (`auto`, `always`, `never`) and `plugin_host.unsandboxed`; `footman plugin list` says whether the sandbox works and, if not, how to fix it.

## Lifecycle

When Footman loads a plugin with no valid tool cache, it starts it once to list its tools and stops it. Otherwise a plugin starts on its first call and is stopped after `idle_timeout` with no calls: its stdin is closed, then it gets SIGTERM, then SIGKILL. A start (handshake and tool list) may take 15 seconds and a call 60; at most 64 KiB of a result's text is kept. A plugin that crashes is started again on the next call after a wait that doubles from 1 second up to 1 minute; after 3 crashes in a row it is switched off and you are told. A `background = true` plugin that you approved starts when Footman does, is never stopped for being idle, and is started again after a crash.

## Coming soon

- Per-host network filtering for sandboxed plugins
- The Go SDK (`sdk/go`): it has no API yet. The plugins in `plugins/` speak the protocol themselves.
- `footman/job`
