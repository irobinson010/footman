//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// filesHome is a temporary home folder: HOME and the XDG variables point into
// it, so nothing here reads the real one.
func filesHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return home
}

func touch(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func filesPlatform(run runFunc) *Platform { return &Platform{run: run} }

func relPaths(home string, es []platform.FileEntry) []string {
	var out []string
	for _, e := range es {
		r, _ := filepath.Rel(home, e.Path)
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

func TestFileFolders(t *testing.T) {
	home := filesHome(t)
	for _, d := range []string{"Documents", "Downloads", "Desktop", "Pictures", "Stuff"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	conf := `# comment
XDG_DOWNLOAD_DIR="$HOME/Stuff"
XDG_MUSIC_DIR="$HOME/Music"
`
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "user-dirs.dirs"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := filesPlatform(nil).FileFolders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m["home"] != home || m["downloads"] != filepath.Join(home, "Stuff") || m["documents"] != filepath.Join(home, "Documents") {
		t.Errorf("folders = %v", m)
	}
	if _, ok := m["music"]; ok {
		t.Error("a folder that does not exist is listed")
	}
	if _, ok := m["videos"]; ok {
		t.Error("a folder that does not exist is listed")
	}
}

func TestListFilesBoundsAndSkips(t *testing.T) {
	home := filesHome(t)
	docs := filepath.Join(home, "Documents")
	touch(t, filepath.Join(docs, "a.txt"), 0o644)
	touch(t, filepath.Join(docs, "sub", "b.txt"), 0o644)
	touch(t, filepath.Join(docs, ".hidden", "c.txt"), 0o644)
	touch(t, filepath.Join(docs, ".dot.txt"), 0o644)
	touch(t, filepath.Join(docs, "node_modules", "d.txt"), 0o644)
	touch(t, filepath.Join(docs, "x.cache", "e.txt"), 0o644)
	touch(t, filepath.Join(docs, "run.sh"), 0o755)
	touch(t, filepath.Join(home, "Downloads", "f.pdf"), 0o644)
	touch(t, filepath.Join(home, "elsewhere", "g.txt"), 0o644)
	if err := os.Symlink(filepath.Join(home, "elsewhere"), filepath.Join(docs, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(docs, "a.txt"), filepath.Join(docs, "alink.txt")); err != nil {
		t.Fatal(err)
	}
	p := filesPlatform(nil)

	// Default roots: the user folders that exist, and nothing else.
	l, err := p.ListFiles(context.Background(), platform.FileScan{Exclude: []string{"node_modules", "*.cache"}})
	if err != nil {
		t.Fatal(err)
	}
	got := relPaths(home, l.Entries)
	want := []string{"Documents/a.txt", "Documents/run.sh", "Documents/sub", "Documents/sub/b.txt", "Downloads/f.pdf"}
	if !slices.Equal(got, want) || l.Truncated {
		t.Errorf("entries = %v truncated=%v, want %v", got, l.Truncated, want)
	}
	for _, e := range l.Entries {
		if filepath.Base(e.Path) == "run.sh" && !e.Exec {
			t.Error("the execute bit is not reported")
		}
		if filepath.Base(e.Path) == "a.txt" && (e.Exec || e.Modified.IsZero()) {
			t.Errorf("a.txt = %+v", e)
		}
	}

	// An absolute exclusion and an explicit root.
	l, _ = p.ListFiles(context.Background(), platform.FileScan{Roots: []string{docs}, Exclude: []string{filepath.Join(docs, "sub")}})
	for _, e := range l.Entries {
		if strings.Contains(e.Path, "sub") {
			t.Errorf("excluded folder entered: %s", e.Path)
		}
	}

	// Entry budget.
	l, _ = p.ListFiles(context.Background(), platform.FileScan{Roots: []string{docs}, MaxEntries: 2})
	if len(l.Entries) != 2 || !l.Truncated {
		t.Errorf("entry budget: %d entries truncated=%v", len(l.Entries), l.Truncated)
	}

	// Depth budget: the root's own children are depth 1.
	touch(t, filepath.Join(docs, "d1", "d2", "d3", "deep.txt"), 0o644)
	l, _ = p.ListFiles(context.Background(), platform.FileScan{Roots: []string{docs}, MaxDepth: 2})
	for _, e := range l.Entries {
		if filepath.Base(e.Path) == "deep.txt" || filepath.Base(e.Path) == "d3" {
			t.Errorf("walk went past the depth limit: %s", e.Path)
		}
	}

	// Time budget: a cancelled context stops the walk, flagged truncated.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l, err = p.ListFiles(ctx, platform.FileScan{Roots: []string{docs}})
	if err != nil || !l.Truncated || len(l.Entries) != 0 {
		t.Errorf("cancelled walk: %d entries, truncated=%v, err=%v", len(l.Entries), l.Truncated, err)
	}
}

const sampleXbel = `<?xml version="1.0" encoding="UTF-8"?>
<xbel version="1.0" xmlns:bookmark="http://www.freedesktop.org/standards/desktop-bookmarks" xmlns:mime="http://www.freedesktop.org/standards/shared-mime-info">
  <bookmark href="file://@HOME@/Documents/old.pdf" added="2026-01-01T10:00:00Z" modified="2026-01-01T10:00:00Z" visited="2026-01-01T10:00:00Z">
    <info><metadata owner="http://freedesktop.org"><mime:mime-type type="application/pdf"/>
      <bookmark:applications><bookmark:application name="okular" exec="okular %u" modified="2026-01-01T10:00:00Z" count="1"/></bookmark:applications>
    </metadata></info>
  </bookmark>
  <bookmark href="file://@HOME@/Documents/new%20report.pdf" added="2026-03-01T10:00:00Z" modified="2026-03-01T10:00:00Z" visited="2026-03-01T10:00:00Z"/>
  <bookmark href="file://@HOME@/Documents/missing.pdf" modified="2026-04-01T10:00:00Z" visited="2026-04-01T10:00:00Z"/>
  <bookmark href="file://@HOME@/.config/secret.conf" modified="2026-04-02T10:00:00Z" visited="2026-04-02T10:00:00Z"/>
  <bookmark href="file://@HOME@/Documents" modified="2026-04-03T10:00:00Z" visited="2026-04-03T10:00:00Z"/>
  <bookmark href="https://example.com/page" modified="2026-04-04T10:00:00Z"/>
  <bookmark href="file://otherhost/share/x.pdf" modified="2026-04-04T10:00:00Z"/>
  <bookmark href="file://@HOME@/Documents/old.pdf" modified="2026-02-01T10:00:00Z" visited="2026-02-01T10:00:00Z"/>
</xbel>
`

func TestRecentFiles(t *testing.T) {
	home := filesHome(t)
	touch(t, filepath.Join(home, "Documents", "old.pdf"), 0o644)
	touch(t, filepath.Join(home, "Documents", "new report.pdf"), 0o644)
	touch(t, filepath.Join(home, ".config", "secret.conf"), 0o644)
	data := filepath.Join(home, ".local", "share")
	xbel := strings.ReplaceAll(sampleXbel, "@HOME@", home)
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "recently-used.xbel"), []byte(xbel), 0o644); err != nil {
		t.Fatal(err)
	}
	// KDE's own list: a .desktop file per document, newest by file time.
	touch(t, filepath.Join(home, "Documents", "kde.odt"), 0o644)
	kde := "[Desktop Entry]\nName=kde.odt\nType=Link\nURL=file://" + home + "/Documents/kde.odt\n"
	if err := os.MkdirAll(filepath.Join(data, "RecentDocuments"), 0o755); err != nil {
		t.Fatal(err)
	}
	kp := filepath.Join(data, "RecentDocuments", "kde.odt.desktop")
	if err := os.WriteFile(kp, []byte(kde), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(kp, future, future); err != nil {
		t.Fatal(err)
	}

	es, err := filesPlatform(nil).RecentFiles(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, filepath.Base(e.Path))
	}
	// Newest first; the 2026-02-01 visit of old.pdf is its newest; missing
	// files, folders, hidden files, URLs and other hosts are left out.
	want := []string{"kde.odt", "new report.pdf", "old.pdf"}
	if !slices.Equal(got, want) {
		t.Errorf("recent = %v, want %v", got, want)
	}
	if es, _ = filesPlatform(nil).RecentFiles(context.Background(), 2); len(es) != 2 {
		t.Errorf("max 2 gave %d", len(es))
	}
	// No list at all is not an error.
	if err := os.Remove(filepath.Join(data, "recently-used.xbel")); err != nil {
		t.Fatal(err)
	}
	if es, err = filesPlatform(nil).RecentFiles(context.Background(), 0); err != nil || len(es) != 1 {
		t.Errorf("only KDE's list: %v %v", es, err)
	}
}

func TestLookupFilesBaloo(t *testing.T) {
	home := filesHome(t)
	touch(t, filepath.Join(home, "Documents", "budget.ods"), 0o644)
	touch(t, filepath.Join(home, ".cache", "budget.tmp"), 0o644)
	var calls []runSpec
	out := filepath.Join(home, "Documents", "budget.ods") + "\n" + filepath.Join(home, ".cache", "budget.tmp") + "\n" +
		filepath.Join(home, "Documents", "gone.ods") + "\nElapsed: 3 ms\n"
	run := func(_ context.Context, s runSpec) (runResult, error) {
		calls = append(calls, s)
		if s.Name == "baloosearch6" {
			return runResult{}, fmt.Errorf("baloosearch6: %w", errNoTool)
		}
		return runResult{Stdout: out}, nil
	}
	es, err := filesPlatform(run).LookupFiles(context.Background(), []string{"budget", `bad"word`, "-x"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := relPaths(home, es); !slices.Equal(got, []string{"Documents/budget.ods"}) {
		t.Errorf("lookup = %v", got)
	}
	last := calls[len(calls)-1]
	if last.Name != "baloosearch" || !last.Capture || last.Args[len(last.Args)-1] != "filename:budget" {
		t.Errorf("call = %+v", last)
	}

	none := func(context.Context, runSpec) (runResult, error) { return runResult{}, errNoTool }
	if _, err := filesPlatform(none).LookupFiles(context.Background(), []string{"budget"}, 10); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("no Baloo: %v", err)
	}
	fail := func(context.Context, runSpec) (runResult, error) {
		return runResult{}, errors.New("boom /home/x/secret.txt")
	}
	if _, err := filesPlatform(fail).LookupFiles(context.Background(), []string{"budget"}, 10); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("a failure carries output: %v", err)
	}
}

func TestStatFile(t *testing.T) {
	home := filesHome(t)
	touch(t, filepath.Join(home, "a.txt"), 0o644)
	touch(t, filepath.Join(home, "tool"), 0o755)
	if err := os.Symlink(filepath.Join(home, "tool"), filepath.Join(home, "innocent.txt")); err != nil {
		t.Fatal(err)
	}
	p := filesPlatform(nil)
	ctx := context.Background()
	if e, err := p.StatFile(ctx, filepath.Join(home, "a.txt")); err != nil || e.Exec || e.Dir {
		t.Errorf("a.txt = %+v %v", e, err)
	}
	if e, err := p.StatFile(ctx, filepath.Join(home, "innocent.txt")); err != nil || !e.Exec {
		t.Errorf("a link to a program is not seen as one: %+v %v", e, err)
	}
	if e, err := p.StatFile(ctx, home); err != nil || !e.Dir {
		t.Errorf("home = %+v %v", e, err)
	}
	if _, err := p.StatFile(ctx, filepath.Join(home, "nope")); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("missing: %v", err)
	} else if strings.Contains(err.Error(), "nope") {
		t.Errorf("error carries the path: %v", err)
	}
	if _, err := p.StatFile(ctx, "relative"); err == nil {
		t.Error("a relative path was accepted")
	}
}
