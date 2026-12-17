// Package claudecode is the "claude-code" worker (ADR-0089): it hands a
// background task to the Claude Code CLI, run non-interactively (`claude -p`)
// with restricted permissions. A task with a project directory runs in a
// fresh git worktree of that project, never in the user's own checkout; the
// change is left there, and its diff shown, for the user to review. Nothing
// is committed, merged or pushed.
package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/jobs"
)

// Name is the worker's name in `[jobs] worker`. The daemon builds it with
// New rather than through jobs.Workers, so that --dev-fakes keeps the fake
// worker and never drives the real CLI (as with the Claude provider).
const Name = "claude-code"

// Runner runs program name with args in dir, with stdin as its input, and
// returns what it wrote to standard output. A failure's error includes the
// end of standard error. Tests inject one in place of the real CLI.
type Runner func(ctx context.Context, dir, stdin, name string, args ...string) ([]byte, error)

// CodeEdits are the jobs.code_edits settings, read when a job starts.
type CodeEdits struct {
	// NewBranch puts the worktree on a new branch; otherwise it is a
	// detached checkout of the same commit.
	NewBranch bool
	// ShowDiff puts the change's diff on the job's final update.
	ShowDiff bool
}

// Options configure the worker. The zero value runs `claude` from PATH and
// `git`, with worktrees under the system temporary directory.
type Options struct {
	// Binary is the Claude Code program: a name looked up on PATH at every
	// start (so installing it later works without a restart) or a path.
	// Empty means "claude".
	Binary string
	// WorktreeDir holds the worktrees jobs work in. Empty means a folder in
	// the system temporary directory.
	WorktreeDir string
	// CodeEdits returns the current jobs.code_edits settings. Nil means both
	// on.
	CodeEdits func() CodeEdits
	// LookPath finds Binary. Nil means exec.LookPath.
	LookPath func(string) (string, error)
	// Run runs the claude CLI. Nil runs it for real.
	Run Runner
	// Git runs git. Nil runs it for real.
	Git Runner
}

// Worker runs tasks with the Claude Code CLI.
type Worker struct {
	o Options
}

// New returns a Worker.
func New(o Options) *Worker {
	if o.Binary == "" {
		o.Binary = "claude"
	}
	if o.WorktreeDir == "" {
		o.WorktreeDir = filepath.Join(os.TempDir(), "footman-worktrees")
	}
	if o.CodeEdits == nil {
		o.CodeEdits = func() CodeEdits { return CodeEdits{NewBranch: true, ShowDiff: true} }
	}
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.Run == nil {
		o.Run = execClaude
	}
	if o.Git == nil {
		o.Git = execGit
	}
	return &Worker{o: o}
}

// Available implements jobs.Available: it fails, in plain words, when the
// claude program is not installed.
func (w *Worker) Available() error {
	_, err := w.binary()
	return err
}

func (w *Worker) binary() (string, error) {
	path, err := w.o.LookPath(w.o.Binary)
	if err != nil {
		return "", &jobs.UnavailableError{Reason: "Claude Code isn't installed on this computer (there is no claude program)"}
	}
	return path, nil
}

// Start implements jobs.Worker.
func (w *Worker) Start(ctx context.Context, t jobs.Task) (jobs.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bin, err := w.binary()
	if err != nil {
		return nil, err
	}
	edits := w.o.CodeEdits()
	return jobs.Go(ctx, t.ID, func(ctx context.Context, report jobs.Report) (jobs.Result, error) {
		report(jobs.Running, "started")
		if strings.TrimSpace(t.Dir) == "" {
			return w.runPlain(ctx, bin, t)
		}
		return w.runInWorktree(ctx, bin, t, edits, report)
	}), nil
}

// runPlain runs a task with no project in an empty folder that is removed
// afterwards.
func (w *Worker) runPlain(ctx context.Context, bin string, t jobs.Task) (jobs.Result, error) {
	if err := os.MkdirAll(w.o.WorktreeDir, 0o700); err != nil {
		return jobs.Result{}, fmt.Errorf("make the work folder: %w", err)
	}
	dir, err := os.MkdirTemp(w.o.WorktreeDir, "task-")
	if err != nil {
		return jobs.Result{}, fmt.Errorf("make the work folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	text, err := w.claude(ctx, bin, dir, "", t.Prompt)
	if err != nil {
		return jobs.Result{}, err
	}
	return jobs.Result{Summary: short(text), Output: text}, nil
}

// runInWorktree runs a task in a new worktree of the project at t.Dir and
// leaves any change there.
func (w *Worker) runInWorktree(ctx context.Context, bin string, t jobs.Task, edits CodeEdits, report jobs.Report) (jobs.Result, error) {
	dir, err := expandHome(t.Dir)
	if err != nil {
		return jobs.Result{}, err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return jobs.Result{}, fmt.Errorf("there is no folder %s", dir)
	}
	root, err := w.git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return jobs.Result{}, fmt.Errorf("%s isn't in a git project, so I won't change it in the background", dir)
	}
	root = strings.TrimSpace(root)
	if _, err := w.git(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return jobs.Result{}, fmt.Errorf("the git project at %s has no commits yet, so there is nothing to start from", root)
	}
	sub, err := subdir(root, dir)
	if err != nil {
		return jobs.Result{}, err
	}

	wt, branch, err := w.addWorktree(ctx, root, t.ID, edits.NewBranch)
	if err != nil {
		return jobs.Result{}, err
	}
	where := "folder " + wt
	if branch != "" {
		where = "branch " + branch + " in folder " + wt
	}
	// Learn the worktree's git folder now, before claude can touch the
	// worktree: the .git file in it is only a pointer that claude could
	// rewrite to a repository (and config) of its own making.
	gitDir, err := w.git(ctx, wt, "rev-parse", "--absolute-git-dir")
	if err != nil {
		w.removeWorktree(context.WithoutCancel(ctx), root, wt, branch)
		return jobs.Result{}, fmt.Errorf("make a git worktree of %s: %w", root, err)
	}
	gitDir = strings.TrimSpace(gitDir)
	report(jobs.Running, "working on a copy of the project: "+where)

	text, runErr := w.claude(ctx, bin, workDir(wt, sub), wt, t.Prompt)

	// Look at what changed even after a failure or a cancel, so nothing is
	// lost and an unchanged copy is not left behind.
	after := context.WithoutCancel(ctx)
	diff, diffErr := w.diff(after, gitDir, wt)
	if diffErr == nil && diff == "" {
		w.removeWorktree(after, root, wt, branch)
	}
	kept := ""
	if diff != "" || diffErr != nil {
		kept = " The changes are on " + where + "; nothing is merged or pushed."
	}
	switch {
	case runErr != nil && ctx.Err() != nil:
		return jobs.Result{Summary: strings.TrimSpace("Cancelled." + kept)}, context.Canceled
	case runErr != nil:
		return jobs.Result{}, fmt.Errorf("%w.%s", runErr, kept)
	case diffErr != nil:
		return jobs.Result{}, fmt.Errorf("couldn't read the changes: %w.%s", diffErr, kept)
	}
	res := jobs.Result{Summary: short(text), Output: text}
	if diff == "" {
		res.Summary += " No files were changed."
		return res, nil
	}
	res.Summary += kept
	res.Output += "\n\n" + strings.TrimSpace(kept)
	if edits.ShowDiff {
		res.Diff = clip(diff)
	}
	return res, nil
}

// addWorktree checks out the project's current commit in a new folder under
// WorktreeDir, on a new branch footman/<folder name> if newBranch, and
// returns the folder and the branch ("" for a detached checkout).
func (w *Worker) addWorktree(ctx context.Context, root, id string, newBranch bool) (wt, branch string, err error) {
	if err := os.MkdirAll(w.o.WorktreeDir, 0o700); err != nil {
		return "", "", fmt.Errorf("make the worktree folder: %w", err)
	}
	id = safeID(id)
	wt, err = os.MkdirTemp(w.o.WorktreeDir, filepath.Base(root)+"-"+id+"-")
	if err != nil {
		return "", "", fmt.Errorf("make the worktree folder: %w", err)
	}
	// git wants to create the folder itself.
	if err := os.Remove(wt); err != nil {
		return "", "", fmt.Errorf("make the worktree folder: %w", err)
	}
	args := []string{"worktree", "add", "--quiet", "--detach", wt, "HEAD"}
	if newBranch {
		branch = "footman/" + strings.TrimPrefix(filepath.Base(wt), filepath.Base(root)+"-")
		args = []string{"worktree", "add", "--quiet", "-b", branch, wt, "HEAD"}
	}
	if _, err := w.git(ctx, root, args...); err != nil {
		return "", "", fmt.Errorf("make a git worktree of %s: %w", root, err)
	}
	return wt, branch, nil
}

func (w *Worker) removeWorktree(ctx context.Context, root, wt, branch string) {
	// Best effort: a leftover empty worktree is harmless, and git worktree
	// prune tidies it.
	_, _ = w.git(ctx, root, "worktree", "remove", "--force", wt)
	if branch != "" {
		_, _ = w.git(ctx, root, "branch", "-D", branch)
	}
}

// diff stages everything in the worktree (its own index, not the user's) and
// returns the change against the commit it started from. git is pointed at
// the worktree's git folder, learnt before claude ran, rather than finding
// it through the worktree's .git file, so a rewritten .git file cannot bring
// in config (filters, say) that runs commands.
func (w *Worker) diff(ctx context.Context, gitDir, wt string) (string, error) {
	at := []string{"--git-dir=" + gitDir, "--work-tree=" + wt}
	if _, err := w.git(ctx, wt, append(at, "add", "--all")...); err != nil {
		return "", err
	}
	return w.git(ctx, wt, append(at, "diff", "--cached", "--no-color", "--no-ext-diff", "--no-textconv", "HEAD")...)
}

// workDir returns the folder claude runs in: sub inside the worktree wt, or
// wt itself when sub is missing from the commit the worktree checked out
// (an untracked folder in the user's checkout) or leads out of the worktree
// through a link.
func workDir(wt, sub string) string {
	if sub == "." || sub == "" {
		return wt
	}
	root, err := filepath.EvalSymlinks(wt)
	if err != nil {
		return wt
	}
	d, err := filepath.EvalSymlinks(filepath.Join(wt, sub))
	if err != nil {
		return wt
	}
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
		return wt
	}
	rel, err := filepath.Rel(root, d)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return wt
	}
	return filepath.Join(wt, sub)
}

// safeID makes a job ID safe in a folder and a git branch name.
func safeID(id string) string {
	id = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '-'
	}, id)
	id = strings.Trim(id, "-")
	if id == "" {
		return "job"
	}
	return id
}

// git runs git in dir with the project's hooks turned off and no prompts.
func (w *Worker) git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	full := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)
	out, err := w.o.Git(ctx, dir, "", "git", full...)
	return string(out), err
}

// tools are the only built-in tools the worker has: reading, searching and
// editing files. Everything else (the shell, the network, subagents, MCP) is
// not there at all (design §29, ADR-0089).
var tools = []string{"Read", "Edit", "Write", "Glob", "Grep"}

// disallowedTools are denied as well, whatever the user's Claude Code
// settings say, in case a CLI version ignores --tools: no shell, nothing
// fetched from or sent to the network.
var disallowedTools = []string{"Bash", "WebFetch", "WebSearch"}

// Args returns the arguments the worker passes to claude when it works in a
// worktree whose top is workRoot (empty for a scratch folder); the prompt
// goes on standard input. Exported for the ADR's table and tests.
func Args(workRoot string) []string {
	settings, _ := json.Marshal(map[string]any{
		"permissions":     map[string]any{"deny": disallowedTools, "defaultMode": "acceptEdits"},
		"disableAllHooks": true,
	})
	args := []string{
		"--print",
		"--output-format", "json",
		"--permission-mode", "acceptEdits",
		"--tools", strings.Join(tools, ","),
		"--disallowedTools", strings.Join(disallowedTools, ","),
		// Only the user's own Claude Code settings: a project's
		// .claude/settings.json can set environment variables (the API's
		// address), helper commands and extra writable folders.
		"--setting-sources", "user",
		"--strict-mcp-config",
		"--disable-slash-commands",
		"--settings", string(settings),
	}
	if workRoot != "" {
		// Claude starts in the task's folder but may edit anywhere in the
		// worktree, which is the whole isolated copy.
		args = append(args, "--add-dir", workRoot)
	}
	return args
}

// maxRun bounds one claude run, so a hung CLI does not hold a job slot
// forever.
const maxRun = 2 * time.Hour

// claude runs the CLI in dir and returns its final answer.
func (w *Worker) claude(ctx context.Context, bin, dir, workRoot, prompt string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, maxRun)
	defer cancel()
	out, err := w.o.Run(runCtx, dir, prompt, bin, Args(workRoot)...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if runCtx.Err() != nil {
		return "", errors.New("the Claude Code run took longer than two hours, so I stopped it")
	}
	var r struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
	}
	if jerr := json.Unmarshal(bytes.TrimSpace(out), &r); jerr != nil || r.Type != "result" {
		if err != nil {
			return "", fmt.Errorf("the Claude Code run failed: %w", err)
		}
		return "", errors.New("the Claude Code run gave an answer I couldn't read")
	}
	if r.IsError || err != nil {
		why := strings.TrimSpace(r.Result)
		if why == "" {
			why = r.Subtype
		}
		if why == "" && err != nil {
			why = err.Error()
		}
		return "", fmt.Errorf("the Claude Code run stopped with an error: %s", why)
	}
	text := strings.TrimSpace(r.Result)
	if text == "" {
		text = "Done."
	}
	return text, nil
}

// maxDiff bounds the diff carried on the final update; the whole change is
// in the worktree.
const maxDiff = 256 << 10

func clip(diff string) string {
	if len(diff) <= maxDiff {
		return diff
	}
	cut := maxDiff
	for cut > 0 && !utf8.RuneStart(diff[cut]) {
		cut--
	}
	return diff[:cut] + "\n… (the diff is longer; the whole change is in the worktree)\n"
}

// maxSummary bounds the spoken summary; the full answer is in Output.
const maxSummary = 400

func short(s string) string {
	if len(s) <= maxSummary {
		return s
	}
	cut := maxSummary
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

func expandHome(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find the home folder: %w", err)
		}
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("the project folder %q isn't a full path", dir)
	}
	return filepath.Clean(dir), nil
}

// subdir returns dir relative to the project root, resolving links so the
// two compare.
func subdir(root, dir string) (string, error) {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r, d)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ".", nil
	}
	return rel, nil
}

// maxStderr is how much of standard error an error keeps.
const maxStderr = 2000

// execClaude runs the claude CLI in a process group of its own, so a cancel
// stops what it started too, with only the environment it needs.
func execClaude(ctx context.Context, dir, stdin, name string, args ...string) ([]byte, error) {
	return execRun(ctx, dir, stdin, claudeEnv(os.Environ()), true, name, args...)
}

// execGit runs git without prompts, and without variables that would point
// it at another repository or index than the one asked for.
func execGit(ctx context.Context, dir, stdin, name string, args ...string) ([]byte, error) {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES":
			continue
		}
		env = append(env, kv)
	}
	return execRun(ctx, dir, stdin, append(env, "GIT_TERMINAL_PROMPT=0"), false, name, args...)
}

// claudeEnvKeys and claudeEnvPrefixes are the variables the claude CLI gets
// from Footman's environment: what a program needs to run, find its config
// and sign in, and reach the API through a proxy. The rest (other programs'
// tokens, the desktop session's bus, preloaded libraries) stays out.
var (
	claudeEnvKeys = map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "TZ": true, "TMPDIR": true,
		"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "XDG_STATE_HOME": true, "XDG_RUNTIME_DIR": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
		"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
		"GOOGLE_APPLICATION_CREDENTIALS": true, "GOOGLE_CLOUD_PROJECT": true, "CLOUD_ML_REGION": true,
		// Windows.
		"SYSTEMROOT": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true, "USERPROFILE": true, "USERNAME": true,
		"APPDATA": true, "LOCALAPPDATA": true, "PROGRAMDATA": true, "PROGRAMFILES": true, "TEMP": true, "TMP": true,
		"HOMEDRIVE": true, "HOMEPATH": true,
	}
	claudeEnvPrefixes = []string{"LC_", "ANTHROPIC_", "CLAUDE_", "AWS_", "VERTEX_REGION_", "DISABLE_"}
	// claudeEnvDrop are left out though a prefix matches: they would tie the
	// worker to an editor or Claude Code session Footman was started from.
	claudeEnvDrop = map[string]bool{"CLAUDE_CODE_SSE_PORT": true, "CLAUDE_CODE_ENTRYPOINT": true}
)

// claudeEnv returns the part of environ the claude CLI gets.
func claudeEnv(environ []string) []string {
	var env []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(k)
		if claudeEnvDrop[up] {
			continue
		}
		keep := claudeEnvKeys[up]
		for _, p := range claudeEnvPrefixes {
			keep = keep || strings.HasPrefix(up, p)
		}
		if keep {
			env = append(env, kv)
		}
	}
	return env
}

func execRun(ctx context.Context, dir, stdin string, env []string, group bool, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = env
	if group {
		ownGroup(cmd)
	}
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > maxStderr {
			msg = msg[len(msg)-maxStderr:]
		}
		if msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	return stdout.Bytes(), err
}
