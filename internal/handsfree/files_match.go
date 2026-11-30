package handsfree

import (
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// kindExts are the extensions a spoken kind stands for.
var kindExts = map[string][]string{
	"spreadsheet":  {"ods", "xlsx", "xls", "csv", "tsv"},
	"document":     {"odt", "docx", "doc", "rtf", "pdf", "txt", "md"},
	"text":         {"txt", "md"},
	"pdf":          {"pdf"},
	"presentation": {"odp", "pptx", "ppt", "key"},
	"image":        {"png", "jpg", "jpeg", "gif", "webp", "svg", "bmp", "heic", "tiff"},
	"video":        {"mp4", "mkv", "webm", "mov", "avi", "m4v"},
	"audio":        {"mp3", "flac", "ogg", "wav", "m4a", "opus", "aac"},
	"archive":      {"zip", "tar", "gz", "tgz", "7z", "rar", "xz", "bz2"},
}

// programExts are files that run code when opened with the wrong handler or
// by double click. Opening them by voice is refused (ADR-0067), as is any file
// with an execute permission bit.
var programExts = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true, "csh": true, "ksh": true, "py": true, "pl": true,
	"rb": true, "php": true, "lua": true, "exe": true, "bat": true, "cmd": true, "com": true, "msi": true,
	"scr": true, "ps1": true, "vbs": true, "wsf": true, "jar": true, "desktop": true, "appimage": true,
	"run": true, "bin": true, "deb": true, "rpm": true, "apk": true, "snap": true, "flatpakref": true,
	"flatpakrepo": true, "app": true, "command": true, "so": true, "dll": true, "js": true, "mjs": true,
	"service": true, "timer": true, "lnk": true, "url": true, "reg": true, "jnlp": true, "pyc": true,
}

// IsProgram reports whether a file would run code: a program or script
// extension, or an execute permission bit.
func IsProgram(e platform.FileEntry) bool {
	if e.Dir {
		return false
	}
	return e.Exec || programExts[extOf(e.Path)]
}

func extOf(path string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
}

// FileName is the last part of a path, the only part ever shown to the AI.
func FileName(path string) string { return filepath.Base(path) }

// nameWords splits a file name (without its extension) into lower-case words:
// punctuation, underscores and case changes separate words.
func nameWords(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	var b strings.Builder
	var prev rune
	for _, r := range stem {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if (unicode.IsUpper(r) && unicode.IsLower(prev)) || (unicode.IsDigit(r) != unicode.IsDigit(prev) && (unicode.IsLetter(prev) || unicode.IsDigit(prev))) {
				b.WriteByte(' ')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteByte(' ')
		}
		prev = r
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// QueryWords is the words of a spoken name, for a search index. Spoken years
// become digits: "twenty twenty four" is 2024.
func QueryWords(q string) []string { return spokenYears(strings.Fields(nameWords(q + ".x"))) }

// spokenYears turns "twenty twenty four" into 2024 and "nineteen ninety nine"
// into 1999, the way people say a year in a file name.
func spokenYears(ws []string) []string {
	var out []string
	for i := 0; i < len(ws); i++ {
		century := map[string]int{"nineteen": 19, "twenty": 20}[ws[i]]
		if century != 0 {
			for _, n := range []int{2, 1} {
				if i+n >= len(ws) {
					continue
				}
				if v, ok := textedit.ParseNumber(strings.Join(ws[i+1:i+1+n], " ")); ok && v >= 10 && v <= 99 {
					out = append(out, strconv.Itoa(century*100+v))
					i += n
					century = -1
					break
				}
			}
			if century == -1 {
				continue
			}
		}
		out = append(out, ws[i])
	}
	return out
}

// nameTier is how well a spoken name matches a file name: textedit's tiers
// over the words of the name (exact, speech and fuzzy, so "twenty twenty
// four" finds 2024), then every spoken word somewhere in the name, then the
// spoken name as part of a longer word. 0 means no match.
func nameTier(query, name string) textedit.Tier {
	words := nameWords(name)
	if words == "" {
		return 0
	}
	q := strings.Join(QueryWords(query), " ")
	if q == "" {
		return 0
	}
	buf := textedit.FromString(words)
	if t := textedit.Find(buf, q, textedit.Opts{Limit: 1}).Tier; t != 0 {
		return t
	}
	worst := textedit.Tier(0)
	for _, w := range strings.Fields(q) {
		t := textedit.Find(buf, w, textedit.Opts{Limit: 1}).Tier
		if t == 0 {
			worst = 0
			break
		}
		worst = max(worst, t)
	}
	if worst != 0 {
		return textedit.TierFuzzy
	}
	if strings.Contains(strings.ReplaceAll(words, " ", ""), strings.ReplaceAll(q, " ", "")) {
		return textedit.TierFuzzy
	}
	return 0
}

// allowedExts is the set of extensions a command accepts; nil accepts any.
func allowedExts(c FileCommand) map[string]bool {
	var set map[string]bool
	add := func(exts ...string) {
		if set == nil {
			set = map[string]bool{}
		}
		for _, e := range exts {
			set[e] = true
		}
	}
	for _, k := range c.Kinds {
		add(kindExts[k]...)
	}
	if c.Ext != "" {
		if len(c.Kinds) > 0 {
			set = map[string]bool{c.Ext: true}
		} else {
			add(c.Ext)
		}
	}
	return set
}

// FileRank is one matched file.
type FileRank struct {
	Entry platform.FileEntry
	Tier  textedit.Tier
	// Recent is the place in the recent list, 0 when not in it (1 is newest).
	Recent int
}

// MatchFiles finds the files a command's name and kind words mean among
// entries. recent are the recently used paths, newest first. Only the files
// of the strictest tier are returned, ordered by place in the recent list,
// then newest. Folders are only returned with folders set. A command with no
// name words returns every file of its kinds.
func MatchFiles(c FileCommand, entries []platform.FileEntry, recent []string, folders bool) []FileRank {
	exts := allowedExts(c)
	rank := map[string]int{}
	for i, p := range recent {
		if rank[p] == 0 {
			rank[p] = i + 1
		}
	}
	seen := map[string]bool{}
	var all []FileRank
	for _, e := range entries {
		if seen[e.Path] || e.Dir != folders {
			continue
		}
		seen[e.Path] = true
		if exts != nil && !exts[extOf(e.Path)] {
			continue
		}
		var t textedit.Tier
		if strings.TrimSpace(c.Query) != "" {
			if t = nameTier(c.Query, filepath.Base(e.Path)); t == 0 {
				continue
			}
		} else {
			t = textedit.TierExact
		}
		all = append(all, FileRank{Entry: e, Tier: t, Recent: rank[e.Path]})
	}
	if len(all) == 0 {
		return nil
	}
	best := slices.MinFunc(all, func(a, b FileRank) int { return int(a.Tier) - int(b.Tier) }).Tier
	out := all[:0]
	for _, r := range all {
		if r.Tier == best {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return lessRank(out[i], out[j]) })
	return out
}

func lessRank(a, b FileRank) bool {
	switch {
	case (a.Recent > 0) != (b.Recent > 0):
		return a.Recent > 0
	case a.Recent != b.Recent:
		return a.Recent < b.Recent
	case !a.Entry.Modified.Equal(b.Entry.Modified):
		return a.Entry.Modified.After(b.Entry.Modified)
	}
	return a.Entry.Path < b.Entry.Path
}

// NewestFiles orders entries newest first by modification time, keeping the
// files of the command's kinds and name; with underDir set, only files below
// that folder.
func NewestFiles(c FileCommand, entries []platform.FileEntry, underDir string) []platform.FileEntry {
	exts := allowedExts(c)
	var out []platform.FileEntry
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Dir || seen[e.Path] || (exts != nil && !exts[extOf(e.Path)]) {
			continue
		}
		seen[e.Path] = true
		if underDir != "" && !under(e.Path, underDir) {
			continue
		}
		if strings.TrimSpace(c.Query) != "" && nameTier(c.Query, filepath.Base(e.Path)) == 0 {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Modified.Equal(out[j].Modified) {
			return out[i].Modified.After(out[j].Modified)
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func under(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

// excludedPath says whether a path goes through an excluded folder: a name
// or glob ("node_modules", "*.cache") matched against each folder name below
// root, or an absolute folder.
func excludedPath(path string, exclude []string, roots []string) bool {
	for _, e := range exclude {
		if e == "" {
			continue
		}
		if filepath.IsAbs(e) {
			if p := filepath.Clean(e); path == p || under(path, p) {
				return true
			}
			continue
		}
		rel := path
		for _, r := range roots {
			if under(path, r) {
				rel, _ = filepath.Rel(r, path)
				break
			}
		}
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if ok, _ := filepath.Match(strings.ToLower(e), strings.ToLower(part)); ok {
				return true
			}
		}
	}
	return false
}

// folderAliases are spoken folder names that are not the folder's own name.
var folderAliases = map[string]string{
	"download": "downloads", "document": "documents", "picture": "pictures", "photos": "pictures",
	"photo": "pictures", "images": "pictures", "image": "pictures", "movies": "videos", "video": "videos",
	"movie": "videos", "song": "music", "songs": "music", "home": "home", "my files": "home", "files": "home",
	"home folder": "home", "user": "home", "desk": "desktop",
}

// KnownFolder maps a spoken folder name to one of the platform's folder keys
// ("downloads", "documents", ...), or "".
func KnownFolder(name string, folders map[string]string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if _, ok := folders[n]; ok {
		return n
	}
	if a, ok := folderAliases[n]; ok {
		if _, ok := folders[a]; ok {
			return a
		}
	}
	return ""
}
