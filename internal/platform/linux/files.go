//go:build linux

package linux

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// File search on Linux (ADR-0067): the desktop's recent-files lists, a
// bounded walk over the user's own folders, and KDE Baloo when installed. File
// names and paths are personal: nothing here logs them, and an error never
// carries one (it carries the operation only).

var _ platform.FileSearch = (*Platform)(nil)

// Defaults of a walk (platform.FileScan).
const (
	defaultScanTimeout = 1500 * time.Millisecond
	defaultScanEntries = 100_000
	defaultScanDepth   = 8
	defaultRecentMax   = 50
	hardRecentMax      = 500
	hardLookupMax      = 200
)

// userFolders are the XDG user directories searched by default, with the
// variable user-dirs.dirs names them by.
var userFolders = []struct{ key, name, fallback string }{
	{"XDG_DOCUMENTS_DIR", "documents", "Documents"},
	{"XDG_DOWNLOAD_DIR", "downloads", "Downloads"},
	{"XDG_DESKTOP_DIR", "desktop", "Desktop"},
	{"XDG_PICTURES_DIR", "pictures", "Pictures"},
	{"XDG_MUSIC_DIR", "music", "Music"},
	{"XDG_VIDEOS_DIR", "videos", "Videos"},
}

func homeDir() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(h) {
		return "", fmt.Errorf("files: no home folder: %w", platform.ErrUnsupported)
	}
	return h, nil
}

// FileFolders implements platform.FileSearch. Folders that do not exist are
// left out; "home" is always there.
func (p *Platform) FileFolders(context.Context) (map[string]string, error) {
	home, err := homeDir()
	if err != nil {
		return nil, err
	}
	conf := xdgDir("XDG_CONFIG_HOME", ".config")
	vars := parseUserDirs(filepath.Join(conf, "user-dirs.dirs"), home)
	out := map[string]string{"home": home}
	for _, f := range userFolders {
		dir := vars[f.key]
		if dir == "" || !filepath.IsAbs(dir) || dir == home {
			dir = filepath.Join(home, f.fallback)
		}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			out[f.name] = dir
		}
	}
	return out, nil
}

// parseUserDirs reads XDG_*_DIR="$HOME/..." lines.
func parseUserDirs(path, home string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, "XDG_") {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		if rest, ok := strings.CutPrefix(v, "$HOME"); ok {
			v = home + rest
		}
		out[k] = filepath.Clean(v)
	}
	return out
}

// StatFile implements platform.FileSearch. A symbolic link is described by
// what it points at, which is what opening it would open.
func (p *Platform) StatFile(_ context.Context, path string) (platform.FileEntry, error) {
	if !filepath.IsAbs(path) {
		return platform.FileEntry{}, errors.New("files: path is not absolute")
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return platform.FileEntry{}, fmt.Errorf("files: %w", platform.ErrNotFound)
		}
		return platform.FileEntry{}, errors.New("files: cannot read the file")
	}
	return entryOf(path, fi), nil
}

func entryOf(path string, fi fs.FileInfo) platform.FileEntry {
	return platform.FileEntry{
		Path: path, Dir: fi.IsDir(), Modified: fi.ModTime(),
		Exec: !fi.IsDir() && fi.Mode().Perm()&0o111 != 0,
	}
}

// ListFiles implements platform.FileSearch: a bounded walk that stays in the
// roots, on their filesystem, out of hidden and excluded folders, and never
// follows a link.
func (p *Platform) ListFiles(ctx context.Context, scan platform.FileScan) (platform.FileList, error) {
	roots := scan.Roots
	if len(roots) == 0 {
		m, err := p.FileFolders(ctx)
		if err != nil {
			return platform.FileList{}, err
		}
		for _, f := range userFolders {
			if d, ok := m[f.name]; ok {
				roots = append(roots, d)
			}
		}
	}
	timeout, maxEntries, maxDepth := scan.Timeout, scan.MaxEntries, scan.MaxDepth
	if timeout <= 0 {
		timeout = defaultScanTimeout
	}
	if maxEntries <= 0 {
		maxEntries = defaultScanEntries
	}
	if maxDepth <= 0 {
		maxDepth = defaultScanDepth
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	w := &walker{ctx: ctx, max: maxEntries, depth: maxDepth, exclude: scan.Exclude, seen: map[string]bool{}}
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			continue
		}
		w.walkRoot(filepath.Clean(r))
		if w.truncated {
			break
		}
	}
	return platform.FileList{Entries: w.out, Truncated: w.truncated}, nil
}

type walker struct {
	ctx       context.Context
	max       int
	depth     int
	exclude   []string
	out       []platform.FileEntry
	seen      map[string]bool
	truncated bool
}

func (w *walker) excluded(path, name string) bool {
	for _, e := range w.exclude {
		if e == "" {
			continue
		}
		if filepath.IsAbs(e) {
			if filepath.Clean(e) == path {
				return true
			}
			continue
		}
		if ok, _ := filepath.Match(strings.ToLower(e), strings.ToLower(name)); ok {
			return true
		}
	}
	return false
}

func devOf(fi fs.FileInfo) (uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true //nolint:unconvert // the type of Dev differs by architecture
}

func (w *walker) walkRoot(root string) {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() || w.seen[root] {
		return
	}
	w.seen[root] = true
	dev, haveDev := devOf(fi)
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if w.ctx.Err() != nil {
			w.truncated = true
			return
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, d := range ents {
			if w.ctx.Err() != nil || len(w.out) >= w.max {
				w.truncated = true
				return
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || d.Type()&fs.ModeSymlink != 0 {
				continue
			}
			path := filepath.Join(dir, name)
			if w.excluded(path, name) {
				continue
			}
			info, err := d.Info()
			if err != nil {
				continue
			}
			switch {
			case d.IsDir():
				if haveDev {
					if dd, ok := devOf(info); ok && dd != dev {
						continue // another mount
					}
				}
				if w.seen[path] {
					continue
				}
				w.seen[path] = true
				w.out = append(w.out, entryOf(path, info))
				if depth < w.depth {
					walk(path, depth+1)
					if w.truncated {
						return
					}
				}
			case d.Type().IsRegular():
				w.out = append(w.out, entryOf(path, info))
			}
		}
	}
	walk(root, 1)
}

// xbel is the part of the recently-used list that is read.
type xbel struct {
	Bookmarks []struct {
		Href     string `xml:"href,attr"`
		Modified string `xml:"modified,attr"`
		Visited  string `xml:"visited,attr"`
	} `xml:"bookmark"`
}

// RecentFiles implements platform.FileSearch from recently-used.xbel and KDE's
// RecentDocuments folder.
func (p *Platform) RecentFiles(_ context.Context, max int) ([]platform.FileEntry, error) {
	if max <= 0 {
		max = defaultRecentMax
	}
	max = min(max, hardRecentMax)
	data := xdgDir("XDG_DATA_HOME", ".local/share")
	home, err := homeDir()
	if err != nil {
		return nil, err
	}
	type rec struct {
		path string
		at   time.Time
	}
	var recs []rec
	if b, err := os.ReadFile(filepath.Join(data, "recently-used.xbel")); err == nil {
		var x xbel
		if xml.Unmarshal(b, &x) == nil {
			for i, bm := range x.Bookmarks {
				path, ok := fileURLPath(bm.Href)
				if !ok {
					continue
				}
				at := parseTime(bm.Visited)
				if at.IsZero() {
					at = parseTime(bm.Modified)
				}
				if at.IsZero() { // keep the file's own order: later is newer
					at = time.Unix(int64(i), 0)
				}
				recs = append(recs, rec{path, at})
			}
		}
	}
	if des, err := os.ReadDir(filepath.Join(data, "RecentDocuments")); err == nil {
		for _, d := range des {
			if !strings.HasSuffix(d.Name(), ".desktop") {
				continue
			}
			path, ok := kdeRecentURL(filepath.Join(data, "RecentDocuments", d.Name()))
			if !ok {
				continue
			}
			var at time.Time
			if fi, err := d.Info(); err == nil {
				at = fi.ModTime()
			}
			recs = append(recs, rec{path, at})
		}
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].at.After(recs[j].at) })
	var out []platform.FileEntry
	seen := map[string]bool{}
	for _, r := range recs {
		if seen[r.path] || hiddenUnder(r.path, home) {
			continue
		}
		seen[r.path] = true
		fi, err := os.Stat(r.path)
		if err != nil || fi.IsDir() {
			continue
		}
		out = append(out, entryOf(r.path, fi))
		if len(out) >= max {
			break
		}
	}
	return out, nil
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// fileURLPath turns a file:// URL into an absolute path.
func fileURLPath(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") {
		return "", false
	}
	if p := filepath.Clean(u.Path); filepath.IsAbs(p) {
		return p, true
	}
	return "", false
}

func kdeRecentURL(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "URL="); ok {
			return fileURLPath(strings.TrimSpace(v))
		}
	}
	return "", false
}

// hiddenUnder reports whether a path goes through a hidden folder or file
// below home (settings and caches are not "my files").
func hiddenUnder(path, home string) bool {
	rel, err := filepath.Rel(home, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = path
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if strings.HasPrefix(part, ".") && part != "." && part != ".." {
			return true
		}
	}
	return false
}

// LookupFiles implements platform.FileSearch with KDE Baloo's baloosearch (or
// baloosearch6) when installed.
func (p *Platform) LookupFiles(ctx context.Context, words []string, max int) ([]platform.FileEntry, error) {
	if max <= 0 || max > hardLookupMax {
		max = hardLookupMax
	}
	home, err := homeDir()
	if err != nil {
		return nil, err
	}
	var terms []string
	for _, w := range words {
		if w == "" || strings.ContainsAny(w, " \t\n\"'\\:()") || strings.HasPrefix(w, "-") {
			continue // only plain words reach the query
		}
		terms = append(terms, "filename:"+w)
	}
	if len(terms) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var res runResult
	var rerr error
	for _, tool := range []string{"baloosearch6", "baloosearch"} {
		res, rerr = p.run(ctx, runSpec{Name: tool, Args: []string{"-l", fmt.Sprint(max), strings.Join(terms, " ")}, Capture: true})
		if !errors.Is(rerr, errNoTool) {
			break
		}
	}
	if errors.Is(rerr, errNoTool) {
		return nil, unsupportedTool("files", "install KDE Baloo for indexed search", rerr)
	}
	if rerr != nil {
		return nil, errors.New("files: the desktop search failed")
	}
	var out []platform.FileEntry
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if !filepath.IsAbs(line) || hiddenUnder(line, home) {
			continue
		}
		fi, err := os.Stat(line)
		if err != nil {
			continue
		}
		out = append(out, entryOf(line, fi))
	}
	return out, nil
}
