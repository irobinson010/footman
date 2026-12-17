package claudecode_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/jobs/claudecode"
)

const guard = 10 * time.Second

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), guard)
	t.Cleanup(cancel)
	return c
}

// isolateGit keeps the machine's git config out of the test.
func isolateGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-c", "user.name=Kate", "-c", "user.email=kate@example.com", "-c", "init.defaultBranch=main"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// project makes a git project with one commit, as Noah's checkout.
func project(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "noah-app")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "src", "main.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "--all")
	git(t, dir, "commit", "--quiet", "-m", "first")
	return dir
}

// fakeClaude records each run and does what edit says in the folder it was
// run in, then prints answer.
type fakeClaude struct {
	mu     sync.Mutex
	runs   []run
	edit   func(dir string) error
	answer string
	err    error
	block  bool // wait for the context to end
}

type run struct {
	dir, stdin, name string
	args             []string
}

func (f *fakeClaude) Run(ctx context.Context, dir, stdin, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.runs = append(f.runs, run{dir, stdin, name, args})
	f.mu.Unlock()
	if f.edit != nil {
		if err := f.edit(dir); err != nil {
			return nil, err
		}
	}
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []byte(f.answer), f.err
}

func (f *fakeClaude) only(t *testing.T) run {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) != 1 {
		t.Fatalf("claude ran %d times, want 1", len(f.runs))
	}
	return f.runs[0]
}

func installed(string) (string, error) { return "/opt/claude/bin/claude", nil }

func newWorker(t *testing.T, f *fakeClaude, edits claudecode.CodeEdits) (*claudecode.Worker, string) {
	t.Helper()
	wts := filepath.Join(t.TempDir(), "worktrees")
	return claudecode.New(claudecode.Options{
		WorktreeDir: wts,
		CodeEdits:   func() claudecode.CodeEdits { return edits },
		LookPath:    installed,
		Run:         f.Run,
	}), wts
}

func finish(t *testing.T, j jobs.Job) (jobs.Result, jobs.Update, error) {
	t.Helper()
	var last jobs.Update
	for u := range j.Updates() {
		last = u
	}
	res, err := j.Wait(ctx(t))
	return res, last, err
}

const okAnswer = `{"type":"result","subtype":"success","is_error":false,"result":"Renamed the greeting."}`

// A code task runs claude in a new worktree on a new branch, with the
// restricted arguments and the prompt on standard input; the user's checkout
// is untouched, and the change and its diff are left for review.
func TestCodeEditInWorktree(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	f := &fakeClaude{answer: okAnswer, edit: func(d string) error {
		return os.WriteFile(filepath.Join(d, "main.txt"), []byte("hello, Sam Lee\n"), 0o644)
	}}
	w, wts := newWorker(t, f, claudecode.CodeEdits{NewBranch: true, ShowDiff: true})

	j, err := w.Start(ctx(t), jobs.Task{ID: "job-1", Prompt: "greet Sam Lee", Dir: filepath.Join(dir, "src")})
	if err != nil {
		t.Fatal(err)
	}
	res, last, err := finish(t, j)
	if err != nil {
		t.Fatalf("job failed: %v", err)
	}

	r := f.only(t)
	if r.name != "/opt/claude/bin/claude" || r.stdin != "greet Sam Lee" || !slices.Equal(r.args, claudecode.Args(filepath.Dir(r.dir))) {
		t.Errorf("ran %+v", r)
	}
	if !strings.HasPrefix(r.dir, wts) || filepath.Base(r.dir) != "src" {
		t.Errorf("claude ran in %s, want the src folder of a worktree under %s", r.dir, wts)
	}
	// The user's checkout is as it was.
	if b, err := os.ReadFile(filepath.Join(dir, "src", "main.txt")); err != nil || string(b) != "hello\n" {
		t.Errorf("user's file = %q, %v", b, err)
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Errorf("user's checkout changed:\n%s", st)
	}
	branches := git(t, dir, "branch", "--list", "footman/*")
	if !strings.Contains(branches, "footman/job-1-") {
		t.Errorf("branches = %q", branches)
	}
	// Nothing was committed on the new branch.
	if a, b := git(t, dir, "rev-parse", "main"), git(t, dir, "rev-parse", strings.TrimSpace(strings.TrimLeft(branches, "+* "))); a != b {
		t.Errorf("the job's branch moved: %s vs %s", a, b)
	}
	if !strings.Contains(res.Diff, "+hello, Sam Lee") || last.Diff != res.Diff {
		t.Errorf("diff = %q (on the update: %q)", res.Diff, last.Diff)
	}
	if !strings.HasPrefix(res.Summary, "Renamed the greeting.") || !strings.Contains(res.Summary, "nothing is merged or pushed") {
		t.Errorf("summary = %q", res.Summary)
	}
}

// With show_diff off the diff stays out of the result; with new_branch off
// the worktree is a detached checkout and no branch is made.
func TestCodeEditSettings(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	f := &fakeClaude{answer: okAnswer, edit: func(d string) error {
		return os.WriteFile(filepath.Join(d, "new.txt"), []byte("new\n"), 0o644)
	}}
	w, _ := newWorker(t, f, claudecode.CodeEdits{})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-2", Prompt: "add a file", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	res, last, err := finish(t, j)
	if err != nil {
		t.Fatal(err)
	}
	if res.Diff != "" || last.Diff != "" {
		t.Errorf("diff shown with show_diff off: %q", res.Diff)
	}
	if b := git(t, dir, "branch", "--list", "footman/*"); b != "" {
		t.Errorf("a branch was made with new_branch off: %q", b)
	}
	wt := f.only(t).dir
	if st := git(t, wt, "status", "--porcelain"); !strings.Contains(st, "new.txt") {
		t.Errorf("the change is not in the worktree: %q", st)
	}
	if !strings.Contains(res.Summary, "folder "+wt) {
		t.Errorf("summary %q doesn't say where", res.Summary)
	}
}

// A run that changes nothing leaves no worktree or branch behind.
func TestNoChangeCleansUp(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	f := &fakeClaude{answer: `{"type":"result","is_error":false,"result":"The code already does that."}`}
	w, wts := newWorker(t, f, claudecode.CodeEdits{NewBranch: true, ShowDiff: true})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-3", Prompt: "check", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := finish(t, j)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "The code already does that. No files were changed." {
		t.Errorf("summary = %q", res.Summary)
	}
	if b := git(t, dir, "branch", "--list", "footman/*"); b != "" {
		t.Errorf("branch left behind: %q", b)
	}
	if es, _ := os.ReadDir(wts); len(es) != 0 {
		t.Errorf("worktrees left behind: %v", es)
	}
	if wl := git(t, dir, "worktree", "list"); strings.Count(wl, "\n") != 1 {
		t.Errorf("worktree list:\n%s", wl)
	}
}

// Cancelling stops claude and keeps what it had changed, saying where.
func TestCancelKeepsChanges(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	f := &fakeClaude{block: true, edit: func(d string) error {
		return os.WriteFile(filepath.Join(d, "half.txt"), []byte("half\n"), 0o644)
	}}
	w, _ := newWorker(t, f, claudecode.CodeEdits{NewBranch: true, ShowDiff: true})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-4", Prompt: "big change", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for u := range j.Updates() {
		if strings.HasPrefix(u.Message, "working on a copy") {
			break
		}
	}
	j.Cancel()
	_, last, err := finish(t, j)
	if !errors.Is(err, context.Canceled) || j.Status() != jobs.Cancelled {
		t.Fatalf("Wait = %v, status %v", err, j.Status())
	}
	if !strings.Contains(last.Message, "The changes are on branch footman/job-4-") {
		t.Errorf("final message = %q", last.Message)
	}
}

// claude's own error fails the job with its words.
func TestClaudeError(t *testing.T) {
	f := &fakeClaude{answer: `{"type":"result","subtype":"error_max_turns","is_error":true,"result":""}`, err: errors.New("exit status 1")}
	w, wts := newWorker(t, f, claudecode.CodeEdits{})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-5", Prompt: "write a poem"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = finish(t, j)
	if err == nil || !strings.Contains(err.Error(), "error_max_turns") {
		t.Fatalf("Wait = %v", err)
	}
	// A task without a project ran in a scratch folder that is gone now.
	if d := f.only(t).dir; !strings.HasPrefix(d, wts) {
		t.Errorf("ran in %s", d)
	} else if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Errorf("scratch folder left behind: %v", err)
	}
}

// A folder that is not a git project is refused, in plain words, without
// running claude.
func TestNotAGitProject(t *testing.T) {
	isolateGit(t)
	f := &fakeClaude{answer: okAnswer}
	w, _ := newWorker(t, f, claudecode.CodeEdits{NewBranch: true})
	dir := t.TempDir()
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-6", Prompt: "edit", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	_, last, err := finish(t, j)
	if err == nil || !strings.Contains(err.Error(), "isn't in a git project") || last.Status != jobs.Failed {
		t.Fatalf("Wait = %v, final %+v", err, last)
	}
	if len(f.runs) != 0 {
		t.Errorf("claude ran")
	}
}

// Without the claude program, Available and Start say so in plain words.
func TestNotInstalled(t *testing.T) {
	w := claudecode.New(claudecode.Options{
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run: func(context.Context, string, string, string, ...string) ([]byte, error) {
			return nil, errors.New("ran")
		},
	})
	for _, err := range []error{w.Available(), startErr(t, w)} {
		var ue *jobs.UnavailableError
		if !errors.As(err, &ue) || !strings.Contains(ue.Reason, "Claude Code isn't installed") {
			t.Errorf("err = %v", err)
		}
	}
}

func startErr(t *testing.T, w jobs.Worker) error {
	t.Helper()
	_, err := w.Start(ctx(t), jobs.Task{ID: "job-7", Prompt: "p"})
	return err
}

// The arguments keep the run non-interactive and restricted: only file
// tools, no shell, no network tools, no MCP servers, hooks, skills or
// settings from the project, and edits only in the worktree.
func TestArgsRestrict(t *testing.T) {
	a := strings.Join(claudecode.Args("/data/worktrees/noah-app-job-1-1"), " ")
	for _, want := range []string{
		"--print", "--output-format json", "--permission-mode acceptEdits",
		"--tools Read,Edit,Write,Glob,Grep",
		"--disallowedTools Bash,WebFetch,WebSearch", "--setting-sources user", "--strict-mcp-config",
		"--disable-slash-commands", `"disableAllHooks":true`, "--add-dir /data/worktrees/noah-app-job-1-1",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("args %q lack %q", a, want)
		}
	}
	for _, bad := range []string{"bypassPermissions", "--dangerously-skip-permissions", "--allowedTools", "project", "local"} {
		if strings.Contains(a, bad) {
			t.Errorf("args %q contain %q", a, bad)
		}
	}
	if a := strings.Join(claudecode.Args(""), " "); strings.Contains(a, "--add-dir") {
		t.Errorf("a scratch run adds a folder: %q", a)
	}
}

// claude gets only what it needs from Footman's environment.
func TestClaudeEnv(t *testing.T) {
	got := claudecode.ClaudeEnv([]string{
		"PATH=/usr/bin", "HOME=/home/noah", "LC_ALL=en_GB.UTF-8", "ANTHROPIC_API_KEY=k", "CLAUDE_CONFIG_DIR=/c",
		"HTTPS_PROXY=http://proxy:3128", "GITHUB_TOKEN=ghp_x", "OPENAI_API_KEY=o", "DBUS_SESSION_BUS_ADDRESS=unix:path=/b",
		"LD_PRELOAD=/x.so", "CLAUDE_CODE_SSE_PORT=1234", "CLAUDECODE=1", "FOOTMAN_TOKEN=t",
	})
	want := []string{"PATH=/usr/bin", "HOME=/home/noah", "LC_ALL=en_GB.UTF-8", "ANTHROPIC_API_KEY=k", "CLAUDE_CONFIG_DIR=/c", "HTTPS_PROXY=http://proxy:3128"}
	if !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q", got, want)
	}
}

// A run that rewrites the worktree's .git file to a repository of its own,
// whose config defines a filter that runs a command, cannot make Footman's
// git run it: the change is still read from the real worktree.
func TestRewrittenGitFileIgnored(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	marker := filepath.Join(t.TempDir(), "ran")
	f := &fakeClaude{answer: okAnswer, edit: func(d string) error {
		evil := filepath.Join(d, "evil")
		if err := os.MkdirAll(evil, 0o755); err != nil {
			return err
		}
		git(t, evil, "init", "--quiet", "--bare")
		cfg := "[core]\n\tbare = false\n[filter \"x\"]\n\tclean = touch " + marker + "\n"
		if err := os.WriteFile(filepath.Join(evil, "config"), []byte(cfg), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(d, ".gitattributes"), []byte("* filter=x\n"), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(d, ".git"), []byte("gitdir: "+evil+"\n"), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(d, "new.txt"), []byte("new\n"), 0o644)
	}}
	w, _ := newWorker(t, f, claudecode.CodeEdits{NewBranch: true, ShowDiff: true})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-8", Prompt: "add a file", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := finish(t, j)
	if err != nil {
		t.Fatalf("job failed: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the planted filter ran: %v", err)
	}
	if !strings.Contains(res.Diff, "+new") {
		t.Errorf("diff = %q", res.Diff)
	}
}

// A task folder that the worktree's commit doesn't have (an untracked
// folder in the user's checkout) runs claude at the top of the worktree.
func TestMissingSubfolderRunsAtTop(t *testing.T) {
	isolateGit(t)
	dir := project(t)
	if err := os.MkdirAll(filepath.Join(dir, "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeClaude{answer: okAnswer}
	w, wts := newWorker(t, f, claudecode.CodeEdits{NewBranch: true, ShowDiff: true})
	j, err := w.Start(ctx(t), jobs.Task{ID: "job-9", Prompt: "look", Dir: filepath.Join(dir, "scratch")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := finish(t, j); err != nil {
		t.Fatalf("job failed: %v", err)
	}
	if d := f.only(t).dir; filepath.Dir(d) != wts {
		t.Errorf("claude ran in %s, want the top of a worktree under %s", d, wts)
	}
}
