# 0056. Plugin install and setup: one command, programs fetched and pinned, settings asked in the terminal

- Status: Accepted
- Date: 2026-11-30
- Implements: part of #131 (install and approval); builds on 0053 (the host), 0023 (the install receipt) and 0055 (the Signal plugin)

## Context
Until now a plugin was something a developer pointed `plugin_host.dev_dir` at. The Signal plugin showed what that costs a normal person: download signal-cli by hand, put it somewhere, link it with a QR code from a second terminal, build the plugin, edit two config files. The goal is that `footman plugin install signal` does all of it, and that the same shape works for the next plugin (an email plugin needs a server name and a password, not a QR code).

This is the first slice of #131. The bubblewrap sandbox, install from a URL or git address, and the permission mapping that would let an approved plugin skip the per-call confirmation are left for later; nothing below is shaped so that they cannot be added.

## Decision

### 1. The manifest grows three things
All are strict (an unknown key is an error with its line) and validated when the manifest is read.

**`[[requires]]`** is an external program the plugin needs.
```toml
[[requires]]
name = "signal-cli"                 # the file name; the plugin runs it by this name
description = "the program that talks to Signal"
check = { command = ["signal-cli", "--version"], version_regex = 'signal-cli (\d+\.\d+\.\d+)', min_version = "0.14.0" }

[[requires.install]]                # one per platform
os = "linux"
arch = "amd64"
url = "https://.../signal-cli-0.14.10-Linux-native.tar.gz"
sha256 = "db92..."                  # 64 lowercase hex digits
binary = "signal-cli"               # the program's path inside the archive
# format = "tar.gz" | "zip" | "binary"   (worked out from the URL when left out)
```
`check.command` must start with the requirement's name. `version_regex` needs one capture group; `min_version` needs `version_regex`. A source needs an https URL and a pinned hash; an archive needs `binary`, a relative path with no `..`.

**`[setup]`** is an interactive step the plugin owns: `command = [...]` and an optional one-sentence `description`. The first element follows the same rules as `[run].command`.

**`prompt`** on a `[config]` key is the question `footman plugin setup` asks. It falls back to `description`, then to the key.

### 2. Folders
Under `<data>/plugins/<id>/` (the host's state folder, ADR-0053):

| Path | What |
|---|---|
| `app/` | the installed plugin: `footman.toml`, its program, its other files |
| `deps/` | programs it requires, private (0700) |
| `data/` | its own data and its `HOME`; removal can keep it |
| `tools.json` | the tool cache (ADR-0053), filled at install |
| `install.json` | the install record (section 7) |

Required programs go only in `deps/`. Nothing is written to `~/.local/bin`, no system folder, no package manager, no `sudo`. The host puts `deps/` first on the plugin's `PATH`, and a bare program name in `[run].command` is looked up there first.

### 3. Requirements: use what is there, fetch what is not
For each requirement, in this order:
1. Look in `deps/`, then on the user's `PATH`. Run `check.command` (20 second limit) and read the version with `version_regex`. If it works and is new enough, use it. A program found on `PATH` is linked into `deps/` (a symlink), so the plugin finds it even when the daemon starts with a short `PATH` (a systemd user service usually has no `~/.local/bin`). Where links are not possible nothing is done and `PATH` is used.
2. Otherwise use the `[[requires.install]]` entry for this OS and architecture. With none, install stops and says to install it by hand.
3. Download it with a progress line, hashing as it comes. A mismatch with `sha256` throws the download away: nothing is installed, an existing working program is kept, and the error says so. Downloads follow redirects only to https, and are limited (1 GiB downloaded, 2 GiB unpacked).
4. Only the one wanted file is taken out of an archive, so no archive entry can choose where anything is written. An entry with an absolute path or a `..` part makes the whole archive refused, and so does a wanted entry that is a symlink, hard link or folder. Zip and tar.gz are supported.
5. Run the check on the result. A download that does not pass its own check is removed.

The install record notes for each program whether it was found (`path`) or downloaded, with its version, URL and hash.

### 4. Settings: one contract
`footman plugin setup` asks for every `[config]` key that is `required`, in the terminal. A key that already has a value (or a default) shows it in brackets; Enter keeps it. A secret is read without echo when stdin is a terminal and stored in the OS keychain through the existing `platform.Secrets`, under the name `plugin.<id>.<key>`; the config file holds only `keychain:plugin.<id>.<key>` (design §29). Anything else is written, with the comment-preserving editor, to `[plugins.<id>]` in `config.toml`. Optional keys are not asked; they can be set in the file.

**The contract with plugins.** When the host starts a plugin it adds one environment variable per `[config]` key of that plugin:
- Name: `FOOTMAN_CONFIG_` plus the key in capitals, every character that is not a letter or digit turned into `_` (`smtp.host` and `smtp-host` both give `FOOTMAN_CONFIG_SMTP_HOST`).
- Value: a string as it is; a bool is `true` or `false`; an int or float in decimal; a string-list as a JSON array of strings. A key with no value takes the manifest's default. A key with neither is left out, and if it is `required` the plugin does not load and the journal says to run `footman plugin setup <id>`.
- Secrets are read from the keychain and included.
- Only the plugin's own keys are passed, never another plugin's and never the rest of the config. A secret reference is accepted only when it names `plugin.<id>.…`; a hand-edited `keychain:claude` is refused, so a plugin can never be handed the AI provider's key.
- The same variables go to the `[setup]` command. The values are computed once, when the plugin is loaded, so changing a setting takes a restart of Footman, like every plugin change.

The host side is `host.Config.EnvFor`; the daemon fills it from the config file and the keychain.

*(ADR-0087: a secret nobody is asked for is one the plugin keeps itself, written with `footman/secrets.set` or handed over by the setup step through `FOOTMAN_SETUP_SECRETS`.)*

### 5. The setup step
`[setup].command` runs in the user's terminal with stdin, stdout and stderr attached, in the plugin's folder, with the environment the host would give the plugin (`host.Environment`: `HOME` is the plugin's data folder, `FOOTMAN_PLUGIN_*`, `FOOTMAN_CONFIG_*`, and `deps/` first on `PATH`). Exit 0 is done. Any other exit stops the install with the exit code and "then run `footman plugin setup <id>`". The step should be safe to run again: setup is re-run on purpose (to link again, to change a password).

The Signal plugin's step is `signal-plugin setup`: if signal-cli has no linked account it runs `signal-cli link -n Footman`, reads the `sgnl://` address it prints, draws it as a QR code in the terminal (`github.com/skip2/go-qrcode`, MIT, pure Go, in `go.mod`), says where to scan it on the phone, and waits (5 minutes). It then asks the phone for the contacts (`sendSyncRequest`, `receive` for a few seconds with the output thrown away, `listContacts`) and says "Linked as +1********23" with all but the first and last digits hidden. The address is never printed as text, because it is a one-time key to the account. If the account is already linked it says so and asks before linking again; a failed re-link puts the old link back.

signal-cli's data folder is now `signal-cli/` inside the plugin's data folder, so removing the plugin can remove the account's keys too. An account that an earlier version of the plugin left in `~/.local/share/signal-cli` is still found and used until the plugin has its own.

### 6. The commands
`footman plugin list | install <id|path> | setup <id> | enable <id> | disable <id> | remove <id>`.

- **install** resolves `<id>` to a first-party plugin: a `plugins/<id>/footman.toml` found in `$FOOTMAN_PLUGINS_DIR`, or in a `plugins/` folder next to the program or above it, or in or above the current folder (so it works from a source checkout and from `bin/`). A name with a slash or a dot is a path to a plugin folder. It then: checks the platform and the `footman` range; prints, in plain words, what the plugin is, which internet hosts and folders it asks for, which programs it will fetch, what it will ask, and each tool with what its level means; asks `[y/N]`; puts the plugin in place; handles requirements; asks the settings; runs the setup step; starts the plugin once to cache its tool list (ADR-0053 section 4); writes the receipt; sets `plugins.<id>.enabled = true`; and says to restart Footman (`systemctl --user restart footman` on Linux; the commands do not restart the service themselves). `--yes` approves without asking, for scripts, and is recorded as such. With no terminal and no `--yes`, nothing is installed. Installing over an installed plugin is an update: settings are offered back, the receipt is refreshed.
- **setup** repeats the requirement check, the questions and the setup step for an installed plugin.
- **enable / disable** set `plugins.<id>.enabled`. Enable refuses a plugin whose setup did not finish, whose required settings are missing or whose files changed.
- **remove** switches it off, deletes `app/`, `deps/`, the tool cache and the record, deletes its secrets from the keychain, takes its entries out of the receipt and asks whether to keep `data/` (`--keep-data`, `--delete-data` answer for scripts). Its non-secret settings stay in `config.toml`; they are harmless and make a later install easier.

### 7. Approval, the record and the receipt
The terminal `y/N` of the person running the command is the approval for now. It is kept in `install.json`: when, how (`terminal prompt` or `--yes flag`) and the exact plain-words text that was shown, plus the SHA-256 of `footman.toml` and of the plugin's program, what was fetched, and the keychain names of its secrets. The host's `Verify` hook (the daemon passes it) refuses an installed plugin that has no record, whose setup did not finish, or whose manifest or program no longer matches what was approved, with a message that says to install it again. The tool list cache continues to cover a rebuilt program (ADR-0053); the record covers a changed one.

The install receipt (ADR-0023) gets a new kind, `plugin` (the id, with a `note` holding the approval in one line, never acted on), the plugins folder as a `tree` (already recorded by the daemon), and a `secret` entry per keychain name. `footman uninstall` therefore finds and removes plugins and their secrets with everything else. Entries are written as soon as something exists to be removed, not only at the end.

### 8. Loading
`host.Config.Installed` lists the ids to load from `<data>/plugins/<id>/app`; the daemon passes the plugins whose `plugins.<id>.enabled` is true. `plugin_host.dev_dir` and `dev_enabled` stay for developers and are loaded first; if an id is in both, the development folder wins. The dev gate (ADR-0053 section 7) is not removed; installed plugins are the normal route and the dev gate is the developer's one.

Approval does not yet lower anything at run time: the host still never gives a plugin tool a level below Act and still always confirms (ADR-0053 section 6). Letting an approved plugin's declared levels count, and the user's overrides, is the permission mapping of #132. Until then approval only decides whether a plugin loads at all.

### 9. Programs that need building
A first-party plugin in a source checkout has Go source and no `bin/` program. Install copies the plugin folder (without `.go` files, tests and `testdata`, never following a link) and, when the folder has Go source and a `go.mod` above it, runs `go build -o app/<command[0]>` from the module root. With no Go it uses a program already in the folder and says so; with neither it says to install Go from go.dev/dl or to use a release that has the plugin built. A plugin with no Go source must ship its program.

**For released binaries (not built):** a release should carry each first-party plugin already built, in a `plugins/<id>/` folder next to the `footman` program (the folders `install` already searches), or fetch it as a `[[requires]]`-style pinned download listed in a small index. Either way the install flow above does not change: it copies a folder that has a program in it. Install from a URL or a git address will fetch such a folder and then run the same steps; the hash pinning of requirements already handles the part that needs it.

## Consequences
- A non-technical user types `footman plugin install signal`, answers yes, scans a QR code and restarts Footman. signal-cli is downloaded only when the one they have is missing or too old, and it lives in the plugin's folder, so removing the plugin removes it.
- The email plugin and every later one get settings, secrets and the environment contract for free; they need only list their `[config]` keys.
- The pinned hash makes a plugin update of a requirement a manifest change that is reviewed, not something fetched silently. The cost is that signal-cli, which Signal expires after about three months, needs the manifest bumped regularly; a later `footman plugin check-updates` could compare pins with the latest release.
- Linux amd64 gets a download of signal-cli (the native build); other platforms use a signal-cli the user already has, or are told so. Windows has no setup path yet and the plugin does not support it.
- Secrets reach plugins as environment variables, which a process on the same account can read from `/proc`. This is the same trust as the plugin's own files until the sandbox exists; the daemon's own environment is still never passed on.
- The commands do not restart the daemon. If the plugin is already running, it keeps running with its old files until Footman restarts.
- `plugins/signal/footman.toml` is version 0.2.0: no `--signal-cli` or `--account` flags are needed any more (they still work), and it no longer asks for a read or write folder outside its own.
- Tests use a local TLS server, a fake keychain, a fake signal-cli script and the test binary as the plugin's program. They download nothing, and never touch the desktop, the keychain or the user's folders.
- Left for later: the sandbox (`permissions.sandbox` is still not enforced), install from URL or git, an approval that changes how tools are confirmed, update checks, `footman plugin info`, and removing a plugin while it runs without a restart.
