package handsfree

import (
	"slices"
	"strings"
)

// Spoken file commands (ADR-0067, ADR-0046 section 5, design section 34):
// "open my budget spreadsheet", "open the last PDF I downloaded", "show recent
// files", "find the file called invoice", "open the Downloads folder". This
// file is the grammar; files_match.go matches spoken names to file names and
// files_engine.go runs a command.

// FileOp is what a spoken file command does.
type FileOp int

// File operations.
const (
	// FileOpen opens the file a name says.
	FileOpen FileOp = iota + 1
	// FileOpenLast opens the newest file of a kind ("the last PDF I
	// downloaded").
	FileOpenLast
	// FileRecent lists the recently used files.
	FileRecent
	// FileFind lists the files a name matches without opening any.
	FileFind
	// FileFolder opens a folder by name.
	FileFolder
)

// FileCommand is one parsed file command.
type FileCommand struct {
	Op FileOp
	// Query is the spoken name words, without the kind or extension words.
	Query string
	// Kinds are the kind words said ("spreadsheet", "pdf"), canonical.
	Kinds []string
	// Ext is an extension said as "dot pdf", canonical and lower case, no dot.
	Ext string
	// Via is how the last file came to be ("downloaded", "edited",
	// "opened"), for FileOpenLast.
	Via string
}

// kindNouns map a spoken kind word to a canonical kind.
var kindNouns = map[string]string{
	"spreadsheet": "spreadsheet", "spreadsheets": "spreadsheet", "sheet": "spreadsheet", "sheets": "spreadsheet",
	"document": "document", "documents": "document", "doc": "document", "docs": "document",
	"pdf": "pdf", "pdfs": "pdf",
	"presentation": "presentation", "presentations": "presentation", "slides": "presentation",
	"slideshow": "presentation", "deck": "presentation",
	"picture": "image", "pictures": "image", "photo": "image", "photos": "image", "image": "image",
	"images": "image", "screenshot": "image", "screenshots": "image",
	"video": "video", "videos": "video", "movie": "video", "movies": "video",
	"song": "audio", "songs": "audio", "audio": "audio", "recording": "audio", "recordings": "audio",
	"archive": "archive", "archives": "archive", "zip": "archive",
}

// extWords are extensions as people say them after "dot".
var extWords = map[string]string{
	"text": "txt", "txt": "txt", "md": "md", "markdown": "md", "pdf": "pdf", "doc": "doc", "docx": "docx",
	"odt": "odt", "ods": "ods", "odp": "odp", "xls": "xls", "xlsx": "xlsx", "csv": "csv", "ppt": "ppt",
	"pptx": "pptx", "rtf": "rtf", "png": "png", "jpg": "jpg", "jpeg": "jpeg", "gif": "gif", "svg": "svg",
	"mp3": "mp3", "mp4": "mp4", "wav": "wav", "flac": "flac", "zip": "zip", "json": "json", "html": "html",
	"epub": "epub", "log": "log", "tex": "tex", "webp": "webp", "mkv": "mkv", "ogg": "ogg",
}

var recentPhrases = map[string]bool{
	"recent files": true, "my recent files": true, "show recent files": true, "show my recent files": true,
	"show me recent files": true, "show me my recent files": true, "list recent files": true,
	"list my recent files": true, "show recent documents": true, "show my recent documents": true,
	"what files did i open recently": true, "which files did i open recently": true,
	"what files have i opened recently": true, "what did i open recently": true,
	"what files did i use recently": true, "what files did i work on recently": true,
	"show the files i opened recently": true, "show files i opened recently": true,
	"show the recent files": true, "show me the recent files": true, "recently used files": true,
	"show recently used files": true, "show my recently used files": true, "show recently opened files": true,
}

var lastWords = map[string]bool{"last": true, "latest": true, "newest": true, "most": true}

// fileNotName are first words of a name that point at something said before
// or at something that is not a file ("open that file", "open the first one").
var fileNotName = map[string]bool{
	"it": true, "that": true, "this": true, "them": true, "those": true, "these": true, "one": true, "ones": true,
	"another": true, "other": true, "next": true, "previous": true, "first": true, "second": true, "third": true,
	"fourth": true, "fifth": true, "sixth": true, "seventh": true, "eighth": true, "ninth": true, "tenth": true,
	"new": true, "tab": true, "window": true,
}

var lastVerbs = map[string]string{
	"downloaded": "downloaded", "edited": "edited", "opened": "opened", "saved": "edited", "modified": "edited",
	"changed": "edited", "created": "edited", "made": "edited", "wrote": "edited", "used": "opened",
	"viewed": "opened", "worked": "edited", "updated": "edited",
}

var determiners = []string{"the", "my", "a", "an", "our", "that", "this"}

func dropDeterminers(ws []string) []string {
	for len(ws) > 0 && slices.Contains(determiners, ws[0]) {
		ws = ws[1:]
	}
	return ws
}

// ParseFiles reads a spoken file command. Only phrases with a sign that they
// are about files are matched (a kind such as "spreadsheet" or "PDF", the word
// "file" or "folder", "called", or "dot" and an extension), so "open Brave"
// is left to the launcher rules and "find brown" to text editing.
func ParseFiles(text string) (FileCommand, bool) {
	ws := tokWords(tokenize(text))
	for len(ws) > 0 && ws[0] == "please" {
		ws = ws[1:]
	}
	for len(ws) > 0 && ws[len(ws)-1] == "please" {
		ws = ws[:len(ws)-1]
	}
	if len(ws) < 2 {
		return FileCommand{}, false
	}
	if recentPhrases[strings.Join(ws, " ")] {
		return FileCommand{Op: FileRecent}, true
	}
	var rest []string
	var op FileOp
	switch {
	case has(ws, 0, "open") && has(ws, 1, "up"):
		rest, op = ws[2:], FileOpen
	case has(ws, 0, "open"):
		rest, op = ws[1:], FileOpen
	case has(ws, 0, "pull") && has(ws, 1, "up"):
		rest, op = ws[2:], FileOpen
	case has(ws, 0, "show") && has(ws, 1, "me"):
		rest, op = ws[2:], FileRecent
	case has(ws, 0, "show", "list"):
		rest, op = ws[1:], FileRecent
	case has(ws, 0, "go") && has(ws, 1, "to"):
		rest, op = ws[2:], FileFolder
	case has(ws, 0, "find", "locate"):
		rest, op = ws[1:], FileFind
	case has(ws, 0, "search") && has(ws, 1, "for"), has(ws, 0, "look") && has(ws, 1, "for"):
		rest, op = ws[2:], FileFind
	case has(ws, 0, "where") && has(ws, 1, "is", "are"):
		rest, op = ws[2:], FileFind
	default:
		return FileCommand{}, false
	}
	rest = dropDeterminers(rest)
	if len(rest) == 0 {
		return FileCommand{}, false
	}
	if c, ok := parseFolder(rest); ok {
		return c, true
	}
	switch op {
	case FileFolder:
		return FileCommand{}, false // "go to" is only for folders here
	case FileRecent:
		return parseRecent(rest)
	case FileOpen:
		if lastWords[rest[0]] {
			if c, ok := parseLast(rest); ok {
				return c, true
			}
			return FileCommand{}, false
		}
	}
	q, kinds, ext, marker := parseNameKinds(rest, op == FileFind)
	if !marker || q == "" || fileNotName[firstWord(q)] || len(strings.Fields(q)) > 8 {
		return FileCommand{}, false
	}
	return FileCommand{Op: op, Query: q, Kinds: kinds, Ext: ext}, true
}

func firstWord(s string) string {
	w, _, _ := strings.Cut(s, " ")
	return w
}

// parseFolder reads "the Downloads folder" and "the folder called projects".
func parseFolder(rest []string) (FileCommand, bool) {
	if n := len(rest); n >= 2 && has(rest, n-1, "folder", "directory") {
		name := dropDeterminers(rest[:n-1])
		if len(name) == 0 || len(name) > 5 || fileNotName[name[0]] {
			return FileCommand{}, false
		}
		return FileCommand{Op: FileFolder, Query: strings.Join(name, " ")}, true
	}
	if has(rest, 0, "folder", "directory") && has(rest, 1, "called", "named") && len(rest) > 2 && len(rest) <= 7 {
		return FileCommand{Op: FileFolder, Query: strings.Join(rest[2:], " ")}, true
	}
	return FileCommand{}, false
}

// parseRecent reads what follows "show": "recent files" and "recent PDFs".
func parseRecent(rest []string) (FileCommand, bool) {
	if !has(rest, 0, "recent", "recently", "latest", "newest") {
		return FileCommand{}, false
	}
	rest = rest[1:]
	if has(rest, 0, "used", "opened") {
		rest = rest[1:]
	}
	if len(rest) == 0 || len(rest) > 2 {
		return FileCommand{}, false
	}
	q, kinds, ext, marker := parseNameKinds(rest, false)
	if !marker || q != "" {
		return FileCommand{}, false
	}
	return FileCommand{Op: FileRecent, Kinds: kinds, Ext: ext}, true
}

// parseLast reads "last PDF I downloaded", "most recent file I edited",
// "latest download".
func parseLast(rest []string) (FileCommand, bool) {
	if has(rest, 0, "most") && has(rest, 1, "recent") {
		rest = rest[2:]
	} else {
		rest = rest[1:]
	}
	// "... that I downloaded", "... I just edited", "... in downloads".
	via := ""
	if n := len(rest); n >= 1 {
		if v, ok := lastVerbs[rest[n-1]]; ok {
			via = v
			rest = rest[:n-1]
			if has(rest, len(rest)-1, "just", "recently", "last") {
				rest = rest[:len(rest)-1]
			}
			if has(rest, len(rest)-1, "i", "we") {
				rest = rest[:len(rest)-1]
			}
			if has(rest, len(rest)-1, "that", "which") {
				rest = rest[:len(rest)-1]
			}
		} else if i := slices.IndexFunc(rest, func(w string) bool { return w == "from" || w == "in" }); i >= 0 {
			where := dropDeterminers(rest[i+1:])
			if len(where) > 0 && has(where, 0, "downloads", "download") {
				via, rest = "downloaded", rest[:i]
			}
		}
	}
	if n := len(rest); n > 0 && has(rest, n-1, "download", "downloads") {
		via, rest = "downloaded", rest[:n-1]
	}
	q, kinds, ext, marker := parseNameKinds(rest, false)
	if !marker && via == "" {
		return FileCommand{}, false
	}
	if q != "" && fileNotName[firstWord(q)] {
		return FileCommand{}, false
	}
	if !marker && via != "" && len(rest) > 0 && q != "" {
		// "the last budget I edited": the words are a name.
		return FileCommand{Op: FileOpenLast, Query: q, Via: via}, true
	}
	return FileCommand{Op: FileOpenLast, Query: q, Kinds: kinds, Ext: ext, Via: via}, true
}

// parseNameKinds splits words into a name, the kinds said, an extension, and
// whether any of that shows the words are about a file.
func parseNameKinds(ws []string, leadingFile bool) (query string, kinds []string, ext string, marker bool) {
	ws = slices.Clone(ws)
	// "the file called invoice", "the PDF named taxes".
	if i := slices.IndexFunc(ws, func(w string) bool { return w == "called" || w == "named" || w == "titled" }); i >= 0 {
		before, after := ws[:i], ws[i+1:]
		if len(after) == 0 {
			return "", nil, "", false
		}
		_, kinds, _, ok := stripKinds(before, false)
		if !ok {
			return "", nil, "", false
		}
		q, e := splitExt(after)
		return strings.Join(q, " "), kinds, e, true
	}
	if q, e := splitExt(ws); e != "" {
		name, kinds, _, _ := stripKinds(q, false)
		return strings.Join(name, " "), kinds, e, true
	}
	name, kinds, _, ok := stripKinds(ws, leadingFile)
	return strings.Join(name, " "), kinds, "", ok
}

// stripKinds removes trailing kind words ("spreadsheet", "text file") from
// ws, returning the rest.
func stripKinds(ws []string, leadingFile bool) (rest []string, kinds []string, ext string, marker bool) {
	rest = ws
	if leadingFile && has(rest, 0, "file", "files") && len(rest) > 1 { // "the file invoice"
		rest, marker = rest[1:], true
	}
	for range 3 {
		n := len(rest)
		if n == 0 {
			break
		}
		last := rest[n-1]
		switch {
		case last == "file" || last == "files":
			marker = true
			rest = rest[:n-1]
			if has(rest, len(rest)-1, "text") {
				kinds = append(kinds, "text")
				rest = rest[:len(rest)-1]
			}
			continue
		case kindNouns[last] != "":
			marker = true
			kinds = append(kinds, kindNouns[last])
			rest = rest[:n-1]
			continue
		}
		break
	}
	return rest, kinds, "", marker
}

// splitExt reads "invoice dot pdf", "invoice dot p d f" and "invoice.pdf".
func splitExt(ws []string) (name []string, ext string) {
	if i := slices.Index(ws, "dot"); i >= 0 && i+1 < len(ws) {
		tail := ws[i+1:]
		if e, ok := extWords[strings.Join(tail, "")]; ok && len(tail) <= 5 {
			return ws[:i], e
		}
		if len(tail) == 1 {
			if e, ok := extWords[tail[0]]; ok {
				return ws[:i], e
			}
		}
		if spelled := strings.Join(tail, ""); len(tail) >= 2 && len(tail) <= 5 && len(spelled) == len(tail) {
			return ws[:i], spelled // "dot s h"
		}
	}
	if n := len(ws); n > 0 {
		if base, e, ok := strings.Cut(ws[n-1], "."); ok && base != "" {
			if x, ok := extWords[e]; ok && x == e {
				return append(slices.Clone(ws[:n-1]), base), x
			}
		}
	}
	return ws, ""
}

// KindOf is the canonical kind of a kind word ("spreadsheets" is
// "spreadsheet"), or "" when it is not one.
func KindOf(word string) string {
	w := strings.ToLower(strings.TrimSpace(word))
	if w == "text" || w == "text file" {
		return "text"
	}
	return kindNouns[w]
}
