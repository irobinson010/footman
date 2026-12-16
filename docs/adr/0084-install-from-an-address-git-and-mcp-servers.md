# 0084. Installing plugins from an address or git, and running existing MCP servers

- Status: Accepted
- Date: 2026-12-13
- Implements: #205 (part of #19: an existing MCP server works end to end); design §26 ("Lifecycle": install from a release archive URL with its sha256, a git URL, or a package-runner command for an existing MCP server)
- Builds on: 0053 (the host), 0056 (install, approval, the record), 0058 (permissions), 0080 (the sandbox), 0081 (per-plugin overrides)
- Related: 0023 (the install receipt)

## Context
`footman plugin install` takes the name of a plugin that comes with Footman, or a folder (0056). Design §26 also promises three other sources, and #19's exit is that an existing MCP server works end to end:

- a release archive at an address, for a plugin someone publishes;
- a git repository, for a plugin that lives in one;
- the thousands of MCP servers published for `npx` (npm) and `uvx` (PyPI), such as `@modelcontextprotocol/server-filesystem`, which have no `footman.toml`.

Each fetches code from the internet that the owner has not seen, so each has to make sure that what runs is exactly what the owner approved, and that fetching it cannot write outside the plugin's folder or run anything. Package runners add two more problems. `npx` and `uvx` resolve and download the package at every start, from the owner's caches (`~/.npm`, `~/.cache/uv`) and with the network, which the sandbox (0080) does not give a plugin that did not ask for the network, and which means the code can change after approval. And a plain MCP server has no manifest: its tools and their levels come only from the server, whose annotations are claims.

## Decision

### 1. What `install` takes
```sh
footman plugin install signal                                     # a plugin that comes with Footman (0056)
footman plugin install ./my-plugin                                # a folder (0056)
footman plugin install 'https://example.com/notes-1.0.tar.gz#sha256=<64 hex>'
footman plugin install https://example.com/notes-1.0.zip --sha256 <64 hex>
footman plugin install git+https://example.com/kate/notes.git@<commit>
footman plugin install https://example.com/kate/notes.git --commit <commit> [--submodules]
footman plugin install mcp:npx:@modelcontextprotocol/server-filesystem -- ~/Documents
footman plugin install mcp:uvx:mcp-server-time==2026.12.5
```
An argument starting `mcp:` is an MCP server; `git+...`, or an address whose path ends in `.git`, is a repository; any other `https://` address is an archive. Everything else is a name or a folder as before. Flags may come before or after the argument; everything after `--` is the MCP server's own arguments. The settings page (0072) still installs only the plugins that come with Footman: an address, a repository or a server is typed by the owner in a terminal.

Whatever the source, the rest is the flow of 0056: the plain-words summary with the y/N (now starting with where the plugin comes from), putting it in `app/`, its `[[requires]]`, its settings and setup step, the first start in the sandbox to fill the tool cache, the record, the receipt and switching it on. `--yes` approves without asking, as before, and is recorded as such.

### 2. An archive at an address
- **A hash is required.** `#sha256=<hex>` after the address or `--sha256 <hex>`; with neither, nothing is downloaded. When both are given they must agree. The hash pins the file the owner meant: a release that is replaced later, or a server that serves something else, is refused (`ErrChecksum`, saying which hash came), and nothing is kept.
- **The address** must be https, and redirects are followed only to https (0056's fetcher). An address with a user name or password is refused, because the record keeps the address. The format comes from the ending: `.tar.gz`, `.tgz` or `.zip`.
- **Limits:** 256 MiB downloaded, 1 GiB unpacked in all, 20,000 entries.
- **Unpacking is all or nothing**, into a private working folder inside the plugins folder (`<data>/plugins/.fetch-*`, under the tree the receipt records), which is removed afterwards. The whole archive is refused when any entry:
  - has an absolute path, a `..` part, a backslash, a drive name or a NUL;
  - is a symbolic link that leads out of the archive's folder (an absolute target, or one that climbs above the top), or a hard link to outside it;
  - is a character or block device, a pipe, or any other special entry (a pax global header, which `git archive` writes, is skipped);
  - appears twice;
  - would take the total past the limit. Sizes in headers are not believed: what is written is counted as it is written, so a zip bomb stops at the limit.
- **No link is ever created.** A link that stays inside is left out and counted, as copying a folder already does (0056 section 9); so no later entry can be written through one. Folders are 0700; files are 0600, or 0700 when marked executable; no other mode bit (setuid included) is kept.
- `footman.toml` must be at the top, or in the archive's one top folder (the usual `notes-1.0/` shape).

### 3. A git repository at a commit
- **Only a full commit id** (40 hex digits, or 64 for a SHA-256 repository), given after `@` or `#` or with `--commit`. A branch, a tag or a short id is refused, and the error names `git ls-remote` to find the id: a branch can be moved to other code after the owner said yes. The commit is shown in the approval and kept in the record.
- **How git runs:** `git init` (with `--object-format=sha256` when the commit id is 64 hex digits, since a SHA-1 repository cannot fetch a SHA-256 commit), then `git fetch --depth 1 --no-tags --no-recurse-submodules <address> <commit>`, then `checkout --detach FETCH_HEAD`, and `rev-parse HEAD` must be the commit. Each git command may take up to 10 minutes. Every call has `core.hooksPath=/dev/null`, `core.fsmonitor=false`, `core.symlinks=false` (a link is checked out as a small text file), `protocol.allow=never` with only `https` allowed (`file` only in tests, through an unexported field), submodule recursion off and `transfer.fsckObjects=true`. Its environment sets `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_NOSYSTEM=1`, so the owner's aliases, filters (no LFS smudge runs), credential helpers, rewritten addresses and hooks are not used, a `HOME` of its own and `GIT_TERMINAL_PROMPT=0`; only the proxy and certificate variables are passed on. Nothing from the repository runs. A private repository therefore does not work yet.
- **Submodules** are listed in the approval, each with its path, address and the commit the repository pins. They are fetched only with `--submodules`, after the owner's yes, the same way (depth 1, at that commit, https only, a relative address resolved against the repository's). Nested submodules are not fetched. A submodule path with a `..` or an absolute path refuses the install.
- **Size while fetching.** git has no limit of its own on what a fetch downloads, and `--filter` only defers big blobs to the checkout. So the fetch runs with its folder watched: every 100 ms (and once more when git ends) the files under the new repository are added up, and past the archive download limit (256 MiB) git is stopped and the install fails, saying the repository is larger than a plugin's download may be. The checkout is watched the same way against that limit plus the unpacking limit, so a pack that expands enormously is stopped too. Each submodule's fetch and checkout has its own caps; the checked-out tree with submodules is checked again afterwards.
- The checked-out tree is held to the same limits as an archive. `.git` is never copied into `app/`.

### 4. Nothing fetched is built
A folder from a checkout may be Go source that `install` builds (0056 section 9). A plugin from an address or a repository is never built: running a compiler, and `go`'s module and toolchain downloads, on code nobody has looked at is not something an approval of the plugin's permissions covers. Its archive or repository must carry the program named in `[run].command`, or use a program on `PATH` as an MCP server does; otherwise the install stops and says to use a release with the program built, or to build it and install the folder. Building in the sandbox is left for later.

### 5. Updates, and where a plugin came from
Installing over an installed plugin is an update (0056), now only from the same kind of source: a plugin that came with Footman and a folder may replace each other (a developer's copy), but a plugin from an address, a repository or an MCP server is updated only from the same kind, and an MCP server only from the same runner and package (the same name on npm and on PyPI is two different servers). Anything else is refused and says to remove the installed one first. Otherwise a plugin from anywhere could take an installed plugin's id and be handed its settings and keychain entries (0056 section 4) and its per-plugin policy (0081). An update from another address or repository says so ("It was installed from X; this comes from Y") before the y/N.

The record gains `source` values `url`, `git` and `mcp`, with `source_dir` holding the address, the repository or `npx:<package>@<version>`, and `source_sha256`, `commit`, `submodules` and `mcp` (section 6). The receipt's note carries the source line with the rest of the approval.

### 6. Existing MCP servers
**What it does in one sentence:** Footman does once, at install, what `npx` and `uvx` do at every start: it installs the exact package into the plugin's own `deps/` folder, in the sandbox with the network and nothing else of the owner's, and from then on starts the server from there, with no package runner, no cache and no network unless the owner gave it the network.

**The name.** `mcp:npx:<npm package>[@<exact version>]` or `mcp:uvx:<Python package>[==<exact version>]`. Names are checked against npm's and PyPI's rules; a version must be exact (`1.2.3`, not `^1.2`, `latest` or `>=1`). With no version the newest is installed and then pinned. The plugin's id is `mcp-` and the package's name without the usual `server-`, `mcp-server-` or `-mcp` around it (`@modelcontextprotocol/server-filesystem` is `mcp-filesystem`, `mcp-server-time` is `mcp-time`), so it never takes the id of a plugin that comes with Footman; `--id` names it otherwise. The server's arguments follow `--`; a leading `~/` is made the owner's home folder, because the server's own `HOME` is its data folder.

**The owner chooses what it may reach,** before anything is downloaded:
- The internet: asked as a yes/no ("A server that looks things up online does; one that works on your files does not."), default no. `--network none|any|host,host` answers for scripts. With `--yes` and no `--network` it gets none.
- Folders: for each argument that is an existing folder (or `--flag=/folder`), "Let it see the files in it?" (default yes, since the owner named it) and then "Let it also change and delete files in it?" (default no). `--read` and `--write`, repeatable, add folders and answer for scripts; with `--yes` only those are given. Each becomes a `~/...` or absolute `[permissions.filesystem]` entry and is held to 0080 section 4 (a folder holding the whole home folder is refused, as are `/`, `/proc`, `/sys`, `/dev`).

Then one question: "Before you decide on its tools, Footman: 1. downloads it with npm (or uv) into the plugin's own folder, with the internet, in the sandbox (or, plainly, without it and why); 2. starts it once, as it will run, to ask which tools it has." Saying no leaves nothing behind and nothing has run.

**The install step.**
- npm: `node <npm-cli.js> install --prefix <deps>/npm-<random> --cache <that>/.cache --ignore-scripts --no-audit --no-fund --omit=dev --save-exact <package>[@version]`, with `HOME` inside that folder, so the owner's `~/.npmrc` and `~/.npm` are not read or written. Install scripts never run. The installed `package.json` must be the package and version asked for; its `bin` gives the program (the one entry, or the one named like the package). `node` is linked into `deps/` like any program a plugin needs (0056 section 3). `package-lock.json` pins every package that came with it; its SHA-256 is recorded.
- uv: `uv tool install --no-build <package>[==version]` with `UV_TOOL_DIR`, `UV_TOOL_BIN_DIR`, `UV_CACHE_DIR` and `UV_PYTHON_INSTALL_DIR` inside `<deps>/uv-<random>`, `UV_NO_CONFIG=1` and its own `HOME`. `--no-build` takes only built wheels: building a source package runs its build scripts, which nobody approved. `uv tool list --show-paths` gives the version and the program (the one entry, or the one named like the package), which must be inside the folder. uv uses a system Python where one fits, or downloads one into the same folder.
- The step runs as a plugin with `network = ["any"]` and no folders would (0080): the new folder is its working folder and the only one it can write; `node`'s or `uv`'s own file (and `node`'s `lib` beside its `bin`, where npm lives) is shown read-only; the rest of the home folder is out of sight. Its environment is `HOME`, `PATH`, the locale and the proxy and certificate variables only. When bubblewrap does not work it runs without the sandbox under `auto`, and the question above says so; under `always` it does not run. It may take up to 10 minutes. Afterwards the cache and the private `HOME` are deleted.
- The folder is created at its final place in `deps/` (not moved later), because a Python environment's scripts name their interpreter by absolute path.

**Install time and run time, in the sandbox:**

| | Install step (npm or uv) | First start and every start |
|---|---|---|
| Network | yes | only if the owner said so |
| Writes | the new `deps/<runner>-*` folder only | its data folder (its `HOME`), and the `write` folders the owner gave |
| Reads | the system, `node` or `uv`, the new folder | the system, its `deps/` (read-only, so it cannot change its own code), `node` through the link, the `read` folders the owner gave |
| Owner's caches (`~/.npm`, `~/.cache/uv`) | not used | not used |
| Package runner | npm or uv | none: `node <file>` or the installed program |

This replaces, for servers installed this way, 0080 section 8's note that an `npx` or `uvx` command needs the owner's caches named in `filesystem`. A hand-written manifest with `["npx", ...]` in `[run]` still works as 0080 says.

**The first start.** The server is started once from a manifest that lists no tools yet, with the permissions just chosen, exactly as the daemon will start it (a development-folder load of the host in a private folder inside the plugin's own, sharing its `deps/` and data folder), and its `tools/list` is read with each tool's annotations. If it does not start (a folder it needs was not given, say), the install stops with what it printed to the journal, and everything is removed.

**Levels: the server's claims are not believed on its word.** Each tool it lists starts at:
- **Destructive** when it says `destructiveHint: true` (also when it claims read-only too);
- else **Outward** when it says `openWorldHint: true`;
- else **Act**: a tool that says nothing, and a tool that says `readOnlyHint: true`.

Only an explicit `true` counts; the MCP specification's defaults (`destructiveHint` and `openWorldHint` default to true) are not used, since they would make every undescribed tool click-only. The owner sees each tool, its starting level and why, and, if any claim to only read, is asked once: "N of them say they only read: a, b. Do you believe that, so they run without asking?", default no. Only a tool that would otherwise start at Act is asked about: one that also says `openWorldHint` stays Outward, and one that also says `destructiveHint` stays Destructive, whatever the answer. Only a yes (or `--trust-read-only`) makes them **Read**; with `--yes` alone they stay at Act. The choice is kept in the approval's text and the record (`trusted_read_only`). A tool whose name does not fit (1 to 48 letters, digits, `-`, `_`) is left out and the owner is told.

**The manifest Footman makes** goes into `app/footman.toml` and is approved like any other (the second y/N, with the summary of 0056: where it comes from, the internet, the folders, each tool's level). It has a header saying it was made and must not be edited, `[plugin]` with the package as its name and the installed version, `[run].command` (`["node", "<deps>/npm-*/node_modules/<package>/<bin>", args...]` or `["<deps>/uv-*/bin/<program>", args...]`), `[permissions]` with the owner's network and folders, and one `[[tools]]` entry per tool with its level. Because the manifest declares every level, the host's mapping (0058 section 2) uses them and never reads the annotations again. Editing it, like any manifest, changes its hash and the plugin no longer loads (0056 section 7).

**`[permissions] listed_tools_only`** is a new manifest key (default false) and is always true in a made manifest: the host offers the AI only the tools with a `[[tools]]` entry, and writes a journal line for any other. A server that starts listing a new tool (the package is pinned, but a server can list tools from configuration or from what it finds at run time) cannot bring it in at a level nobody approved; installing it again shows it. Any plugin author may use the key.

**The record** gets `mcp`: the runner, the package, the exact version, the folder in `deps/`, the arguments, the lock file's hash (npm) and the tools the owner believed. An update installs the new version into a new folder, and the old one is removed only once the new install is recorded. `footman plugin remove` deletes `deps/` with everything in it, as before; the package's files were never anywhere else.

**Overrides and the gate are unchanged.** An installed MCP server is an approved plugin like any other (0058): its Read tools run without asking, Act follows `permissions.act`, Outward reads back and asks, Destructive is click-only, results are untrusted, and `[plugins.<id>.permissions]` (0081) tightens or loosens it per level. Removing it removes that policy, as for every plugin.

### 7. Not done here
- Building fetched source in the sandbox (section 4); private git repositories; nested submodules; a plugin in a subfolder of a repository.
- Verifying the files of an installed MCP server at load: the manifest is checked (so the command and version are), and `deps/` is private and read-only to the sandboxed plugin, but npm's lock hash is recorded, not re-checked. A `footman plugin verify` could re-hash `deps/` against the record.
- Checking an npm package's registry signatures or a PyPI package's attestations; npm's lock file pins integrity hashes, uv's install does not record them.
- An MCP server that needs to build a native module (npm install scripts, Python source packages) cannot be installed this way; such a server needs a hand-written manifest or a plugin of its own.
- A per-tool level the owner sets after install (the `Config.Override` seam of 0058); today the levels are chosen at install, and changing them is installing again.
- A server over HTTP (streamable HTTP or SSE) rather than stdio; Docker images.
- Per-host network filtering, still all or nothing (0080 section 8).

## Consequences
- `footman plugin install mcp:npx:@modelcontextprotocol/server-filesystem -- ~/Documents` asks two questions about what the server may reach, downloads it into the plugin's own folder, shows its 14 tools at Act or above, asks y/N, and after a restart "list the files in my documents" works, in a sandbox that can read `~/Documents` and nothing else, with no network.
- What runs is what was approved: an archive is pinned by its hash, a repository by its commit, an MCP server by its exact version and lock file, and all three by the manifest's hash in the record. None of them starts a package runner or fetches anything when it starts.
- The owner's npm and uv settings, caches and credentials are never used, so a server installed this way cannot use a private registry yet.
- A malicious archive, repository or package cannot write outside the plugin's folder while it is fetched, and nothing in it runs before the owner says yes, except, for an MCP server, its own first start, which the owner agreed to in the first question and which runs in the sandbox with the permissions they just chose.
- Every made manifest has `listed_tools_only = true`, and tools that claim to only read still ask unless the owner believed them. Servers with many read tools are a little slower to approve; nothing is trusted silently.
- Tests: archive extraction against fixtures for each attack (path traversal, absolute paths, drive names, backslashes, links out, hard links out, writing through a link, devices, pipes, duplicates, size and entry limits, a zip bomb) with nothing written beside the folder; a hash mismatch and a missing hash over a local TLS server; git against a local bare repository over `file://` (allowed only through an unexported test field), with a branch name, an unknown commit, a hook in the owner's git settings that must not run, a link that must not be made, and submodules with and without `--submodules`; and the npx and uvx paths with fake `npm`, `uv` and `node` scripts that "install" the test binary as an MCP server. No test needs npm, uv, the network or bubblewrap.
