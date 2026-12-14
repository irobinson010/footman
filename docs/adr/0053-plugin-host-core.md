# 0053. Plugin host core: manifest, stdio MCP, lazy start, gated dev plugins

- Status: Accepted
- Date: 2026-11-28
- Implements: 0005 (plugins speak MCP over stdio) and design §26; part of #19, issue #130

## Context
Design §26 describes plugins as MCP servers over stdio that may also announce Footman extensions, described by a `footman.toml` manifest, started lazily and stopped when idle. The `Tool` interface and the permission gate (ADR-0038) already exist, but nothing could load an external tool. Install, approval and the sandbox are separate work (#131), and the permission mapping and the `footman/*` extensions are another (#132). This ADR records what the host core does now, and how it is held back until approval exists.

## Decision

### 1. Packages
- `internal/plugins/manifest`: strict `footman.toml` parser and validator.
- `internal/plugins/host`: launching, the MCP client, caching, lifecycle, and the adapter that makes a plugin tool a `plugins.Tool`.
- `internal/plugins/testplugin`: a tiny MCP server over stdio used as the test fixture. A test binary becomes the plugin when started with `--testplugin`, so tests need no build step and no network, and never touch the desktop.

### 2. The manifest
Sections `[plugin]`, `[run]`, `[permissions]`, `[config]`, `[[tools]]` as in design §26. Parsing is strict: an unknown key, a bad duration, an invalid permission level (`read`, `act`, `destructive`, `outward`) and similar errors name the file line (`footman.toml:12: ...`). Validation covers the id (lowercase letters, digits, hyphens), required fields, a relative `[run].command` that must stay inside the plugin folder, `platforms`, `sandbox`, host entries, config types and defaults (a secret has no default), unique tool names, and the `footman` core-version range (`>=0.1`, `>=0.2, <1.0`; a development build matches every range). `[run].idle_timeout` defaults to 5 minutes. The `[permissions]` table is parsed and kept but not enforced here: enforcement is #131.

### 3. The MCP client
JSON-RPC 2.0, one message per line on the plugin's stdin and stdout. The host sends `initialize` with `protocolVersion` 2025-06-18 (it accepts 2025-03-26 and 2024-11-05 in the answer), then `notifications/initialized`. In the same request it sends `capabilities.experimental.footman = {version: 1, extensions: [...]}` (the list is filled as ADR-0058 says); the plugin's own `experimental.footman.version` in the answer tells the host whether it is a Footman plugin (recorded in the status, 0 for a plain MCP server). `tools/list` follows the cursor. A `tools/call` carries a progress token; `notifications/progress` reaches an optional hook, and when the caller's context ends or the call times out the host sends `notifications/cancelled`. Requests from the plugin: `ping` is answered; the `footman/*` methods are answered as ADR-0058 says, and anything the core does not offer gets `-32601`, which is how a plugin written for the extensions degrades. A message over 8 MiB, or stdout garbage that is not JSON, never stops the host (garbage lines are skipped; the oversize one ends the connection).

### 4. Tool list cache
The tool list and handshake result are cached in `<data>/plugins/<id>/tools.json`, valid for one plugin id, version and a key (the SHA-256 of the manifest text plus the size and modification time of the plugin's program when `command[0]` is a path). Loading a plugin with a valid cache starts no process, so routing never starts a plugin only to see its tools. With no valid cache (the first load, a changed manifest or a rebuilt dev plugin), `Load` starts the plugin once, lists its tools, writes the cache and stops it. When install exists (#131) it fills the same cache at install time.

### 5. Lifecycle
- **Lazy start** on the first tool call. *(ADR-0075 adds `[run] background`: an approved plugin that asks for it starts at load and is never stopped for being idle.)* Concurrent calls share one process; starting and stopping are serialized, so a restart never overlaps the process it replaces.
- **Idle stop** after `idle_timeout` with no call in flight. A call that outlasts the timeout is never stopped under itself.
- **Stop sequence:** close stdin (MCP's stdio shutdown), then SIGTERM to the plugin's process group, then SIGKILL, with a grace between steps (3 s). The plugin runs in its own process group so a package runner's child (`uvx`, `npx`) goes with it. On Windows it is killed.
- **Crash handling.** An exit the host did not ask for, a failed handshake or a program that cannot start counts as a crash. The next call fails at once with "the plugin crashed and is waiting before it restarts (try again in Ns)" until the backoff has passed (1 s, doubling, up to 1 minute); it does not block the voice pipeline. A successful call resets the count, as does a crash after the process had run for over a minute. After 3 consecutive crashes the plugin is switched off for the rest of the run: calls fail with a clear message and the user gets a notification ("The X plugin kept crashing, so I switched it off."). `Host.Reenable` switches it back on (the CLI is #131).
- **Timeouts:** 15 s for the handshake and the tool list, 60 s for a call. A timed-out call is cancelled with `notifications/cancelled`; it is not a crash and the plugin keeps running.
- **Stderr** is read line by line into the journal as `plugin <id>: <line>`, lines cut at 4 KiB.
- **Environment and folders.** The plugin gets its own environment: only `PATH`, `LANG`, `LC_ALL` and `TZ` (and the few variables Windows needs) are inherited, so API keys and tokens in the daemon's environment never reach it (design §29). `HOME` is its data folder; `FOOTMAN_PLUGIN_ID`, `FOOTMAN_PLUGIN_DIR`, `FOOTMAN_PLUGIN_DATA` and `FOOTMAN_VERSION` are set. The working directory is the plugin's folder. The data folder is `<data>/plugins/<id>/data` (private, 0700), kept separate from the cache so removal can keep it. `Config.ExtraEnv` is where #131 will inject the plugin's own config and secrets.

### 6. The tools the AI sees
- Name: `<plugin id>__<tool>` (at most 64 characters), so plugin tools never collide with built-ins or each other. A tool whose name does not fit is skipped and logged.
- Description: the plugin's text cut at 1000 characters, with "(from the <name> plugin)". Schema: the tool's `inputSchema`. Phrases from `[[tools]]` are carried in the spec (registering them with the router is #132).
*(ADR-0058 amends this: an approved plugin runs at its declared levels and the full mapping order exists. What follows is how it works for a plugin nobody approved.)*
- **Permission.** The level declared in `[[tools]]` is used, but never below **Act**; an undeclared tool is Act. MCP annotations (`readOnlyHint` and the others) are not used yet. The full mapping order (manifest, the user's override, annotations, else Act) is #132. Until #131, nothing vouches for a plugin's own claim of "read".
- **Always confirm.** `plugins.ToolSpec` gains `AlwaysConfirm`. The gate treats a policy of `auto` as `confirm` for such a tool ("this tool comes from a plugin that has not been approved yet"); `deny` still denies, and a destructive tool is still click-only. Every plugin tool carries it until #131 introduces approval.
- **Untrusted.** Every result, error results and Go errors included, is marked `Untrusted` (ADR-0015), so once a plugin has answered, every later action in that task other than a read asks again. Text parts are joined; images and other parts are replaced by a short note; `structuredContent` is kept as `Data`; output is cut at 64 KiB.

### 7. Gated until install and approval exist
*(Install now exists: ADR-0056 adds installed plugins beside this gate. The dev gate stays for developers.)*

Two config keys, both restart-only, security-sensitive and never voice-settable:
- `plugin_host.dev_dir`: a folder with one subfolder per plugin (`<dir>/<id>/footman.toml`; the folder name must equal the id).
- `plugin_host.dev_enabled`: the ids to load from it.

Nothing else loads: a plugin that is in the folder but not listed is never read, and with no `dev_dir` the host does nothing. (The table is named `plugin_host`, not `plugins`, because `[plugins.<id>]` already holds each plugin's own settings.) A plugin that fails to load (bad manifest, crash on start, wrong platform, a `footman` range the core does not satisfy) is skipped with a journal line and does not stop the daemon or the other plugins. The daemon loads the host before the pipeline and closes it after.

### 8. How the extension surface would carry the Teams plugin (designed, not built)
The owner wants a Teams plugin later. The shape this host leaves for it:
- **One namespace, announced both ways.** Extensions are JSON-RPC methods under `footman/`. The plugin announces `experimental.footman.version`; the core's `initialize` already carries `extensions: []`, which will list the methods this core offers, so a plugin calls only what is listed and degrades otherwise (it already gets `-32601` today).
- **Desktop app or Brave web/PWA?** The plugin asks the core: a read-only `footman/desktop.windows` (app ids, window titles and whether a window is a browser app window), gated by the manifest's `desktop` permission approved at install. The plugin decides which route to take from the answer.
- **Acting on the screen.** The plugin never gets the accessibility bus (design §34). The core offers mediated requests such as `footman/a11y.read`, `footman/a11y.find` and `footman/a11y.click` over the base accessibility layer (ADR-0046), only with `desktop` approved; the core does the work, applies the confirmation and untrusted-content rules (typing into a chat and pressing Send is outward) and logs it in the action log. Results are untrusted.
- **Microsoft Graph with device-code sign-in.** The plugin makes the HTTP calls itself, with `network = ["graph.microsoft.com", "login.microsoftonline.com"]`. The sign-in prompt (URL and code) is shown or spoken with `footman/notify`; consent steps use `footman/confirm`. Tokens are `type = "secret"` config keys in the OS keychain, with a core-mediated `footman/secrets.set` that can write only the plugin's own keys, so a sandboxed plugin needs no keychain access and never sees another secret.
- **Notifications** (new message while idle) use `footman/notify`, and `footman/events.subscribe` with the `events` permission.
None of these methods exist yet; #132 builds `confirm`, `notify`, `job` and `events`, and the desktop and secrets methods get their own decisions when the Teams plugin is designed.
*(ADR-0087 builds the notifications and Graph routes, with `footman/notifications.list`, `footman/open_url` and `footman/secrets.set`; the desktop and accessibility methods are still to come.)*

## Consequences
- A plugin author can write an MCP server in any language, point `dev_dir` at it, and talk to it by voice, with a click before every call.
- Plain MCP servers work unchanged; Footman plugins differ only in what the handshake announces.
- Nothing is sandboxed yet: a dev plugin runs with the user's rights, minus the environment. *(ADR-0080 adds the bubblewrap sandbox on Linux, for development and installed plugins alike.)* That is why the load is limited to a folder the user names, and why #131 (sandbox, approval click, receipt entries) must replace the dev gate rather than extend it.
- Rebuilt dev plugins are re-listed automatically (program size and time are part of the cache key); a plugin that changes its tools at run time is not noticed until then (`tools/list_changed` is logged only).
- Tests start child processes (the test binary itself) but never the desktop, audio, network or a real API.
