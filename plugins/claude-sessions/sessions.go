package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What Claude Code leaves on disk is not a documented format and changes
// between versions, so everything here is read defensively: unknown fields
// and values are ignored, a file that does not parse is skipped, and nothing
// is ever written. The plugin reads only <dir>/sessions/*.json and
// <dir>/projects/*/<id>.jsonl; it never opens the *.key files beside the
// session files, nor the messaging socket a session file names.

// staleAfter is how long a session file may go unchanged before it is taken
// for one left behind by a process that ended, when processes cannot be
// checked (in Footman's sandbox). A session waiting for its owner for longer
// than this is left out too; that is the cost of not seeing processes.
const staleAfter = 24 * time.Hour

// maxSessionFile bounds one sessions/<pid>.json; real ones are under 2 KiB.
const maxSessionFile = 64 << 10

// sessionFile is the part of sessions/<pid>.json the plugin reads.
type sessionFile struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	CWD             string `json:"cwd"`
	Name            string `json:"name"`
	NameSource      string `json:"nameSource"`
	Kind            string `json:"kind"`
	Entrypoint      string `json:"entrypoint"`
	Status          string `json:"status"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt"`
	UpdatedAt       int64  `json:"updatedAt"`
	StartedAt       int64  `json:"startedAt"`
	// ProcStart is the process start time as Claude Code recorded it (on
	// Linux, field 22 of /proc/<pid>/stat). It is a string in the versions
	// seen; a number is accepted too.
	ProcStart json.RawMessage `json:"procStart"`
}

// procStart returns ProcStart as text, or "" when it is missing or odd.
func (f *sessionFile) procStart() string {
	raw := strings.TrimSpace(string(f.ProcStart))
	if raw == "" || raw == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(f.ProcStart, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(f.ProcStart, &n) == nil {
		return n.String()
	}
	return ""
}

// State is what a session is doing, as far as the files tell.
type State int

const (
	StateUnknown State = iota
	StateWorking
	StateIdle
	StateWaiting // waiting for the owner: a question or a permission prompt
	StateShell
)

// spoken is the state as a short phrase: "working", "waiting for you".
func (s State) spoken() string {
	switch s {
	case StateWorking:
		return "working"
	case StateIdle:
		return "idle"
	case StateWaiting:
		return "waiting for you"
	case StateShell:
		return "in shell mode"
	}
	return "in an unknown state"
}

// waitingWords are status values that, should a version of Claude Code
// write them, mean the session waits for the owner. None has been seen yet
// (the values seen are busy, idle and shell); they are here so a newer
// version that adds one is understood rather than called unknown.
var waitingWords = []string{"wait", "input", "permission", "question", "approval", "attention", "blocked"}

// stateOf maps a status value to a State.
func stateOf(status string) State {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "busy", "working", "running":
		return StateWorking
	case "idle", "ready", "done":
		return StateIdle
	case "shell":
		return StateShell
	}
	for _, w := range waitingWords {
		if strings.Contains(s, w) {
			return StateWaiting
		}
	}
	return StateUnknown
}

// Session is one running Claude Code session.
type Session struct {
	PID        int
	ID         string
	CWD        string
	Name       string
	NameSource string
	Status     string // the raw value, for logs only after cleaning
	State      State
	// StatusSince is when the status last changed (statusUpdatedAt).
	StatusSince time.Time
	// Active is the latest sign of life: the status change, the file's
	// updatedAt, or the transcript's modification time.
	Active  time.Time
	Started time.Time

	// From the transcript's tail, filled by enrich.
	Transcript string // its path, "" when not found
	Title      string // ai-title
	Branch     string
	PR         int
	LastText   string // the latest assistant text, raw
	Asking     bool   // the latest assistant turn ends in a question tool
}

// folder is the last element of the working folder: "demo" for
// /home/sam/projects/demo.
func (s *Session) folder() string {
	c := strings.TrimRight(filepath.ToSlash(s.CWD), "/")
	if i := strings.LastIndex(c, "/"); i >= 0 {
		c = c[i+1:]
	}
	return c
}

// maxTitleWords is how many words of an AI title are spoken.
const maxTitleWords = 6

// givenName is the session's name when the owner chose it. Claude Code
// also fills "name" itself with a label made from the folder
// ("personalprojects-ce"), marked by a nameSource other than "user"; that
// is not a name the owner would say. A file with no nameSource at all (an
// older version) keeps its name.
func (s *Session) givenName() string {
	if s.NameSource != "" && s.NameSource != "user" {
		return ""
	}
	return s.Name
}

// label is what a session is called aloud: the name the owner gave it, else
// its AI title (shortened for speech), else its folder.
func (s *Session) label() string {
	if l := speakableLabel(s.givenName()); l != "" {
		return l
	}
	if l := speakableTitle(s.Title); l != "" {
		return l
	}
	if l := speakableLabel(s.folder()); l != "" {
		return l
	}
	return "an unnamed session"
}

// speakableTitle is an AI title cut to maxTitleWords words, without the
// punctuation it may end in.
func speakableTitle(s string) string {
	s = speakableLabel(s)
	if w := strings.Fields(s); len(w) > maxTitleWords {
		w = w[:maxTitleWords]
		// A cut title should not end on a word that needs the next one
		// ("Add a dark theme to the").
		for len(w) > 1 && danglingWords[strings.ToLower(strings.TrimRight(w[len(w)-1], " .,;:!-"))] {
			w = w[:len(w)-1]
		}
		s = strings.Join(w, " ")
	}
	return strings.TrimRight(s, " .,;:!-")
}

// danglingWords are the words a shortened title is not left ending on.
var danglingWords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "of": true, "for": true, "and": true,
	"or": true, "in": true, "on": true, "with": true, "from": true, "into": true, "by": true,
	"at": true, "as": true, "is": true, "my": true, "our": true, "your": true, "this": true, "that": true,
}

// maxCachedTails bounds the transcript cache; sessions come and go, so it
// is emptied when it grows past this.
const maxCachedTails = 256

// speakableLabel cleans a name for speech: one line, no markup, at most
// eight words.
func speakableLabel(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case r < ' ' || r == 0x7f:
			return ' '
		case strings.ContainsRune("`*#<>[]{}|\\", r):
			return ' '
		}
		return r
	}, s)), " ")
	if w := strings.Fields(s); len(w) > 8 {
		s = strings.Join(w[:8], " ")
	}
	if len(s) > 80 {
		s = strings.TrimSpace(s[:80])
	}
	return s
}

// idRe is the shape of a session id: letters, digits and hyphens, so it can
// never climb out of the projects folder.
var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)

// store reads the Claude Code folder.
type store struct {
	dir string
	// alive reports whether the session's process still runs.
	alive func(pid int, procStart string) bool
	// staleAfter, when alive cannot be used (in Footman's sandbox, where
	// other processes are out of sight), leaves out a session whose file
	// and recorded times are all older than this.
	staleAfter time.Duration
	now        func() time.Time
	// skip says to leave a pid out (the plugin's own summary children).
	skip func(pid int) bool

	// tails remembers what was read from each transcript, so a poll does
	// not read it again until its size or modification time changes.
	mu    sync.Mutex
	tails map[string]cachedTail
}

// cachedTail is a transcript's tail and the file state it was read at.
type cachedTail struct {
	size  int64
	mtime time.Time
	tail  tail
}

func millisTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// sessions lists the running sessions, newest activity first. Files of
// processes that have ended are left out. A missing folder is no sessions.
func (st *store) sessions() ([]*Session, error) {
	dir := filepath.Join(st.dir, "sessions")
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []*Session
	for _, e := range ents {
		name := e.Name()
		// Only <pid>.json: never the *.key files or anything else here.
		if !strings.HasSuffix(name, ".json") || !e.Type().IsRegular() {
			continue
		}
		filePID, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
		if err != nil || filePID <= 0 {
			continue
		}
		f, ok := readSessionFile(filepath.Join(dir, name))
		if !ok {
			continue
		}
		pid := f.PID
		if pid <= 0 {
			pid = filePID
		}
		if st.skip != nil && st.skip(pid) {
			continue
		}
		if !idRe.MatchString(f.SessionID) || seen[f.SessionID] {
			continue
		}
		if st.alive != nil && !st.alive(pid, f.procStart()) {
			continue
		}
		s := &Session{
			PID: pid, ID: f.SessionID, CWD: f.CWD, Name: f.Name, NameSource: f.NameSource,
			Status: f.Status, State: stateOf(f.Status),
			StatusSince: millisTime(f.StatusUpdatedAt), Started: millisTime(f.StartedAt),
		}
		s.Active = latest(s.StatusSince, millisTime(f.UpdatedAt), s.Started)
		if st.staleAfter > 0 && st.now != nil {
			changed := s.Active
			if info, err := e.Info(); err == nil {
				changed = latest(changed, info.ModTime())
			}
			if st.now().Sub(changed) > st.staleAfter {
				continue
			}
		}
		seen[f.SessionID] = true
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Active.After(out[j].Active) })
	return out, nil
}

func latest(ts ...time.Time) time.Time {
	var t time.Time
	for _, x := range ts {
		if x.After(t) {
			t = x
		}
	}
	return t
}

// readSessionFile parses one session file; ok is false for anything that is
// not a small JSON object.
func readSessionFile(path string) (sessionFile, bool) {
	var f sessionFile
	fh, err := os.Open(path) //nolint:gosec // a sessions/<pid>.json under the configured folder
	if err != nil {
		return f, false
	}
	defer func() { _ = fh.Close() }()
	b, err := io.ReadAll(io.LimitReader(fh, maxSessionFile+1))
	if err != nil || len(b) > maxSessionFile {
		return f, false
	}
	if json.Unmarshal(b, &f) != nil {
		return f, false
	}
	return f, true
}

// projectKeys are the folder names Claude Code may have used for a working
// folder: every "/" turned into "-" (as seen), and every character that is
// not a letter or digit turned into "-" (as some versions do).
func projectKeys(cwd string) []string {
	a := strings.ReplaceAll(filepath.ToSlash(cwd), "/", "-")
	b := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, cwd)
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// transcriptPath finds a session's transcript, or "".
func (st *store) transcriptPath(s *Session) string {
	if !idRe.MatchString(s.ID) {
		return ""
	}
	projects := filepath.Join(st.dir, "projects")
	if s.CWD != "" {
		for _, k := range projectKeys(s.CWD) {
			if k == "" || strings.Contains(k, "..") || strings.ContainsAny(k, `/\`) {
				continue
			}
			p := filepath.Join(projects, k, s.ID+".jsonl")
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
				return p
			}
		}
	}
	// Another naming scheme: look for the id in any project folder.
	m, _ := filepath.Glob(filepath.Join(projects, "*", s.ID+".jsonl"))
	if len(m) > 0 {
		return m[0]
	}
	return ""
}

// enrich fills the session's transcript details from the transcript's tail.
func (st *store) enrich(s *Session) {
	p := st.transcriptPath(s)
	if p == "" {
		return
	}
	s.Transcript = p
	fi, err := os.Stat(p)
	if err != nil {
		return
	}
	s.Active = latest(s.Active, fi.ModTime())
	t, err := st.cachedTail(p, fi)
	if err != nil {
		return
	}
	s.Title, s.Branch, s.PR, s.LastText, s.Asking = t.Title, t.Branch, t.PR, t.LastText, t.Asking
	if s.Asking && s.State == StateWorking {
		s.State = StateWaiting
	}
}

// cachedTail returns the title and latest messages of a transcript, reading
// its tail only when the file's size or modification time differ from the
// last read. A re-read that finds no title (it scrolled out of the window)
// keeps the one found before.
func (st *store) cachedTail(path string, fi os.FileInfo) (tail, error) {
	st.mu.Lock()
	c, ok := st.tails[path]
	st.mu.Unlock()
	if ok && c.size == fi.Size() && c.mtime.Equal(fi.ModTime()) {
		return c.tail, nil
	}
	t, err := readTail(path, tailWant{title: true, last: true})
	if err != nil {
		return tail{}, err
	}
	if t.Title == "" && ok {
		t.Title = c.tail.Title
	}
	st.mu.Lock()
	if st.tails == nil || len(st.tails) >= maxCachedTails {
		st.tails = map[string]cachedTail{}
	}
	st.tails[path] = cachedTail{size: fi.Size(), mtime: fi.ModTime(), tail: t}
	st.mu.Unlock()
	return t, nil
}
