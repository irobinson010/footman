package handsfree_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestParseFiles(t *testing.T) {
	type c = handsfree.FileCommand
	cases := []struct {
		in   string
		want c
	}{
		{"open my budget spreadsheet", c{Op: handsfree.FileOpen, Query: "budget", Kinds: []string{"spreadsheet"}}},
		{"Open the budget spreadsheet.", c{Op: handsfree.FileOpen, Query: "budget", Kinds: []string{"spreadsheet"}}},
		{"open notes dot text", c{Op: handsfree.FileOpen, Query: "notes", Ext: "txt"}},
		{"open invoice dot p d f", c{Op: handsfree.FileOpen, Query: "invoice", Ext: "pdf"}},
		{"open invoice.pdf", c{Op: handsfree.FileOpen, Query: "invoice", Ext: "pdf"}},
		{"open the file called invoice", c{Op: handsfree.FileOpen, Query: "invoice", Kinds: nil}},
		{"open the pdf named tax return", c{Op: handsfree.FileOpen, Query: "tax return", Kinds: []string{"pdf"}}},
		{"open my tax return text file", c{Op: handsfree.FileOpen, Query: "tax return", Kinds: []string{"text"}}},
		{"open the meeting notes document", c{Op: handsfree.FileOpen, Query: "meeting notes", Kinds: []string{"document"}}},
		{"find the file called invoice", c{Op: handsfree.FileFind, Query: "invoice"}},
		{"find my budget spreadsheet", c{Op: handsfree.FileFind, Query: "budget", Kinds: []string{"spreadsheet"}}},
		{"search for the file invoice", c{Op: handsfree.FileFind, Query: "invoice"}},
		{"where is my budget spreadsheet", c{Op: handsfree.FileFind, Query: "budget", Kinds: []string{"spreadsheet"}}},
		{"open the last PDF I downloaded", c{Op: handsfree.FileOpenLast, Kinds: []string{"pdf"}, Via: "downloaded"}},
		{"open the latest file I edited", c{Op: handsfree.FileOpenLast, Via: "edited"}},
		{"open the last file I just edited", c{Op: handsfree.FileOpenLast, Via: "edited"}},
		{"open my latest download", c{Op: handsfree.FileOpenLast, Via: "downloaded"}},
		{"open the most recent spreadsheet that I opened", c{Op: handsfree.FileOpenLast, Kinds: []string{"spreadsheet"}, Via: "opened"}},
		{"open the newest pdf in downloads", c{Op: handsfree.FileOpenLast, Kinds: []string{"pdf"}, Via: "downloaded"}},
		{"show recent files", c{Op: handsfree.FileRecent}},
		{"show me my recent files", c{Op: handsfree.FileRecent}},
		{"what files did I open recently", c{Op: handsfree.FileRecent}},
		{"show recent PDFs", c{Op: handsfree.FileRecent, Kinds: []string{"pdf"}}},
		{"open the Downloads folder", c{Op: handsfree.FileFolder, Query: "downloads"}},
		{"open my documents folder", c{Op: handsfree.FileFolder, Query: "documents"}},
		{"show the pictures folder", c{Op: handsfree.FileFolder, Query: "pictures"}},
		{"go to the downloads folder", c{Op: handsfree.FileFolder, Query: "downloads"}},
		{"open the folder called projects", c{Op: handsfree.FileFolder, Query: "projects"}},
	}
	for _, tc := range cases {
		got, ok := handsfree.ParseFiles(tc.in)
		if !ok || got.Op != tc.want.Op || got.Query != tc.want.Query || got.Ext != tc.want.Ext ||
			got.Via != tc.want.Via || !slices.Equal(got.Kinds, tc.want.Kinds) {
			t.Errorf("ParseFiles(%q) = %+v, %v; want %+v", tc.in, got, ok, tc.want)
		}
	}
	// Not file commands: left to the launcher rules, text editing and the AI.
	for _, in := range []string{
		"open Brave", "open the browser", "open my documents", "open the spreadsheet", "open the file menu",
		"open that file", "open the first one", "open it", "find brown", "find the word brown", "go to the end",
		"go to sleep", "go to Konsole", "show windows", "show me the news", "open the last tab", "open the last one",
		"open the last window", "open youtube", "open the pdf viewer", "open notes", "search for pizza",
		"open the file", "open file", "show my notes", "go to the next folder",
	} {
		if c, ok := handsfree.ParseFiles(in); ok {
			t.Errorf("ParseFiles(%q) matched: %+v", in, c)
		}
	}
}

func fe(path string, mod time.Time) platform.FileEntry {
	return platform.FileEntry{Path: path, Modified: mod}
}

func TestMatchFiles(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	es := []platform.FileEntry{
		fe("/h/Documents/Budget.ods", now),
		fe("/h/Documents/budget_2024.xlsx", now.Add(-time.Hour)),
		fe("/h/Documents/budget report.pdf", now.Add(-2*time.Hour)),
		fe("/h/Documents/Meeting-Notes.txt", now),
		fe("/h/Documents/MeetingNotes2023.md", now),
		fe("/h/Downloads/invoice 2024.pdf", now),
		fe("/h/Downloads/Taxes_2023_final.pdf", now),
		{Path: "/h/Documents/projects", Dir: true},
	}
	names := func(r []handsfree.FileRank) string {
		var s []string
		for _, x := range r {
			s = append(s, handsfree.FileName(x.Entry.Path))
		}
		return strings.Join(s, "|")
	}
	cases := []struct {
		name string
		cmd  handsfree.FileCommand
		want string
	}{
		{"kind narrows to sheets", handsfree.FileCommand{Query: "budget", Kinds: []string{"spreadsheet"}}, "Budget.ods|budget_2024.xlsx"},
		{"no kind finds all three", handsfree.FileCommand{Query: "budget"}, "Budget.ods|budget_2024.xlsx|budget report.pdf"},
		{"pdf kind", handsfree.FileCommand{Query: "budget", Kinds: []string{"pdf"}}, "budget report.pdf"},
		{"explicit extension", handsfree.FileCommand{Query: "meeting notes", Ext: "txt"}, "Meeting-Notes.txt"},
		{"text kind is txt and md", handsfree.FileCommand{Query: "meeting notes", Kinds: []string{"text"}}, "Meeting-Notes.txt|MeetingNotes2023.md"},
		{"camel case and punctuation split", handsfree.FileCommand{Query: "meeting notes", Kinds: []string{"document"}}, "Meeting-Notes.txt|MeetingNotes2023.md"},
		{"spoken number", handsfree.FileCommand{Query: "invoice twenty twenty four"}, "invoice 2024.pdf"},
		{"digits", handsfree.FileCommand{Query: "invoice 2024"}, "invoice 2024.pdf"},
		{"underscores", handsfree.FileCommand{Query: "taxes final"}, "Taxes_2023_final.pdf"},
		{"speech near miss", handsfree.FileCommand{Query: "invoyce"}, "invoice 2024.pdf"},
		{"nothing", handsfree.FileCommand{Query: "zebra"}, ""},
	}
	for _, tc := range cases {
		if got := names(handsfree.MatchFiles(tc.cmd, es, nil, false)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// A recently used file comes first among equals.
	got := names(handsfree.MatchFiles(handsfree.FileCommand{Query: "budget"}, es, []string{"/h/Documents/budget report.pdf"}, false))
	if !strings.HasPrefix(got, "budget report.pdf") {
		t.Errorf("recent first: %q", got)
	}
	// Folders only with folders set.
	if got := names(handsfree.MatchFiles(handsfree.FileCommand{Query: "projects"}, es, nil, true)); got != "projects" {
		t.Errorf("folder: %q", got)
	}
	if got := names(handsfree.MatchFiles(handsfree.FileCommand{Query: "projects"}, es, nil, false)); got != "" {
		t.Errorf("file search found a folder: %q", got)
	}
	// Stricter tiers hide weaker ones: the exact word beats a longer word.
	more := append(es, fe("/h/Documents/budgetary.txt", now))
	if got := names(handsfree.MatchFiles(handsfree.FileCommand{Query: "budget"}, more, nil, false)); strings.Contains(got, "budgetary") {
		t.Errorf("weak match shown with exact ones: %q", got)
	}
}

func TestIsProgram(t *testing.T) {
	for _, p := range []string{"/h/a.sh", "/h/a.PY", "/h/a.desktop", "/h/setup.exe", "/h/App.AppImage", "/h/a.jar"} {
		if !handsfree.IsProgram(platform.FileEntry{Path: p}) {
			t.Errorf("%s should be a program", p)
		}
	}
	if !handsfree.IsProgram(platform.FileEntry{Path: "/h/tool", Exec: true}) {
		t.Error("an executable file should be a program")
	}
	for _, p := range []string{"/h/a.pdf", "/h/a.txt", "/h/notes"} {
		if handsfree.IsProgram(platform.FileEntry{Path: p}) {
			t.Errorf("%s should not be a program", p)
		}
	}
}

type fileRig struct {
	t   *testing.T
	p   *fake.Platform
	e   *handsfree.FileEngine
	cfg handsfree.FilesConfig
	now time.Time
}

func newFileRig(t *testing.T) *fileRig {
	t.Helper()
	p, err := fake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p.Files().Folders = map[string]string{
		"home": "/h", "documents": "/h/Documents", "downloads": "/h/Downloads", "desktop": "/h/Desktop",
	}
	return &fileRig{t: t, p: p, e: handsfree.NewFileEngine(), now: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
}

func (r *fileRig) env() handsfree.FileEnv {
	return handsfree.FileEnv{Search: r.p, Launcher: r.p.Launcher(), Config: r.cfg, Now: func() time.Time { return r.now }}
}

func (r *fileRig) do(say string) handsfree.FileReply {
	r.t.Helper()
	cmd, ok := handsfree.ParseFiles(say)
	if !ok {
		r.t.Fatalf("%q did not parse", say)
	}
	rep, err := r.e.Do(context.Background(), r.env(), cmd)
	if err != nil {
		r.t.Fatalf("%q: %v", say, err)
	}
	return rep
}

func (r *fileRig) reply(say string) (handsfree.FileReply, bool) {
	r.t.Helper()
	rp, ok := handsfree.ParseReply(say)
	if !ok {
		r.t.Fatalf("%q is not a reply", say)
	}
	rep, ok, err := r.e.Answer(context.Background(), r.env(), rp)
	if err != nil {
		r.t.Fatal(err)
	}
	return rep, ok
}

func (r *fileRig) opened() []string {
	var out []string
	for _, o := range r.p.Launcher().(*fake.Launcher).Opened() {
		out = append(out, o.Kind+":"+o.Target)
	}
	return out
}

func TestFilesOpenUniqueAndTwo(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{
		fe("/h/Documents/budget.ods", r.now), fe("/h/Documents/notes.txt", r.now),
		fe("/h/Downloads/tax.pdf", r.now),
	}
	rep := r.do("open the budget spreadsheet")
	if rep.Refused || rep.Asks || !slices.Equal(r.opened(), []string{"file:/h/Documents/budget.ods"}) {
		t.Fatalf("one match should open: %+v %v", rep, r.opened())
	}
	if !rep.Private() || strings.Contains(rep.SafeText(), "budget") {
		t.Errorf("safe text carries a name: %q", rep.SafeText())
	}
	if r.e.ContextAt(r.now) != nil {
		t.Error("a context is open after a plain open")
	}

	// Two matches: listed, and "the second one" opens the second.
	r.p.Files().All = append(r.p.Files().All, fe("/h/Downloads/budget_2024.xlsx", r.now.Add(-time.Hour)))
	rep = r.do("open the budget spreadsheet")
	if !rep.Asks || rep.Matches != 2 || len(r.opened()) != 1 {
		t.Fatalf("two matches should ask: %+v", rep)
	}
	if !strings.Contains(rep.Say, "1, budget.ods in Documents") || !strings.Contains(rep.Say, "2, budget_2024.xlsx in Downloads") {
		t.Errorf("list = %q", rep.Say)
	}
	if strings.Contains(rep.SafeText(), "budget") || strings.Contains(rep.SafeText(), "/h/") {
		t.Errorf("safe text = %q", rep.SafeText())
	}
	ctx := r.e.ContextAt(r.now)
	if ctx == nil || ctx.Name() != "candidates" || !ctx.Accepts("the second one") || ctx.Accepts("yes") || !ctx.Accepts("cancel") {
		t.Fatalf("context = %+v", ctx)
	}
	rep, ok := r.reply("the second one")
	if !ok || rep.Refused || r.opened()[1] != "file:/h/Downloads/budget_2024.xlsx" {
		t.Fatalf("second one: %+v %v", rep, r.opened())
	}
	if r.e.ContextAt(r.now) != nil {
		t.Error("list still open after a pick")
	}
}

func TestFilesListExpiresCancelsAndBounds(t *testing.T) {
	r := newFileRig(t)
	for _, n := range []string{"a", "b", "c"} {
		r.p.Files().All = append(r.p.Files().All, fe("/h/Documents/report "+n+".pdf", r.now))
	}
	r.do("open my report pdf")
	if rep, _ := r.reply("the fifth one"); !rep.Refused || !rep.Asks {
		t.Errorf("out of range: %+v", rep)
	}
	if rep, ok := r.reply("cancel"); !ok || rep.Say != "Okay." || len(r.opened()) != 0 || r.e.ContextAt(r.now) != nil {
		t.Errorf("cancel: %+v %v", rep, r.opened())
	}
	r.do("open my report pdf")
	r.now = r.now.Add(handsfree.DefaultPendingTTL + time.Second)
	if r.e.ContextAt(r.now) != nil {
		t.Error("list should expire")
	}
	if _, ok := r.reply("the first one"); ok {
		t.Error("an expired list answered")
	}
	r.do("open my report pdf")
	r.e.Reset()
	if _, ok := r.reply("the first one"); ok {
		t.Error("a reset list answered")
	}
}

func TestFilesNotFound(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{fe("/h/Documents/notes.txt", r.now)}
	rep := r.do("open my zebra spreadsheet")
	if !rep.Refused || len(r.opened()) != 0 || strings.Contains(rep.SafeText(), "zebra") {
		t.Errorf("rep = %+v", rep)
	}
}

func TestFilesFindDoesNotOpen(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{fe("/h/Documents/invoice.pdf", r.now)}
	rep := r.do("find the file called invoice")
	if !rep.Asks || len(r.opened()) != 0 || rep.Names[0] != "invoice.pdf" {
		t.Fatalf("find one: %+v", rep)
	}
	if rep, ok := r.reply("yes"); !ok || rep.Refused || len(r.opened()) != 1 {
		t.Errorf("yes should open the found file: %+v %v", rep, r.opened())
	}
	for _, n := range rep.Names {
		if strings.Contains(n, "/") {
			t.Errorf("name %q has a path", n)
		}
	}
}

func TestFilesRefusesPrograms(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{
		fe("/h/Downloads/install.sh", r.now),
		{Path: "/h/Downloads/tool", Exec: true, Modified: r.now},
		fe("/h/Downloads/readme.txt", r.now),
	}
	for _, say := range []string{"open install dot s h", "open the file called tool"} {
		rep := r.do(say)
		if !rep.Refused || len(r.opened()) != 0 || !strings.Contains(rep.Say, "program or script") {
			t.Errorf("%q: %+v", say, rep)
		}
	}
	// A program is skipped when choosing the last file.
	r.p.Files().All = append(r.p.Files().All, fe("/h/Downloads/newer.sh", r.now.Add(time.Hour)))
	r.do("open the last file I downloaded")
	if got := r.opened(); len(got) != 1 || got[0] != "file:/h/Downloads/readme.txt" {
		t.Errorf("opened %v", got)
	}
}

func TestFilesOpenLast(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{
		fe("/h/Downloads/old.pdf", r.now.Add(-48*time.Hour)),
		fe("/h/Downloads/new.pdf", r.now.Add(-time.Hour)),
		fe("/h/Documents/newest.pdf", r.now),
		fe("/h/Downloads/photo.png", r.now),
	}
	r.do("open the last PDF I downloaded")
	if got := r.opened(); got[0] != "file:/h/Downloads/new.pdf" {
		t.Errorf("downloaded: %v", got)
	}
	r.do("open the latest pdf I edited")
	if got := r.opened(); got[1] != "file:/h/Documents/newest.pdf" {
		t.Errorf("edited: %v", got)
	}
	// "opened" follows the desktop's recent list, not modification time.
	r.p.Files().Recent = []platform.FileEntry{fe("/h/Downloads/old.pdf", r.now.Add(-48*time.Hour))}
	r.do("open the most recent pdf I opened")
	if got := r.opened(); got[2] != "file:/h/Downloads/old.pdf" {
		t.Errorf("opened: %v", got)
	}
	r.p.Files().All = nil
	r.p.Files().Recent = nil
	if rep := r.do("open the last PDF I downloaded"); !rep.Refused {
		t.Errorf("nothing found: %+v", rep)
	}
}

func TestFilesRecent(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().Recent = []platform.FileEntry{
		fe("/h/Documents/a.pdf", r.now), fe("/h/Documents/b.ods", r.now), fe("/h/Documents/run.sh", r.now),
		fe("/tmp/outside.pdf", r.now), fe("/h/Documents/node_modules/x.pdf", r.now),
	}
	r.cfg.Exclude = []string{"node_modules"}
	rep := r.do("show recent files")
	if !rep.Asks || rep.Matches != 2 || !strings.Contains(rep.Say, "a.pdf") || strings.Contains(rep.Say, "run.sh") ||
		strings.Contains(rep.Say, "x.pdf") {
		t.Errorf("recent = %+v", rep)
	}
	// /tmp is outside home and the roots.
	if strings.Contains(rep.Say, "outside") {
		t.Errorf("recent offered a file outside the user's folders: %q", rep.Say)
	}
	if rep := r.do("show recent PDFs"); rep.Matches != 1 {
		t.Errorf("pdfs = %+v", rep)
	}
	if rep, ok := r.reply("yes"); !ok || rep.Refused || r.opened()[0] != "file:/h/Documents/a.pdf" {
		t.Errorf("first: %+v %v", rep, r.opened())
	}
}

func TestFilesFolder(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().All = []platform.FileEntry{
		{Path: "/h/Documents/projects", Dir: true},
		{Path: "/h/Documents/old projects", Dir: true},
		{Path: "/h/Desktop/photos 2024", Dir: true},
	}
	r.p.Files().Folders["pictures"] = "/h/Pictures"
	r.do("open the Downloads folder")
	r.do("open the pictures folder")
	r.do("open the photos 2024 folder")
	want := []string{"file:/h/Downloads", "file:/h/Pictures", "file:/h/Desktop/photos 2024"}
	if got := r.opened(); !slices.Equal(got, want) {
		t.Errorf("opened %v, want %v", got, want)
	}
	if rep := r.do("open the projects folder"); !rep.Asks || rep.Matches != 2 {
		t.Errorf("two folders: %+v", rep)
	}
	if rep := r.do("open the zebra folder"); !rep.Refused {
		t.Errorf("no folder: %+v", rep)
	}
}

func TestFilesBudgetsAndRoots(t *testing.T) {
	r := newFileRig(t)
	r.cfg = handsfree.FilesConfig{ExtraRoots: []string{"/data/work", "relative"}, Exclude: []string{"build", "*.cache"}, Timeout: time.Second, MaxEntries: 3}
	r.p.Files().All = []platform.FileEntry{
		fe("/h/Documents/a.pdf", r.now), fe("/data/work/b.pdf", r.now), fe("/h/Documents/build/c.pdf", r.now),
		fe("/h/Documents/x.cache/d.pdf", r.now), fe("/elsewhere/e.pdf", r.now), fe("/h/Documents/f.pdf", r.now),
	}
	r.do("find the pdf called a")
	scans := r.p.Files().Scans
	if len(scans) != 1 {
		t.Fatalf("scans = %d", len(scans))
	}
	sc := scans[0]
	if sc.Timeout != time.Second || sc.MaxEntries != 3 || !slices.Equal(sc.Exclude, r.cfg.Exclude) {
		t.Errorf("scan = %+v", sc)
	}
	if !slices.Contains(sc.Roots, "/data/work") || !slices.Contains(sc.Roots, "/h/Documents") || slices.Contains(sc.Roots, "relative") {
		t.Errorf("roots = %v", sc.Roots)
	}
	// Excluded and out-of-root files are never offered, even if the platform
	// returned them (the fake ignores the roots).
	r.cfg.MaxEntries = 0
	for _, say := range []string{"find the pdf called c", "find the pdf called d", "find the pdf called e"} {
		if rep := r.do(say); !rep.Refused {
			t.Errorf("%q found %+v", say, rep)
		}
	}
	if rep := r.do("find the pdf called b"); rep.Matches == 0 {
		t.Errorf("extra root not searched: %+v", rep)
	}
}

func TestFilesUsesIndexThenWalk(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().Index = []platform.FileEntry{fe("/h/Documents/ledger.ods", r.now)}
	r.p.Files().All = []platform.FileEntry{fe("/h/Documents/ledger.ods", r.now), fe("/h/Documents/legder fix.ods", r.now)}
	r.do("open the ledger spreadsheet")
	if len(r.p.Files().Scans) != 0 || len(r.opened()) != 1 {
		t.Errorf("index hit should skip the walk: scans=%d opened=%v", len(r.p.Files().Scans), r.opened())
	}
	// The index has nothing: the walk runs, with a fuzzy name.
	r.p.Files().Index = []platform.FileEntry{}
	r.do("open the legder fix spreadsheet")
	if len(r.p.Files().Scans) != 1 || len(r.opened()) != 2 {
		t.Errorf("walk fallback: scans=%d opened=%v", len(r.p.Files().Scans), r.opened())
	}
}

func TestFilesPlatformErrors(t *testing.T) {
	r := newFileRig(t)
	r.p.Files().Err = fmt.Errorf("files: %w", platform.ErrUnsupported)
	if rep := r.do("open my budget spreadsheet"); !rep.Refused || !strings.Contains(rep.Say, "can't") {
		t.Errorf("unsupported: %+v", rep)
	}
	r.p.Files().Err = errors.New("disk on fire")
	cmd, _ := handsfree.ParseFiles("open my budget spreadsheet")
	if _, err := r.e.Do(context.Background(), r.env(), cmd); err == nil {
		t.Error("an unexpected error should surface")
	}
	// A file that vanished before it was opened.
	r.p.Files().Err = nil
	r.p.Files().All = []platform.FileEntry{fe("/h/Documents/budget.ods", r.now)}
	r.do("open my budget spreadsheet")
	if len(r.opened()) != 1 {
		t.Fatal("setup")
	}
	r.p.Files().All = []platform.FileEntry{fe("/h/Documents/budget.ods", r.now), fe("/h/Documents/budget 2.ods", r.now)}
	r.do("open my budget spreadsheet")
	r.p.Files().All = nil
	if rep, ok := r.reply("the first one"); !ok || !rep.Refused || !strings.Contains(rep.Say, "gone") {
		t.Errorf("vanished: %+v", rep)
	}
}
