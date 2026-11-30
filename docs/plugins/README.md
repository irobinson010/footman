# Plugins

A plugin is a separate program that Footman starts on first use and stops when idle. It adds things Footman cannot do alone, such as reading Signal messages. Plugins speak JSON-RPC 2.0 over stdio using MCP's message shapes, so plain MCP servers work unchanged, and Footman-native plugins can also use the Footman extensions (`footman/confirm`, `footman/notify`, `footman/job` and `footman/events.subscribe`).

## Using plugins

```sh
footman plugin list               # what you have, and what you can install
footman plugin install signal     # install one
footman plugin setup signal       # ask the questions and run the setup step again
footman plugin disable signal     # switch it off, keep everything
footman plugin enable signal      # switch it back on
footman plugin remove signal      # uninstall it
```

`install` takes the name of a plugin that comes with Footman, or the path of a plugin folder (`footman plugin install ./my-plugin`). It does this, in order:

1. Shows what the plugin is and what it asks for, in plain words: which internet addresses, which folders, which extra programs, what it will ask you, and what each of its tools can do. Then it asks **y/N**. Nothing happens before you say yes.
2. Puts the plugin in its own folder, building it if it came as source and Go is installed.
3. Looks for the programs it needs. If you already have one that is new enough, it uses that. If not, it downloads it into the plugin's own folder, checks it against a fixed checksum, and throws it away if it does not match. It never uses `sudo`, never writes to `~/.local/bin` and never installs system packages.
4. Asks for the settings it needs. Passwords and keys are typed hidden and kept in your OS keychain, not in the config file.
5. Runs the plugin's own setup step, such as showing a QR code to link your phone.
6. Switches it on. Restart Footman (on Linux: `systemctl --user restart footman`) and it is ready.

`footman plugin remove` asks whether to keep the plugin's data folder. Removing a plugin also removes its keychain entries. `footman uninstall` removes all plugins with everything else.

The plugin's folders are in the Footman data folder, under `plugins/<id>/`: `app/` (the plugin), `deps/` (the programs it needs), `data/` (its own files) and `install.json` (what you approved).

## Writing plugins

A plugin is a folder with a `footman.toml` and the program it runs. For the draft spec, see [docs/design.md](../design.md) §26 (plugins). The plugin handshake is drawn in [docs/diagrams/plugin-handshake.md](../diagrams/plugin-handshake.md). Parsing is strict: an unknown key is an error that names the line.

```toml
[plugin]
id = "mail"                         # lowercase letters, digits, hyphens
name = "Mail"
version = "0.1.0"
description = "Read your mail by voice"
footman = ">=0.1"

[run]
command = ["./bin/mail-plugin"]     # a path inside the folder, or a program on PATH
idle_timeout = "5m"

[permissions]                       # shown to the user before they approve
network = ["imap.example.com"]
filesystem = { read = [], write = [] }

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
```

### `[config]`
Each key has a `type` (`string`, `secret`, `bool`, `int`, `float`, `string-list`), and may have `required`, `default`, `description` and `prompt`. `prompt` is the question asked in the terminal; it falls back to `description`, then to the key. A secret cannot have a default. Only `required` keys are asked. Non-secrets are written to `[plugins.<id>]` in `config.toml`; secrets go to the OS keychain and the config file holds only a `keychain:` reference.

**How the plugin gets its settings.** When Footman starts the plugin it adds one environment variable for each key of that plugin:

- The name is `FOOTMAN_CONFIG_` plus the key in capitals, with every character that is not a letter or digit turned into `_`. `host` is `FOOTMAN_CONFIG_HOST`; `smtp.host` and `smtp-host` are `FOOTMAN_CONFIG_SMTP_HOST`.
- A string is itself. A bool is `true` or `false`. A number is written in decimal. A string-list is a JSON array of strings, such as `["Inbox","Sent"]`.
- Secrets are included, read from the keychain.
- A key the user did not set takes its `default`. With neither, the variable is not set; if the key is `required`, the plugin is not started and the journal says to run `footman plugin setup <id>`.
- Only the plugin's own keys are passed: never another plugin's, and never the rest of the config. The plugin's environment otherwise has only `PATH`, `LANG`, `LC_ALL`, `TZ`, `HOME` (its own data folder) and the `FOOTMAN_PLUGIN_*` and `FOOTMAN_VERSION` variables.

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

## Coming soon

- MCP servers: making a plain MCP server work with Footman, and how tool permissions are inferred
- Footman extensions: the handshake capability, confirmations, notifications, and background jobs
- Lifecycle: lazy start, idle shutdown, and crash restart
- Installing from a URL or a git address, and the sandbox
- Examples and the SDKs: `sdk/go`, and a Python helper later on
