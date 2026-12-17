# 0089. The Claude Code worker and the job queue

- Status: Proposed
- Date: 2026-12-16
- Implements: #231 (background jobs never ran: no real worker was registered); the Claude Code worker of the Sprint 5 epic #18
- Follows: design §19 (jobs), §29 "Plugins and workers" (workers run in a git worktree with restricted permissions)
- Related: 0015 (untrusted content), 0021 (core interface shapes), 0077 (worker tasks are refused to voices that are not the owner's)

## Context
`jobs.worker` defaults to `claude-code`, but the only worker was the fake one, so `start_task` was never offered and background code edits never ran. `jobs.max_concurrent` and `jobs.code_edits.*` were read by nothing. Design §29 asks for workers that run in a git worktree with restricted permissions Footman passes in, and §19 for a diff shown before anything is kept, with nothing merged or pushed without the owner's approval.

## Decision

### 1. The worker runs `claude -p`, restricted
`internal/jobs/claudecode` runs the Claude Code CLI non-interactively, the prompt on standard input (so a prompt can never be read as a flag), with:

| Argument | Why |
|---|---|
| `--print --output-format json` | No terminal, one JSON answer whose `result` is the job's summary and `is_error` its failure. |
| `--permission-mode acceptEdits` | File edits inside the working folders go ahead; anything else that would ask is refused, since nobody can answer. |
| `--tools Read,Edit,Write,Glob,Grep` | The only built-in tools there are: read, search and edit files. No shell, no web tools, no subagents. |
| `--disallowedTools Bash,WebFetch,WebSearch` | Denied as well, in case a CLI version ignores `--tools`. A deny wins over any allow, so the user's own Claude Code settings cannot give them back. |
| `--setting-sources user` | Only the user's own Claude Code settings are read, never the project's `.claude/settings.json` or `settings.local.json`: a project could otherwise set environment variables (such as the API's address, sending the conversation elsewhere), helper commands, allow rules or extra writable folders. |
| `--strict-mcp-config` (with no `--mcp-config`) | No MCP servers, in particular none from the project's `.mcp.json`. |
| `--disable-slash-commands` | No skills or commands, from the project or elsewhere. |
| `--settings {"permissions":{"deny":[…],"defaultMode":"acceptEdits"},"disableAllHooks":true}` | The same deny list again, and no hooks, the user's or a plugin's. |
| `--add-dir <worktree>` | Claude starts in the task's folder but may edit anywhere in the worktree, the whole isolated copy. Not passed for a task with no project. |

The CLI gets only the environment variables it needs (`PATH`, `HOME`, locale, proxy and certificate settings, `ANTHROPIC_*`, `CLAUDE_*`, and the cloud-provider variables Claude Code signs in with); other programs' tokens and the desktop's bus address stay out. It runs in a process group of its own, so a cancel stops what it started too, and a run is stopped after two hours so a hung CLI cannot hold a job slot for ever.

The program is looked up on `PATH` at every start, so installing it later works without a restart. The daemon builds the worker itself when `jobs.worker = "claude-code"`, as it does the Claude provider, so `--dev-fakes` keeps the fake worker and never drives the real CLI.

### 2. Code edits happen in a fresh worktree, and are only ever left there
A task with a project folder (`start_task`'s `dir`; `~` is expanded; it must be a full path inside a git project with at least one commit):

1. `git worktree add` of the project's current commit under `<data>/worktrees/`, on a new branch `footman/<job>-<suffix>` with `jobs.code_edits.new_branch` on (the default), or as a detached checkout with it off. The user's own checkout is never touched.
2. Claude runs in the matching folder of the worktree.
3. Footman stages everything in the worktree's own index and takes the diff against the starting commit. git is pointed at the worktree's git folder, learnt before Claude ran, and not found through the worktree's `.git` file: that file is a pointer Claude could rewrite to a repository whose config runs commands (a filter, for example) when Footman stages the change. With `jobs.code_edits.show_diff` on (the default) the diff, up to 256 KiB, goes on the job's final `jobs.update` event (`diff`); the summary always says where the change is and that nothing is merged or pushed.
4. Nothing is committed, merged or pushed. A run that changed nothing removes its worktree and branch; one that changed something, failed or was cancelled with changes keeps them, and says where.

git runs with the project's hooks off (`core.hooksPath` set to the null device) and no prompts. A folder that is not a git project is refused in plain words: the worker will not edit files it cannot isolate. A task with no folder runs in an empty scratch folder that is removed afterwards.

### 3. The queue: `jobs.Limit`
Every worker the daemon builds is wrapped by `jobs.Limit`: at most `jobs.max_concurrent` jobs run at once and the rest wait as `queued`, first come first served. The limit is read whenever a slot may open, so a change applies without a restart. Cancelling a queued job ends it at once. `jobs.code_edits.*` are read as each job starts.

### 4. When the CLI is missing, `start_task` says so
A worker that cannot run anything returns `*jobs.UnavailableError` with a plain reason, from `Start` (and from `Available`, which the queue checks before queueing). `start_task` then replies "Sorry, background work isn't available because Claude Code isn't installed on this computer (there is no claude program)." instead of failing the turn. `start_task` is still offered, so the owner hears why rather than a vague refusal.

## Consequences
- Background code edits work end to end with Claude Code installed and signed in. The owner reviews the change in the worktree (or the diff on the event) and merges it themselves.
- Not a sandbox: Claude Code's own permission checks are the boundary, as §29 says for workers. Claude Code's file tools may still read files outside the worktree that the user can read (writes outside it need a permission nobody can grant), and the process runs as the user; with no shell or network tools, what it reads can only end up in the worktree's change, for the owner to review, or in the conversation with the AI provider. A writable folder listed in the user's own Claude Code settings (`additionalDirectories`) still applies. Running workers under bubblewrap (0080) is a follow-up.
- A task tainted by untrusted content (0015) runs the same way: its only effect is a change in an isolated worktree, without shell or network tools, that the owner must review.
- The diff is carried on the event; a settings-page view of it, approving a merge by click, a `jobs.get` method and keeping jobs in SQLite across restarts are follow-ups. Worktrees with changes stay until the owner removes them (`git worktree remove`). The change is staged in the worktree, so `git diff HEAD` (not plain `git diff`) shows it.
- `builtin` and `codex` are still not built; choosing them leaves `start_task` unoffered, as before. A change of `jobs.worker` itself still takes a restart.
