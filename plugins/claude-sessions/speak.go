package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/permissions"
)

// What a session wrote is spoken by a voice, so it is turned into plain
// sentences first: code becomes "it showed some code", markdown marks go,
// links become their text, and anything that looks like a secret is dropped
// with its whole line, before the text is spoken, shown or summarized.

const (
	// maxSpoken is the most of one message read aloud.
	maxSpoken = 400
	codeNote  = "(it showed some code)"
)

var (
	fenceRe      = regexp.MustCompile("(?s)(```|~~~).*?(```|~~~|$)")
	inlineCodeRe = regexp.MustCompile("`([^`\n]*)`")
	imageRe      = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	linkRe       = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	urlRe        = regexp.MustCompile(`\bhttps?://[^\s)>\]]+`)
	headingRe    = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	bulletRe     = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d{1,3}[.)])\s+`)
	quoteRe      = regexp.MustCompile(`(?m)^\s*>\s?`)
	ruleRe       = regexp.MustCompile(`(?m)^\s*(?:[-*_]\s*){3,}$`)
	emphasisRe   = regexp.MustCompile(`(\*\*|__|\*|_|~~)([^\s*_~](?:[^*_~\n]*[^\s*_~])?)(\*\*|__|\*|_|~~)`)
	tableRe      = regexp.MustCompile(`(?m)^\s*\|.*\|\s*$`)
	// secretAssignRe is "password = ...", "API_TOKEN: ...", "secret=...".
	secretAssignRe = regexp.MustCompile(`(?i)\b[\w.-]*(?:passw(?:or)?d|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|auth)[\w.-]*["']?\s*[:=]\s*\S{4,}`)
)

// looksSecret reports whether a line holds something shaped like a key,
// token or password: the core's own redaction patterns (the action log's,
// internal/permissions), plus "name = value" for secret-sounding names.
func looksSecret(l string) bool {
	return permissions.Redact(l) != l || secretAssignRe.MatchString(l)
}

// dropSecrets removes every line that looks like it holds a secret.
func dropSecrets(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !looksSecret(l) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// speakable turns markdown from a session into plain text for speech, cut
// to about limit characters at a sentence or word boundary.
func speakable(s string, limit int) string {
	s = dropSecrets(s)
	s = fenceRe.ReplaceAllString(s, "\n"+codeNote+"\n")
	if tableRe.MatchString(s) {
		s = tableRe.ReplaceAllString(s, "(a table)")
		s = regexp.MustCompile(`(\(a table\)\s*)+`).ReplaceAllString(s, "(it showed a table)\n")
	}
	s = inlineCodeRe.ReplaceAllStringFunc(s, func(m string) string {
		inner := strings.TrimSpace(m[1 : len(m)-1])
		if inner == "" || len(inner) > 40 || strings.ContainsAny(inner, "{}();=<>$|&") {
			return "some code"
		}
		return inner
	})
	s = imageRe.ReplaceAllString(s, "an image")
	s = linkRe.ReplaceAllString(s, "$1")
	s = urlRe.ReplaceAllString(s, "a link")
	s = ruleRe.ReplaceAllString(s, "")
	s = headingRe.ReplaceAllString(s, "")
	s = bulletRe.ReplaceAllString(s, "")
	s = quoteRe.ReplaceAllString(s, "")
	for range 2 { // nested emphasis
		s = emphasisRe.ReplaceAllString(s, "$2")
	}
	// One line: each former line ends a sentence.
	var parts []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			continue
		}
		if !strings.ContainsAny(l[len(l)-1:], ".!?:;,)") {
			l += "."
		}
		parts = append(parts, l)
	}
	s = strings.Join(parts, " ")
	s = collapseNotes(s)
	return cut(s, limit)
}

// collapseNotes says "it showed some code" once for several blocks in a row.
func collapseNotes(s string) string {
	for strings.Contains(s, codeNote+" "+codeNote) {
		s = strings.ReplaceAll(s, codeNote+" "+codeNote, codeNote)
	}
	return s
}

// cut shortens s to about limit characters, at the end of a sentence when one
// ends past half of limit, else at a word, and says there is more.
func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head := s[:limit]
	if i := strings.LastIndexAny(head, ".!?"); i > limit/2 {
		return head[:i+1] + " And more."
	}
	if i := strings.LastIndexByte(head, ' '); i > 0 {
		head = head[:i]
	}
	return strings.TrimRight(head, " ,;:") + "... and more."
}

// ago says how long ago t was: "just now", "3 minutes ago", "2 hours ago".
func ago(now, t time.Time) string {
	if t.IsZero() {
		return "a while ago"
	}
	d := now.Sub(t)
	switch {
	case d < 45*time.Second:
		return "just now"
	case d < 90*time.Second:
		return "a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Round(time.Minute)/time.Minute))
	case d < 90*time.Minute:
		return "an hour ago"
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Round(time.Hour)/time.Hour))
	case d < 48*time.Hour:
		return "a day ago"
	}
	return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
}

// spokenDuration says a length of time: "a minute", "12 minutes".
func spokenDuration(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return "a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Round(time.Minute)/time.Minute))
	case d < 90*time.Minute:
		return "an hour"
	}
	return fmt.Sprintf("%d hours", int(d.Round(time.Hour)/time.Hour))
}

// count says "one session", "3 sessions".
func count(n int, one, many string) string {
	if n == 1 {
		return "one " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// joinAnd joins "a", "b and c".
func joinAnd(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}
