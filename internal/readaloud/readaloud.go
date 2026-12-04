// Package readaloud prepares text for being read aloud: the highlighted text
// and the terminal output of "read this" and "read the terminal" (ADR-0070).
// It is pure: it takes strings and returns strings, never reads the desktop
// and never logs, so a caller can test it with plain text and nothing it
// handles reaches a log.
package readaloud

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// reCSI is a control sequence ("ESC [ ... final byte"), as colours and
	// cursor moves in terminal output.
	reCSI = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	// reOSC is an operating system command ("ESC ] ... BEL" or "... ESC \"),
	// as a window title or a hyperlink.
	reOSC = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?")
	// reEsc is any other two-byte escape.
	reEsc = regexp.MustCompile("\x1b[@-Z\\\\-_]")
	// reURL is a web address. linkTo trims what the sentence puts after it.
	reURL = regexp.MustCompile("(?i)\\b(?:(?:https?|ftp)://|www\\.)[^\\s<>\"'`]+")
	// reRun is four or more of the marks that draw rules and borders, such as
	// "-----", "=====" or "#####".
	reRun = regexp.MustCompile(`[-=_*#~+|/\\^<>.:]{4,}`)
	// reSpaces is a run of spaces and tabs.
	reSpaces = regexp.MustCompile(`[ \t]+`)
)

// Clean makes text read well aloud: it drops escape sequences and control
// characters, box-drawing and spinner characters, long runs of punctuation and
// lines with nothing to say, turns each web address into "a link to <host>",
// joins lines a window wrapped in the middle of a sentence, and squeezes
// blank lines and spaces. Paragraphs stay separate lines.
func Clean(s string) string { return clean(s, true) }

// CleanOutput is Clean for terminal output, where every line stands alone: no
// line is joined to the next.
func CleanOutput(s string) string { return clean(s, false) }

func clean(s string, join bool) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\f", "\n", "\v", "\n").Replace(s)
	s = reOSC.ReplaceAllString(s, "")
	s = reCSI.ReplaceAllString(s, "")
	s = reEsc.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\u00a0' || r == '\u200b' || r == '\ufeff':
			return ' '
		case unicode.IsControl(r) || r == utf8.RuneError:
			return -1
		case drawing(r):
			return ' '
		}
		return r
	}, s)
	s = reURL.ReplaceAllStringFunc(s, linkTo)

	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		ln = reRun.ReplaceAllString(ln, " ")
		ln = strings.TrimSpace(reSpaces.ReplaceAllString(ln, " "))
		if !hasWord(ln) {
			ln = ""
		}
		if ln == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue // no leading or double blank lines
		}
		lines = append(lines, ln)
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if join {
		lines = unwrap(lines)
	}
	return strings.Join(lines, "\n")
}

// drawing reports whether r is a box-drawing, block, shade, geometric shape,
// braille (the spinners of progress bars) or private-use (icon font)
// character.
func drawing(r rune) bool {
	switch {
	case r >= 0x2500 && r <= 0x25ff: // box drawing, block elements, shapes
		return true
	case r >= 0x2800 && r <= 0x28ff: // braille patterns
		return true
	case r >= 0xe000 && r <= 0xf8ff: // private use: powerline and icon fonts
		return true
	}
	return false
}

// hasWord reports whether s holds a letter or a digit, which is all a voice
// can say.
func hasWord(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// linkTo is what an address becomes: "a link to example.com", with the
// punctuation the sentence put after it kept.
func linkTo(addr string) string {
	trail := ""
	for len(addr) > 0 && strings.ContainsRune(".,;:!?)]}", rune(addr[len(addr)-1])) {
		trail = addr[len(addr)-1:] + trail
		addr = addr[:len(addr)-1]
	}
	host := Host(addr)
	if host == "" {
		return "a link" + trail
	}
	return "a link to " + host + trail
}

// Host returns the host name of a web address, without "www." or a port, or
// "" when there is none to say.
func Host(addr string) string {
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// unwrap joins a line to the next when a window wrapped a sentence there: the
// line is long, does not end a sentence, and the next one starts in lower
// case. Short lines (lists, code, terminal output) stay as they are.
func unwrap(lines []string) []string {
	const wrapAt = 50
	var out []string
	for i := 0; i < len(lines); i++ {
		cur := lines[i]
		for i+1 < len(lines) && wrapped(cur, lines[i+1], wrapAt) {
			cur += " " + lines[i+1]
			i++
		}
		out = append(out, cur)
	}
	return out
}

func wrapped(cur, next string, wrapAt int) bool {
	if next == "" || utf8.RuneCountInString(cur) < wrapAt {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(cur)
	if strings.ContainsRune(".!?:;…\"”)]", last) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(next)
	return unicode.IsLower(first)
}

// Limit cuts s to at most max characters, at the end of a sentence if one is
// near the end, else at a word, and reports how many words were left out. A
// max of 0 or less means no limit.
func Limit(s string, max int) (kept string, skippedWords int) {
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s, 0
	}
	cut, found := max, false
	// The end of a sentence in the last fifth of what fits.
	for i := max; i > max-max/5 && i > 0; i-- {
		if strings.ContainsRune(".!?\n", r[i-1]) && unicode.IsSpace(r[i]) {
			cut, found = i, true
			break
		}
	}
	// Else the last space, so no word is cut in half.
	for !found && cut > 0 && !unicode.IsSpace(r[cut]) {
		cut--
	}
	if cut == 0 {
		cut = max
	}
	return strings.TrimSpace(string(r[:cut])), len(strings.Fields(string(r[cut:])))
}
