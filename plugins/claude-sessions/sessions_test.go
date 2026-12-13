package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fixture (testdata/claude) is a made-up Claude Code folder:
//
//	1001 footman  busy, alive, transcript with a code block and a PR link
//	1002 old work busy, but its process has ended
//	1003 (no name) idle, folder demo, AI title, malformed lines, a secret
//	1004 notes    an unknown status value, no transcript
//	1005 Kate report busy, its transcript ends in a question to the owner
//	2000.json     cut off; notes.json not a pid; 1001.*.key never opened
const fixture = "testdata/claude"

// fixtureT is the fixture's time base; the tests' clock is five minutes on.
var (
	fixtureT = time.UnixMilli(1765000000000)
	testNow  = fixtureT.Add(5 * time.Minute)
)

// livePIDs is which fixture processes "run".
func livePIDs(pids ...int) func(int, string) bool {
	return func(pid int, _ string) bool {
		for _, p := range pids {
			if p == pid {
				return true
			}
		}
		return false
	}
}

func testStore(dir string) *store {
	return &store{dir: dir, alive: livePIDs(1001, 1003, 1004, 1005), now: func() time.Time { return testNow }}
}

func testApp(t *testing.T, dir string) *app {
	t.Helper()
	return &app{st: testStore(dir), sum: &summarizer{}, now: func() time.Time { return testNow }, logf: t.Logf}
}

func TestSessionsSkipsDeadBrokenAndForeignFiles(t *testing.T) {
	all, err := testStore(fixture).sessions()
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, s := range all {
		pids = append(pids, s.PID)
	}
	// Newest activity first; 1002 is dead, 2000 is cut off, notes.json is
	// not a pid.
	want := []int{1001, 1005, 1003, 1004}
	if fmtInts(pids) != fmtInts(want) {
		t.Fatalf("pids = %v, want %v", pids, want)
	}
	states := map[int]State{1001: StateWorking, 1003: StateIdle, 1004: StateUnknown, 1005: StateWorking}
	for _, s := range all {
		if s.State != states[s.PID] {
			t.Errorf("%d: state %v, want %v", s.PID, s.State, states[s.PID])
		}
	}
}

func fmtInts(xs []int) string {
	var p []string
	for _, x := range xs {
		p = append(p, strconv.Itoa(x))
	}
	return "[" + strings.Join(p, " ") + "]"
}

func TestStateValues(t *testing.T) {
	for in, want := range map[string]State{
		"busy": StateWorking, "idle": StateIdle, "shell": StateShell, "IDLE ": StateIdle,
		"waiting_for_input": StateWaiting, "needs-permission": StateWaiting,
		"pondering": StateUnknown, "": StateUnknown, "\x00weird": StateUnknown,
	} {
		if got := stateOf(in); got != want {
			t.Errorf("stateOf(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestPIDAliveChecksTheProcessAndItsStartTime(t *testing.T) {
	self := os.Getpid()
	if !pidAlive(self, "") {
		t.Fatal("this process is not alive")
	}
	if start, ok := procStartTime(self); ok {
		if !pidAlive(self, start) {
			t.Error("the right start time was refused")
		}
		if pidAlive(self, start+"9") {
			t.Error("a reused pid (another start time) counts as the session")
		}
	}
	// Far above any pid_max: never a process.
	if pidAlive(1<<30, "") || pidAlive(0, "") || pidAlive(-1, "") {
		t.Error("a pid that cannot exist is alive")
	}
}

func TestProcStartAcceptsStringOrNumber(t *testing.T) {
	for raw, want := range map[string]string{`"116"`: "116", `116`: "116", `null`: "", ``: "", `{"x":1}`: ""} {
		f := sessionFile{ProcStart: json.RawMessage(raw)}
		if got := f.procStart(); got != want {
			t.Errorf("procStart(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestNeverWritesIntoTheClaudeFolder(t *testing.T) {
	dir := copyFixture(t)
	before := snapshot(t, dir)
	a := testApp(t, dir)
	a.list()
	a.status("footman")
	a.status("demo")
	a.summarize(context.Background(), "demo")
	w := newWatcher(a.st, defaultAlerts())
	w.look(testNow)
	w.look(testNow.Add(time.Minute))
	if after := snapshot(t, dir); after != before {
		t.Errorf("the folder changed:\nbefore %s\nafter  %s", before, after)
	}
}

func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		b.WriteString(p + " " + strconv.FormatInt(fi.Size(), 10) + " " + fi.ModTime().String() + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// copyFixture copies the fixture into a temporary folder.
func copyFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "claude")
	err := filepath.WalkDir(fixture, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fixture, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// editSession changes sessions/<pid>.json in a copied fixture.
func editSession(t *testing.T, dir string, pid int, edit func(map[string]any)) {
	t.Helper()
	p := filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMissingFolderIsNoSessions(t *testing.T) {
	a := testApp(t, filepath.Join(t.TempDir(), "nothing"))
	if r := a.list(); r.Err || r.Text != "No Claude Code sessions are running." {
		t.Errorf("list = %+v", r)
	}
	if r := a.status("footman"); r.Err || !strings.Contains(r.Text, "No Claude Code sessions") {
		t.Errorf("status = %+v", r)
	}
}

func TestClaudeDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got := claudeDir("", "/home/sam"); got != "/home/sam/.claude" {
		t.Errorf("default = %q", got)
	}
	if got := claudeDir("~/alt/claude", "/home/sam"); got != "/home/sam/alt/claude" {
		t.Errorf("~ = %q", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/srv/claude-config")
	if got := claudeDir("", "/home/sam"); got != "/srv/claude-config" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q", got)
	}
	if got := claudeDir("/opt/c", "/home/sam"); got != "/opt/c" {
		t.Errorf("setting wins = %q", got)
	}
}

func TestProjectKeys(t *testing.T) {
	k := projectKeys("/home/sam/projects/my.app_v2")
	if len(k) != 2 || k[0] != "-home-sam-projects-my.app_v2" || k[1] != "-home-sam-projects-my-app-v2" {
		t.Errorf("keys = %q", k)
	}
	// A session id that could climb out of the folder is never used.
	st := testStore(fixture)
	if p := st.transcriptPath(&Session{ID: "../../etc/passwd", CWD: "/home/sam/projects/demo"}); p != "" {
		t.Errorf("path = %q", p)
	}
}

// In Footman's sandbox the processes cannot be seen, so a session counts as
// running until its file and its recorded times are older than staleAfter.
func TestSessionsWithoutProcessesUseAge(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(fixture, "sessions")
	ents, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "sessions", e.Name())
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, fixtureT, fixtureT); err != nil {
			t.Fatal(err)
		}
	}
	later := fixtureT.Add(staleAfter + time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "sessions", "1003.json"), later, later); err != nil {
		t.Fatal(err)
	}
	pidsAt := func(now time.Time) string {
		st := &store{dir: dir, staleAfter: staleAfter, now: func() time.Time { return now }}
		all, err := st.sessions()
		if err != nil {
			t.Fatal(err)
		}
		var pids []int
		for _, s := range all {
			pids = append(pids, s.PID)
		}
		return fmtInts(pids)
	}
	// Five minutes on, the ended 1002 cannot be told from the others.
	if got := pidsAt(testNow); !strings.Contains(got, "1002") || !strings.Contains(got, "1001") {
		t.Errorf("soon after: %s, want every readable session", got)
	}
	// A day on, only the file that changed since is left.
	if got := pidsAt(later); got != "[1003]" {
		t.Errorf("a day on: %s, want [1003]", got)
	}
}

func TestLabelPrefersGivenNameThenTitleThenFolder(t *testing.T) {
	st := &store{dir: fixture, alive: livePIDs(1001, 1006, 1007), now: func() time.Time { return testNow }}
	all, err := st.sessions()
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for _, s := range all {
		st.enrich(s)
		got[s.PID] = s.label()
	}
	want := map[int]string{
		1001: "footman",          // named by the owner
		1006: "Add a dark theme", // generated name ignored: the latest AI title, shortened
		1007: "scratch",          // generated name, no transcript: the folder
	}
	for pid, w := range want {
		if got[pid] != w {
			t.Errorf("label of %d = %q, want %q", pid, got[pid], w)
		}
	}
}

func TestLabelWithoutNameSourceKeepsTheName(t *testing.T) {
	s := &Session{Name: "old work", Title: "Something else", CWD: "/home/sam/projects/old"}
	if got := s.label(); got != "old work" {
		t.Errorf("label = %q", got)
	}
}

func TestTitleIsReadOnlyWhenTheTranscriptChanges(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "-home-sam-projects-demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(proj, "aaaaaaaa-1111-4111-8111-000000000009.jsonl")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"type":"ai-title","aiTitle":"First title"}` + "\n")
	st := &store{dir: dir}
	s := &Session{ID: "aaaaaaaa-1111-4111-8111-000000000009", CWD: "/home/sam/projects/demo"}
	st.enrich(s)
	if s.Title != "First title" {
		t.Fatalf("title = %q", s.Title)
	}
	// Same size, same mtime: the cached tail is used, the file is not read.
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	write(`{"type":"ai-title","aiTitle":"Other title"}` + "\n")
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	s2 := &Session{ID: s.ID, CWD: s.CWD}
	st.enrich(s2)
	if s2.Title != "First title" {
		t.Errorf("an unchanged file was read again: title = %q", s2.Title)
	}
	// A changed file is read again.
	write(`{"type":"ai-title","aiTitle":"Second title"}` + "\n")
	later := fi.ModTime().Add(time.Minute)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	s3 := &Session{ID: s.ID, CWD: s.CWD}
	st.enrich(s3)
	if s3.Title != "Second title" {
		t.Errorf("title after a change = %q", s3.Title)
	}
	// A title that is no longer in the window is kept.
	write(`{"type":"user","message":{"role":"user","content":"hi"}}` + "\n")
	if err := os.Chtimes(p, later.Add(time.Minute), later.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	s4 := &Session{ID: s.ID, CWD: s.CWD}
	st.enrich(s4)
	if s4.Title != "Second title" {
		t.Errorf("title lost: %q", s4.Title)
	}
}

func TestSpeakableTitleDoesNotEndOnADanglingWord(t *testing.T) {
	for in, want := range map[string]string{
		"Add a dark theme to the settings page": "Add a dark theme",
		"Fix the flaky follow-up test in core":  "Fix the flaky follow-up test",
		"Short title.":                          "Short title",
		"Review the PR for the sandbox plugin":  "Review the PR for the sandbox",
	} {
		if got := speakableTitle(in); got != want {
			t.Errorf("speakableTitle(%q) = %q, want %q", in, got, want)
		}
	}
}
