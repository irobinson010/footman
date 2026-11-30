package handsfree

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// FilesConfig is the settings of file search (config files.*).
type FilesConfig struct {
	// ExtraRoots are folders searched besides the default user folders.
	ExtraRoots []string
	// Exclude are folder names (or globs) and absolute folders never entered
	// and never offered.
	Exclude []string
	// Timeout and MaxEntries bound one walk; zero means the platform's
	// default.
	Timeout    time.Duration
	MaxEntries int
}

// FileEnv is what the file engine needs for one command.
type FileEnv struct {
	Search   platform.FileSearch
	Launcher platform.Launcher
	Config   FilesConfig
	// Now is the clock; nil means time.Now. TTL is how long a candidate list
	// stays open; 0 means DefaultPendingTTL.
	Now func() time.Time
	TTL time.Duration
}

func (e FileEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e FileEnv) ttl() time.Duration {
	if e.TTL > 0 {
		return e.TTL
	}
	return DefaultPendingTTL
}

// FileReply is what to say, and what the result means. File names are
// personal: Say may carry them and is kept out of logs and events, Safe is
// the same without names.
type FileReply struct {
	Say string
	// Safe is Say without file names or paths: what is logged and, with
	// Names, what the AI tools return. Empty means Say is already safe.
	Safe    string
	Refused bool
	Asks    bool
	// Matches is the number of files a name matched.
	Matches int
	// Names are the matched file names, no folders, for the AI tools.
	Names []string
}

// Private reports whether Say must stay out of logs.
func (r FileReply) Private() bool { return r.Safe != "" }

// SafeText is the reply with no names.
func (r FileReply) SafeText() string {
	if r.Safe != "" {
		return r.Safe
	}
	return r.Say
}

func refuseFile(say string) FileReply { return FileReply{Say: say, Refused: true} }

type fileKind int

const (
	filePick    fileKind = iota + 1 // a list of files to pick from
	fileConfirm                     // "open it?" waiting for yes
)

type filePending struct {
	kind  fileKind
	paths []string
	exp   time.Time
}

// FileEngine runs file commands. Its only state is the open candidate list,
// which is a follow-up context (#120).
type FileEngine struct {
	doMu sync.Mutex
	mu   sync.Mutex
	pend *filePending
}

// NewFileEngine returns an engine with nothing open.
func NewFileEngine() *FileEngine { return &FileEngine{} }

type fileContext struct {
	kind fileKind
	exp  time.Time
}

func (c fileContext) Name() string {
	if c.kind == fileConfirm {
		return "confirm"
	}
	return "candidates"
}
func (c fileContext) Expires() time.Time { return c.exp }
func (c fileContext) Accepts(text string) bool {
	r, ok := ParseReply(text)
	return ok && fileReplyOK(c.kind, r)
}

func fileReplyOK(k fileKind, r Reply) bool {
	switch r.Kind {
	case ReplyCancel, ReplyNo:
		return true
	case ReplyYes:
		return k == fileConfirm
	case ReplyNth, ReplyLast, ReplyNext, ReplyPrevious:
		return k == filePick
	}
	return false
}

// Context returns the open follow-up context, or nil.
func (e *FileEngine) Context() FollowContext { return e.ContextAt(time.Now()) }

// ContextAt is Context at a given time.
func (e *FileEngine) ContextAt(now time.Time) FollowContext {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pend == nil || now.After(e.pend.exp) {
		return nil
	}
	return fileContext{kind: e.pend.kind, exp: e.pend.exp}
}

// Reset closes the open list (the break-glass stop).
func (e *FileEngine) Reset() {
	e.mu.Lock()
	e.pend = nil
	e.mu.Unlock()
}

func (e *FileEngine) setPending(p *filePending) {
	e.mu.Lock()
	e.pend = p
	e.mu.Unlock()
}

func (e *FileEngine) take(now time.Time) *filePending {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pend
	if p != nil && now.After(p.exp) {
		e.pend = nil
		return nil
	}
	return p
}

// fileFailure turns a platform error into a spoken refusal where it is one.
// Errors never carry a name or a path.
func fileFailure(err error) (FileReply, error) {
	switch {
	case errors.Is(err, platform.ErrUnsupported):
		return refuseFile("This system can't search files yet."), nil
	case errors.Is(err, platform.ErrNotFound):
		return refuseFile("That file is gone."), nil
	}
	return FileReply{}, err
}

const (
	// maxFileListed is how many candidates are read aloud; maxFileKept how
	// many can be picked by number.
	maxFileListed = 5
	maxFileKept   = 9
	// recentWanted is how many recent files are asked of the platform.
	recentWanted = 100
)

// Do runs one command. A refusal is a FileReply with Refused set and a nil
// error; the error is for failures of the system itself.
func (e *FileEngine) Do(ctx context.Context, env FileEnv, cmd FileCommand) (FileReply, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	e.setPending(nil)
	if env.Search == nil || env.Launcher == nil {
		return refuseFile("This system can't search files yet."), nil
	}
	s, err := newFileScope(ctx, env)
	if err != nil {
		return fileFailure(err)
	}
	switch cmd.Op {
	case FileOpen, FileFind:
		return e.doName(ctx, env, s, cmd)
	case FileOpenLast:
		return e.doLast(ctx, env, s, cmd)
	case FileRecent:
		return e.doRecent(ctx, env, s, cmd), nil
	case FileFolder:
		return e.doFolder(ctx, env, s, cmd)
	}
	return FileReply{}, fmt.Errorf("file command %d: unknown", cmd.Op)
}

// fileScope is where a command may look: the user's folders and the extras,
// minus the exclusions.
type fileScope struct {
	folders map[string]string
	roots   []string
	home    string
	exclude []string
}

func newFileScope(ctx context.Context, env FileEnv) (*fileScope, error) {
	folders, err := env.Search.FileFolders(ctx)
	if err != nil {
		return nil, err
	}
	s := &fileScope{folders: folders, home: folders["home"], exclude: env.Config.Exclude}
	for _, k := range []string{"documents", "downloads", "desktop", "pictures", "music", "videos"} {
		if d := folders[k]; d != "" {
			s.roots = append(s.roots, d)
		}
	}
	for _, r := range env.Config.ExtraRoots {
		if filepath.IsAbs(r) {
			s.roots = append(s.roots, filepath.Clean(r))
		}
	}
	slices.Sort(s.roots)
	s.roots = slices.Compact(s.roots)
	return s, nil
}

// allowed says whether a path may be offered: inside a root (or, for recent
// files, the home folder) and not excluded.
func (s *fileScope) allowed(path string, orHome bool) bool {
	ok := slices.ContainsFunc(s.roots, func(r string) bool { return path == r || under(path, r) })
	if !ok && orHome && s.home != "" {
		ok = under(path, s.home)
	}
	return ok && !excludedPath(path, s.exclude, append(slices.Clone(s.roots), s.home))
}

func (s *fileScope) filter(es []platform.FileEntry, orHome bool) []platform.FileEntry {
	out := es[:0:0]
	for _, e := range es {
		if s.allowed(e.Path, orHome) {
			out = append(out, e)
		}
	}
	return out
}

// recent returns the recently used files, newest first, that may be offered.
func (s *fileScope) recent(ctx context.Context, env FileEnv) ([]platform.FileEntry, error) {
	rs, err := env.Search.RecentFiles(ctx, recentWanted)
	if err != nil {
		return nil, err
	}
	return s.filter(rs, true), nil
}

func (s *fileScope) walk(ctx context.Context, env FileEnv) ([]platform.FileEntry, error) {
	l, err := env.Search.ListFiles(ctx, platform.FileScan{
		Roots: s.roots, Exclude: s.exclude, Timeout: env.Config.Timeout, MaxEntries: env.Config.MaxEntries,
	})
	if err != nil {
		return nil, err
	}
	return s.filter(l.Entries, false), nil
}

func paths(es []platform.FileEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Path
	}
	return out
}

// find matches a name: the desktop's index first when it has one and finds
// something, else a bounded walk. Recently used files join either way.
func (s *fileScope) find(ctx context.Context, env FileEnv, cmd FileCommand, folders bool) ([]FileRank, error) {
	recent, err := s.recent(ctx, env)
	if err != nil {
		return nil, err
	}
	rp := paths(recent)
	if words := QueryWords(cmd.Query); len(words) > 0 && !folders {
		idx, err := env.Search.LookupFiles(ctx, words, 100)
		if err != nil && !errors.Is(err, platform.ErrUnsupported) {
			return nil, err
		}
		if m := MatchFiles(cmd, append(s.filter(idx, false), recent...), rp, false); len(m) > 0 {
			return m, nil
		}
	}
	walked, err := s.walk(ctx, env)
	if err != nil {
		return nil, err
	}
	return MatchFiles(cmd, append(walked, recent...), rp, folders), nil
}

func folderLabel(path string) string {
	d := filepath.Base(filepath.Dir(path))
	if d == "." || d == string(filepath.Separator) {
		return ""
	}
	return d
}

func (e *FileEngine) doName(ctx context.Context, env FileEnv, s *fileScope, cmd FileCommand) (FileReply, error) {
	ranks, err := s.find(ctx, env, cmd, false)
	if err != nil {
		return fileFailure(err)
	}
	var es []platform.FileEntry
	for _, r := range ranks {
		es = append(es, r.Entry)
	}
	if len(es) == 0 {
		return FileReply{
			Say:     "I couldn't find a file called " + cmd.Query + ".",
			Safe:    "No file matched.",
			Refused: true,
		}, nil
	}
	if len(es) == 1 && cmd.Op == FileOpen {
		return e.open(ctx, env, es[0].Path)
	}
	return e.ask(env, es), nil
}

// ask opens a candidate list and reads it. With one candidate, asks whether
// to open it. Names are spoken; the safe text has only the count.
func (e *FileEngine) ask(env FileEnv, es []platform.FileEntry) FileReply {
	p := &filePending{kind: filePick, exp: env.now().Add(env.ttl())}
	var say strings.Builder
	names := make([]string, 0, len(es))
	for _, x := range es {
		names = append(names, FileName(x.Path))
	}
	if len(es) == 1 {
		p.kind, p.paths = fileConfirm, []string{es[0].Path}
		say.WriteString("Found " + names[0])
		if l := folderLabel(es[0].Path); l != "" {
			say.WriteString(" in " + l)
		}
		say.WriteString(". Open it?")
		e.setPending(p)
		return FileReply{Say: say.String(), Safe: "One file found; asked whether to open it.", Asks: true, Matches: 1, Names: names}
	}
	if len(es) > maxFileKept {
		es, names = es[:maxFileKept], names[:maxFileKept]
	}
	fmt.Fprintf(&say, "%d files match. ", len(es))
	for i, x := range es {
		p.paths = append(p.paths, x.Path)
		if i < maxFileListed {
			fmt.Fprintf(&say, "%d, %s", i+1, names[i])
			if l := folderLabel(x.Path); l != "" {
				say.WriteString(" in " + l)
			}
			say.WriteString(". ")
		}
	}
	say.WriteString("Which one?")
	e.setPending(p)
	return FileReply{
		Say:  say.String(),
		Safe: fmt.Sprintf("%d files match; asked the user which one.", len(es)), Asks: true, Matches: len(es), Names: names,
	}
}

// open opens one path with the default application, after checking it is
// still there and is not a program or script.
func (e *FileEngine) open(ctx context.Context, env FileEnv, path string) (FileReply, error) {
	fe, err := env.Search.StatFile(ctx, path)
	if err != nil {
		return fileFailure(err)
	}
	if IsProgram(fe) {
		return FileReply{
			Say:     "That is a program or script, so I won't open it. " + FileName(path),
			Safe:    "Refused: the file is a program or script.",
			Refused: true,
		}, nil
	}
	if err := env.Launcher.OpenFile(ctx, fe.Path); err != nil {
		if errors.Is(err, platform.ErrNotFound) {
			return refuseFile("That file is gone."), nil
		}
		return FileReply{}, err
	}
	what := "file"
	if fe.Dir {
		what = "folder"
	}
	return FileReply{Say: "Opening " + FileName(path) + ".", Safe: "Opened a " + what + ".", Matches: 1, Names: []string{FileName(path)}}, nil
}

func (e *FileEngine) doLast(ctx context.Context, env FileEnv, s *fileScope, cmd FileCommand) (FileReply, error) {
	recent, err := s.recent(ctx, env)
	if err != nil {
		return fileFailure(err)
	}
	notProgram := func(es []platform.FileEntry) []platform.FileEntry {
		return slices.DeleteFunc(slices.Clone(es), IsProgram)
	}
	var pick []platform.FileEntry
	if cmd.Via == "opened" {
		pick = NewestRecent(cmd, notProgram(recent))
	}
	if len(pick) == 0 {
		dir := ""
		if cmd.Via == "downloaded" {
			if dir = s.folders["downloads"]; dir == "" {
				return refuseFile("I can't find your Downloads folder."), nil
			}
		}
		walked, err := s.walk(ctx, env)
		if err != nil {
			return fileFailure(err)
		}
		pick = NewestFiles(cmd, notProgram(append(walked, recent...)), dir)
	}
	if len(pick) == 0 {
		return FileReply{Say: "I couldn't find one.", Refused: true}, nil
	}
	return e.open(ctx, env, pick[0].Path)
}

// NewestRecent keeps the recent files that fit the command's kinds and name,
// in the order the desktop lists them.
func NewestRecent(c FileCommand, recent []platform.FileEntry) []platform.FileEntry {
	exts := allowedExts(c)
	var out []platform.FileEntry
	for _, e := range recent {
		if e.Dir || (exts != nil && !exts[extOf(e.Path)]) {
			continue
		}
		if strings.TrimSpace(c.Query) != "" && nameTier(c.Query, FileName(e.Path)) == 0 {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (e *FileEngine) doRecent(ctx context.Context, env FileEnv, s *fileScope, cmd FileCommand) FileReply {
	recent, err := s.recent(ctx, env)
	if err != nil {
		r, _ := fileFailure(err)
		return r
	}
	es := NewestRecent(cmd, slices.DeleteFunc(slices.Clone(recent), IsProgram))
	if len(es) == 0 {
		return FileReply{Say: "No recent files.", Matches: 0}
	}
	if len(es) > maxFileKept {
		es = es[:maxFileKept]
	}
	r := e.ask(env, es)
	if len(es) > 1 {
		r.Say = strings.Replace(r.Say, fmt.Sprintf("%d files match. ", len(es)), "Recent files. ", 1)
		r.Safe = fmt.Sprintf("%d recent files listed.", len(es))
	}
	return r
}

func (e *FileEngine) doFolder(ctx context.Context, env FileEnv, s *fileScope, cmd FileCommand) (FileReply, error) {
	if k := KnownFolder(cmd.Query, s.folders); k != "" {
		return e.open(ctx, env, s.folders[k])
	}
	ranks, err := s.find(ctx, env, cmd, true)
	if err != nil {
		return fileFailure(err)
	}
	var es []platform.FileEntry
	for _, r := range ranks {
		es = append(es, r.Entry)
	}
	switch len(es) {
	case 0:
		return FileReply{Say: "I couldn't find a folder called " + cmd.Query + ".", Safe: "No folder matched.", Refused: true}, nil
	case 1:
		return e.open(ctx, env, es[0].Path)
	}
	return e.ask(env, es), nil
}

// Answer handles a reply to the open list or question. ok is false when
// nothing is open or the reply is not for it, so the words reach the other
// rules.
func (e *FileEngine) Answer(ctx context.Context, env FileEnv, r Reply) (FileReply, bool, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	p := e.take(env.now())
	if p == nil || !fileReplyOK(p.kind, r) {
		return FileReply{}, false, nil
	}
	if r.Kind == ReplyCancel || r.Kind == ReplyNo {
		e.setPending(nil)
		return FileReply{Say: "Okay."}, true, nil
	}
	if env.Search == nil || env.Launcher == nil {
		e.setPending(nil)
		return refuseFile("This system can't search files yet."), true, nil
	}
	if p.kind == fileConfirm {
		e.setPending(nil)
		rep, err := e.open(ctx, env, p.paths[0])
		return rep, true, err
	}
	var i int
	switch r.Kind {
	case ReplyNth:
		i = r.N - 1
	case ReplyLast:
		i = len(p.paths) - 1
	default:
		return FileReply{Say: "Say the first one, the second one, or cancel.", Asks: true}, true, nil
	}
	if i < 0 || i >= len(p.paths) {
		return FileReply{Say: fmt.Sprintf("There are only %d.", len(p.paths)), Refused: true, Asks: true}, true, nil
	}
	e.setPending(nil)
	rep, err := e.open(ctx, env, p.paths[i])
	return rep, true, err
}
