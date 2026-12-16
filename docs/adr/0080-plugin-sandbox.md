# 0080. The plugin sandbox: bubblewrap on Linux, from the manifest's permissions

- Status: Proposed
- Date: 2026-12-13
- Implements: the sandbox part of #131 and design §29 ("Plugins and workers"); builds on 0053 (the host), 0056 (install and approval), 0058 (permissions) and 0075 (background plugins)
- Related: 0055, 0057

## Context
A plugin runs with the owner's full rights (0053, Consequences). The host already keeps the daemon's environment from it, so an API key in Footman's environment never reaches a plugin, but the plugin can read every file the owner can (`~/.ssh`, the browser's profile, the other plugins' data and Footman's own database), connect anywhere, and see and signal the owner's other processes. Its manifest says what it needs (`[permissions] network` and `filesystem`), the owner approves that at install (0056), and nothing holds the plugin to it.

Design §29 says a Linux plugin runs in bubblewrap, with file access limited to the manifest's paths plus the plugin's data folder and the network on or off. The manifest already has `sandbox = "auto" | "always" | "never"`; it was parsed and ignored.

Bubblewrap (`bwrap`) is small, packaged by every distribution, used by Flatpak, and runs without root through unprivileged user namespaces. Some systems switch those off: Ubuntu 23.10 and later let only programs with an AppArmor profile make them (`kernel.apparmor_restrict_unprivileged_userns = 1`), older Debian kernels had `kernel.unprivileged_userns_clone`, and `user.max_user_namespaces` can be 0. There, bwrap fails and the reason is not obvious from its error.

## Decision

### 1. Settings
Two config keys, both restart-only and security-sensitive (design §29: loosening needs a physical click; voice never changes them, as for every `plugin_host.*` key):
- `plugin_host.sandbox`: `auto` (default), `always` or `never`.
  - `auto`: a plugin runs in the sandbox when bubblewrap works; when it does not, plugins run without it and the journal says so once, with the reason and the fix.
  - `always`: a plugin that cannot be sandboxed does not start.
  - `never`: no sandbox.
- `plugin_host.unsandboxed`: ids of plugins the owner lets run outside the sandbox. This is the per-plugin override. Like any sensitive key it changes in `config.toml`, over the socket or on the settings page, which asks for an extra confirming click.

The keys are under `plugin_host`, not `plugins`, because `[plugins.<id>]` holds each plugin's own settings and `plugins.*` is free-form there (a plugin called `sandbox` would collide). This is the same reason 0053 named the table `plugin_host`.

The manifest's own `sandbox` key:
- `auto` follows `plugin_host.sandbox`.
- `always`: the plugin must not run unsandboxed. With bubblewrap not working it does not start, even under `auto`.
- `never`: the plugin asks to run outside the sandbox. It loads only when the owner lists it in `plugin_host.unsandboxed`; otherwise the journal says how to allow it. Install approval alone does not grant it.

In order: `plugin_host.sandbox = never` wins, then the owner's list, then a manifest's `never` (refused), then a working bubblewrap (sandboxed), then `always` from either side (refused), else unsandboxed with the one warning. The decision is made when the plugin loads; a refused plugin is skipped like any plugin that fails to load (0053 section 7), so its tools never reach the AI.

### 2. Package
`internal/plugins/sandbox`:
- `Args(Spec) (Plan, error)`: bwrap's arguments from the manifest's permissions and the plugin's folders. Pure apart from reading the file system (which links lead where, what exists), which a `Root` field moves under a test folder.
- `Prober`: finds `bwrap`, reads its version, starts a test sandbox (the same namespaces a plugin gets, the system read-only, `true`), and on failure reads `/proc/sys` to name the cause and the fix.
- `Policy`: the settings above, the probe (once per process; a probe cut short by a cancelled context is not kept), `Decide` (per plugin, at load), `Check` (the manifest's paths, at load) and `Command` (the full command line, at each start). A nil policy runs everything as before; tests and other platforms use that.

The host takes a `Sandbox *sandbox.Policy`. The daemon, `footman plugin` and the settings page's plugin manager build it from the config. The install flow uses the same policy for the plugin's setup step and its first start, so the QR-code link of the Signal plugin and the email plugin's sign-in test run where the plugin will.

### 3. What a sandboxed plugin gets
Every path appears at the same place inside as outside, so `HOME`, `FOOTMAN_PLUGIN_DIR` and `FOOTMAN_PLUGIN_DATA` (0053) are unchanged.

| What | How |
|---|---|
| Namespaces | `--unshare-all` (user, IPC, PID, network, UTS, cgroup); `--share-net` only when `network` is not empty |
| Lifetime | `--die-with-parent`, `--new-session` (no terminal injection with `TIOCSTI`), `--cap-drop ALL` |
| Host name | `footman-plugin`, never the real one |
| System | `/usr`, and `/bin`, `/sbin`, `/lib*` as the links they are on a merged-`/usr` system (bound when they are folders); `/nix/store` where it exists; a new `/proc` and a minimal `/dev`; a private `/tmp` |
| `/etc` | only `resolv.conf`, `hosts`, `host.conf`, `nsswitch.conf`, `gai.conf`, `services`, `protocols`, `ssl`, `pki`, `ca-certificates*`, `crypto-policies`, `ld.so.*`, `localtime`, `timezone`, `alternatives` and `java*` (for a Java runtime reached through `/etc/alternatives`). A link is made as the same link. A target under `/run` (systemd-resolved's or NetworkManager's `resolv.conf`) is shown only to a plugin with the network: its folder, read-only, so a change of network is seen, unless the folder holds a socket (systemd-resolved's `io.systemd.Resolve`, which would look names up, and so carry data out, even for a plugin without the network), in which case only the file. `/etc/passwd` and `/etc/group` are two generated files holding only the owner and `nobody` (written once to `<data>/plugins/.sandbox/`, a name no plugin id can have, inside the folder the install receipt already records), so a program that looks up the current user works (the Claude sessions plugin finds the owner's home that way) and the computer's other accounts are not shown |
| The manifest's folders | `read` with `--ro-bind-try`, `write` with `--bind-try`, outer folders first so an inner one with another mode lands on top |
| Footman's own folders | data, config and cache are hidden behind an empty folder where a granted folder holds them (a plugin that may read `~/.local` does not see Footman's database or another plugin's data) |
| The plugin | its folder read-only (and the working folder); `deps/` read-only; its data folder read-write; then the root is made read-only (`--remount-ro /`) |
| Programs elsewhere | a link in `deps/` to a program the owner had installed (0056 section 3), or a `[run].command` found on `PATH` outside the system folders: each link on the way to it, made as the same link (so `deps/signal-cli` leads to `~/.local/bin/signal-cli` and on to where it was unpacked), the program's own file, and the `lib` folder beside its `bin` folder (a Java program such as a hand-installed signal-cli), read-only. Only a regular file, never a folder, and nothing that holds the home folder or is in Footman's own folders. Not its whole install folder: a program in `~/.local/bin` would bring `~/.local`, and the `lib` beside `~/bin` or `~/.local/bin` is not shown |
| Environment | not on the command line: the host's environment (0053 section 5, with the plugin's own settings and secrets, 0056 section 4) reaches bwrap as its environment and the plugin as its own, so no secret is ever in an argument list another process can read. `FOOTMAN_SANDBOX=bwrap` is added so a plugin can explain what is out of reach |
| D-Bus, keychain, display | nothing: no session bus socket, no `XDG_RUNTIME_DIR`, no Wayland or X11 socket. `desktop` and `events` (design §26, 0058) are core-mediated `footman/*` requests over the plugin's own stdio, so they need nothing in the sandbox; secrets are injected at start (0056). A plugin that truly needs a socket names its path in `filesystem` and the owner approves it |

### 4. Paths in a manifest
`[permissions.filesystem]` entries are checked when the manifest is read (an error names the line) and again when the arguments are made:
- `~/...` (the owner's home folder, from the daemon's `HOME`; the plugin's own `HOME` is its data folder) or an absolute path. `~user`, a relative path, a `.` or `..` part, a control character, `~` or `/` themselves, and anything under `/proc`, `/sys` or `/dev` are refused.
- When the arguments are made, links are followed (as the kernel would, at most 40). A path that leads to the home folder or above it, or into Footman's own data, config or cache folder, is refused, so a link cannot reach what a plain path may not. So is a path that goes through a link inside a folder the plugin may write to (a `write` folder or its data folder): the plugin could have put the link there to point the next start's grant anywhere. A plugin with a refused path does not load.
- **The approval says when a grant amounts to no sandbox.** Some paths pass these checks but give a plugin what the sandbox is there to keep from it: `/` and a whole home folder written as an absolute path (`/home/<name>`, `/var/home/<name>`, `/root`, or a folder holding them), `~/.ssh`, `~/.gnupg`, the keyring folders (`~/.local/share/keyrings`, `~/.local/share/kwalletd`, `~/.password-store`) and anything in them or holding them (`~/.local`), `/run/user/<uid>` and anything in it (the D-Bus session bus, the keyring and ssh-agent sockets, through which a program runs commands or signs outside the sandbox), `/tmp`, and the display and ssh-agent sockets under it. A **write** grant is also risky for the files the owner's session runs, and anything in them or holding them (`~/.config`): `~/.config/autostart`, `~/.config/systemd`, `~/.config/environment.d`, `~/.local/bin`, `~/bin`, the shell's start-up files (`~/.profile`, `~/.bashrc`, `~/.zshrc` and the like, `~/.config/fish`) and `~/.xprofile`: a plugin that writes one runs code outside the sandbox at the next login or shell. The install summary (`install.Describe`, shown by `footman plugin install` and the settings page and kept in the receipt) then adds a "Be careful" line naming each such grant and what it holds, and says to approve only a plugin trusted as much as a program the owner runs. It goes by the path alone; a link to such a place is caught when the arguments are made, as above, only for the home folder and Footman's own folders. The other entries are still granted when approved: a plugin with a real need (a socket it names) keeps working, and the owner decides knowing what it means.
- A path that does not exist is left out, with a journal line; nothing is created on the owner's disk for it.
- A link is shown at both its own path and its target, so a program that follows it finds the same folder.

### 5. Telling the owner
- **`footman plugin list`** ends with a sandbox line: on (with bubblewrap's version), off because of `never`, off because it does not work (with the reason and the fix), or needed but not working under `always` (no plugin starts). An installed plugin in `plugin_host.unsandboxed` says it runs with the owner's full rights. There is no separate `footman doctor` yet; this is where it goes.
- **The journal** says once per run why plugins run without the sandbox, and for each plugin that runs outside it, why.
- **Fixes** are written out:
  - bwrap missing: the package command for Debian/Ubuntu, Fedora, Arch and openSUSE.
  - Ubuntu's AppArmor restriction: where Ubuntu's own profile for bwrap is present (`/etc/apparmor.d/bwrap-userns-restrict`, shipped with 24.10 and later), the `apparmor_parser -r` that loads it. Otherwise an AppArmor profile for bwrap that allows `userns`, as a `sudo tee /etc/apparmor.d/footman-bwrap` and `apparmor_parser -r` to paste. The profile and its file are named `footman-bwrap`, not `bwrap`: Ubuntu's profile is named `bwrap`, and loading another profile of that name would replace it.
  - `kernel.unprivileged_userns_clone = 0` or `user.max_user_namespaces = 0`: a `sysctl.d` line and `sysctl --system`.
  - Anything else: bwrap's own first line of error.

### 6. Stopping
The host still closes stdin, then sends SIGTERM and SIGKILL to the process group (0053 section 5); bwrap is the group leader. The plugin itself is in a new session and its own PID namespace: when bwrap ends, `--die-with-parent` and the end of the namespace's first process end everything inside. A plugin therefore gets stdin's close as its signal to stop, and not a SIGTERM of its own, which is what MCP's stdio shutdown is anyway.

### 7. The first-party plugins
- **Email** (`network = ["any"]`, no folders): unchanged; it gets the network and the TLS certificates.
- **Signal**: signal-cli runs inside the same sandbox, from `deps/`, or the owner's own install shown read-only (a distribution's under `/usr`, with its Java runtime through `/etc/alternatives` and `/etc/java*`; a hand-installed one through its file and `lib` folder). An account an older version left in `~/.local/share/signal-cli` (0056 section 5) is out of sight; the plugin then finds no account, and `footman plugin setup signal` links again into its own folder. The manifest's comments say so; nothing is granted for the old folder.
- **Claude sessions** (`read = ["~/.claude/sessions", "~/.claude/projects"]`, no network): it reads the session list and transcripts as before. Its manifest names only those two folders, not `~/.claude`, so the sandbox keeps Claude Code's login (`.credentials.json`), history and settings out of its sight. The `*.key` files beside the session list stay readable (a folder cannot be shown without files that appear in it later); the messaging socket they are for is under `/run/user/<uid>`, which is not shown, and the plugin's own network namespace keeps abstract sockets out of reach. Two things change, and the plugin is 0.2.0:
  - It cannot see Claude Code's processes in its own PID namespace, so `kill(pid, 0)` would call every session ended. With `FOOTMAN_SANDBOX` set it skips that check and leaves out a session whose file and recorded times are all over 24 hours old instead; a session left behind by a crash shows for up to a day, and one waiting longer than a day is missed.
  - Summaries run the owner's `claude -p`, which needs the network and writes Claude Code's folder. In the sandbox `summarize` says so and how to allow it (`plugin_host.unsandboxed`), and the plugin does not try. Widening the manifest for an opt-in feature would give every owner a networked plugin with write access to `~/.claude`.

### 8. Not done here
- **Per-host network filtering.** `network` is all or nothing: any entry shares the network namespace. Holding a plugin to its listed hosts is planned through a local proxy the sandbox points the plugin at (design §29); the install prompt still lists the hosts, which is what the owner approved.
- No seccomp filter, no resource limits (memory, CPU, process count).
- macOS and Windows have no sandbox; `auto` runs plugins there as before and `always` refuses them.
- A plugin's `uvx`/`npx` command on `PATH` gets its program's file but not its caches (`~/.cache/uv`, `~/.npm`); such a plugin has to name them in `filesystem` or be listed in `plugin_host.unsandboxed`.
- The claude-sessions plugin cannot check processes in the sandbox; a core-mediated "is this process alive" request would restore it.

## Consequences
- An approved plugin is held to what the owner approved: a compromised email plugin cannot read `~/.ssh`, the browser's profile or Footman's database, and the Claude sessions plugin can read Claude Code's session list and transcripts and cannot send them anywhere.
- On a computer without a working bubblewrap nothing breaks under the default `auto`; the owner learns why and how to fix it from `footman plugin list` and the journal. `always` is there for an owner who would rather lose a plugin than run it unsandboxed.
- A plugin author must list every folder outside the plugin's own, including caches of package runners. Missing ones show as a journal line, not as a mystery.
- Changing a first-party manifest (here only comments for email and signal, and the version of claude-sessions) changes its hash, so an installed copy must be installed again before it loads (0056 section 7).
- Tests: the arguments for each first-party manifest and the edge cases (`~`, links, missing paths, `..`, folders above home, links into Footman's folder) run against a fake root; the probe and the decision table use a fake `bwrap` and fake `/proc/sys`. A real run (file access, `/etc/shadow`, the host name, the network, the PID namespace) and an MCP round trip through bwrap run where bubblewrap works and are skipped elsewhere, so `go test ./...` never needs it.
