package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeClaude puts a program called claude first on PATH. It records its
// arguments, HOME and input in dir, and prints reply (or fails, or hangs).
// The real claude is never run.
func fakeClaude(t *testing.T, script string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	body := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"" + dir + "/args\"\n" +
		"printf '%s' \"$HOME\" > \"" + dir + "/home\"\n" +
		"env > \"" + dir + "/env\"\n" +
		"cat > \"" + dir + "/stdin\"\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func summaryApp(t *testing.T) *app {
	a := testApp(t, fixture)
	a.sum = &summarizer{enabled: true, cli: "claude", model: "haiku", home: "/home/sam", workDir: t.TempDir(), timeout: 5 * time.Second}
	return a
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSummarizeRunsClaudeHeadless(t *testing.T) {
	dir := fakeClaude(t, `echo "**Noah's** login fix is done. It also checked the footer."`)
	t.Setenv("FOOTMAN_CONFIG_SUMMARIES", "claude-cli") // must not reach claude
	r := summaryApp(t).summarize(context.Background(), "demo")
	if r.Err || r.Text != "Fix the login page: Noah's login fix is done. It also checked the footer." {
		t.Fatalf("summarize = %+v", r)
	}
	args := strings.Split(strings.TrimSpace(read(t, filepath.Join(dir, "args"))), "\n")
	joined := strings.Join(args, " ")
	for _, want := range []string{"-p", "--model haiku", "--strict-mcp-config", "--no-session-persistence", "--disable-slash-commands", `{"disableAllHooks":true}`} {
		if !strings.Contains(joined, want) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	// --tools "" (no tools at all).
	found := false
	for i, a := range args {
		if a == "--tools" && i+1 < len(args) && args[i+1] == "" {
			found = true
		}
	}
	if !found {
		t.Errorf("no empty --tools: %q", args)
	}
	if !strings.Contains(joined, "untrusted data") {
		t.Error("the prompt does not say the transcript is untrusted")
	}
	if home := read(t, filepath.Join(dir, "home")); home != "/home/sam" {
		t.Errorf("HOME = %q, want the owner's real home", home)
	}
	if env := read(t, filepath.Join(dir, "env")); strings.Contains(env, "FOOTMAN_CONFIG_") {
		t.Error("Footman's settings reached claude")
	}
	in := read(t, filepath.Join(dir, "stdin"))
	if !strings.Contains(in, "Owner: Noah says the login page is broken") || strings.Contains(in, "sk-ant") || strings.Contains(in, "hunter2") {
		t.Errorf("stdin = %q", in)
	}
}

func TestSummarizeOffByDefault(t *testing.T) {
	dir := fakeClaude(t, "echo never")
	r := testApp(t, fixture).summarize(context.Background(), "demo")
	if r.Err || !strings.Contains(r.Text, "Summaries are off") || !strings.Contains(r.Text, "Anthropic") {
		t.Errorf("summarize = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Error("claude ran with summaries off")
	}
}

// In Footman's sandbox Claude Code has no network and a read-only folder,
// so summaries say how to allow them instead of running it.
func TestSummarizeInTheSandbox(t *testing.T) {
	dir := fakeClaude(t, "echo never")
	a := summaryApp(t)
	a.sum.sandboxed = true
	r := a.summarize(context.Background(), "demo")
	if !r.Err || !strings.Contains(r.Text, "plugin_host.unsandboxed") {
		t.Errorf("summarize = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Error("claude ran in the sandbox")
	}
}

func TestSummarizeWithoutTheCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	r := summaryApp(t).summarize(context.Background(), "demo")
	if !r.Err || !strings.Contains(r.Text, "is not installed") {
		t.Errorf("summarize = %+v", r)
	}
}

func TestSummarizeFailures(t *testing.T) {
	fakeClaude(t, `echo "Invalid API key · Please run /login" >&2; exit 1`)
	r := summaryApp(t).summarize(context.Background(), "demo")
	if !r.Err || !strings.Contains(r.Text, "exit status 1") || !strings.Contains(r.Text, "Please run /login") {
		t.Errorf("failure = %+v", r)
	}

	fakeClaude(t, `exec sleep 30`)
	a := summaryApp(t)
	a.sum.timeout = 300 * time.Millisecond
	start := time.Now()
	r = a.summarize(context.Background(), "demo")
	if !r.Err || !strings.Contains(r.Text, "did not answer") || time.Since(start) > 10*time.Second {
		t.Errorf("hang = %+v after %s", r, time.Since(start))
	}

	fakeClaude(t, `true`)
	if r = summaryApp(t).summarize(context.Background(), "demo"); !r.Err || !strings.Contains(r.Text, "empty answer") {
		t.Errorf("empty = %+v", r)
	}
}

func TestSummaryOutputIsCleanedForSpeech(t *testing.T) {
	fakeClaude(t, "printf 'It fixed the form.\\n```\\ncode\\n```\\nThe key is ghp_abcdefghijklmnopqrstuvwxyz0123\\n'")
	r := summaryApp(t).summarize(context.Background(), "demo")
	if r.Err || strings.Contains(r.Text, "ghp_") || strings.Contains(r.Text, "```") {
		t.Errorf("summarize = %+v", r)
	}
}

func TestSummaryChildIsNotListed(t *testing.T) {
	z := &summarizer{}
	z.children = map[int]bool{1001: true}
	st := testStore(fixture)
	st.skip = z.child
	all, err := st.sessions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.PID == 1001 {
			t.Error("a summary process was listed as a session")
		}
	}
}
