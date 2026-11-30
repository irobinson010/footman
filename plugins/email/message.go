package main

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset" // other character sets than UTF-8
	gomail "github.com/emersion/go-message/mail"
	"golang.org/x/net/html"
)

const (
	maxPartBytes = 1 << 20 // read at most this much of one MIME part
	maxFetchSize = 1 << 20 // fetch at most this much of one message from the server
)

// parsed is a message read from its raw bytes.
type parsed struct {
	MessageID   string
	InReplyTo   string
	References  []string
	From        []*mail.Address
	ReplyTo     []*mail.Address
	To          []*mail.Address
	Cc          []*mail.Address
	Subject     string
	Date        time.Time
	Text        string // the readable body, not yet trimmed
	Attachments []string
}

// parseMessage reads headers and the readable text out of an RFC 5322
// message. A message cut short (the server was asked for only its first
// part) still yields what came before the cut.
func parseMessage(raw []byte) (parsed, error) {
	var p parsed
	r, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return p, err
	}
	if r == nil {
		return p, errors.New("the message could not be read")
	}
	h := r.Header
	p.From, _ = h.AddressList("From")
	p.ReplyTo, _ = h.AddressList("Reply-To")
	p.To, _ = h.AddressList("To")
	p.Cc, _ = h.AddressList("Cc")
	for _, l := range [][]*mail.Address{p.From, p.ReplyTo, p.To, p.Cc} {
		decodeNames(l)
	}
	p.Subject, _ = h.Subject()
	p.Date, _ = h.Date()
	p.MessageID = strings.Trim(strings.TrimSpace(h.Get("Message-Id")), "<>")
	p.InReplyTo = strings.Trim(strings.TrimSpace(h.Get("In-Reply-To")), "<>")
	for _, f := range strings.Fields(h.Get("References")) {
		if f = strings.Trim(f, "<>"); f != "" {
			p.References = append(p.References, f)
		}
	}

	var plain, htmlText strings.Builder
	for {
		part, err := r.NextPart()
		if err != nil {
			// io.EOF is the end; any other error is a cut or broken part,
			// and what was read so far is kept.
			break
		}
		switch ph := part.Header.(type) {
		case *gomail.InlineHeader:
			ct, _, _ := ph.ContentType()
			body, _ := io.ReadAll(io.LimitReader(part.Body, maxPartBytes))
			switch ct {
			case "text/plain":
				appendPart(&plain, string(body))
			case "text/html":
				appendPart(&htmlText, htmlToText(string(body)))
			}
		case *gomail.AttachmentHeader:
			name, _ := ph.Filename()
			if name == "" {
				name = "unnamed file"
			}
			p.Attachments = append(p.Attachments, clean(name, 80))
		}
	}
	p.Text = strings.TrimSpace(plain.String())
	if p.Text == "" {
		p.Text = strings.TrimSpace(htmlText.String())
	}
	return p, nil
}

// decodeNames decodes any RFC 2047 words still left in display names.
func decodeNames(list []*mail.Address) {
	dec := &mime.WordDecoder{CharsetReader: charset.Reader}
	for _, a := range list {
		if strings.Contains(a.Name, "=?") {
			if n, err := dec.DecodeHeader(a.Name); err == nil {
				a.Name = n
			}
		}
	}
}

func appendPart(b *strings.Builder, s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	b.WriteString(strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n"))
}

// htmlToText turns an HTML mail body into plain text: block elements become
// line breaks, list items get a dash, scripts and styles disappear, and
// links keep only their text.
func htmlToText(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	skip := 0 // inside script, style or head
	pre := 0  // inside <pre>, where line breaks count
	nl := func(n int) {
		s := b.String()
		have := 0
		for i := len(s) - 1; i >= 0 && s[i] == '\n' && have < n; i-- {
			have++
		}
		for ; have < n; have++ {
			b.WriteByte('\n')
		}
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			return collapseBlank(b.String())
		case html.TextToken:
			if skip > 0 {
				break
			}
			if pre > 0 {
				b.WriteString(string(z.Text()))
			} else {
				b.WriteString(spaceRun.ReplaceAllString(string(z.Text()), " "))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "script", "style", "head", "title":
				skip++
			case "br", "tr":
				nl(1)
			case "pre":
				pre++
				nl(2)
			case "p", "div", "table", "blockquote", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "hr":
				nl(2)
			case "li":
				nl(1)
				b.WriteString("- ")
			case "td", "th":
				b.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "script", "style", "head", "title":
				if skip > 0 {
					skip--
				}
			case "pre":
				if pre > 0 {
					pre--
				}
				nl(1)
			case "p", "div", "tr", "table", "blockquote", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li":
				nl(1)
			}
		}
	}
}

// collapseBlank squeezes runs of spaces inside lines and runs of blank
// lines, and trims each line.
func collapseBlank(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", " ", " ").Replace(s)
	var out []string
	blank := 0
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			blank++
			if blank > 1 || len(out) == 0 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var spaceRun = regexp.MustCompile(`\s+`)

var (
	// "On Mon, 3 Nov 2025 at 10:15, Kate <kate@example.com> wrote:" in the
	// languages mail programs most often write it, possibly over two lines.
	attribution = regexp.MustCompile(`(?i)^(on|le|am|el|il|op|em)\s.{4,200}\b(wrote|a écrit|schrieb|escribió|ha scritto|schreef|escreveu)(\s*:?\s*$|\b.{0,100}:\s*$)`)
	// Outlook's header block that starts a quoted message.
	outlookFrom = regexp.MustCompile(`(?i)^(from|de|von)\s*:\s*\S`)
	outlookNext = regexp.MustCompile(`(?i)^(sent|date|envoy|gesendet|enviado)\w*\s*:`)
	rule        = regexp.MustCompile(`(?i)^\s*(-{2,}\s*(original message|forwarded message|original-nachricht|message d'origine)\s*-{2,}|_{8,}|-{8,})\s*$`)
	sentFrom    = regexp.MustCompile(`(?i)^sent from my \w+( \w+)?\.?$|^get outlook for \w+`)
)

// trimQuoted removes what a person reading a message aloud does not want:
// the quoted earlier mail below a reply, the signature after "-- ", and the
// "Sent from my phone" line. If trimming would leave nothing, the text is
// returned whole.
func trimQuoted(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var keep []string
	for i := 0; i < len(lines); i++ {
		l := strings.TrimRight(lines[i], " \t")
		t := strings.TrimSpace(l)
		switch {
		case l == "--" || l == "-- " || lines[i] == "-- ":
			// The signature delimiter. Everything after it is the signature.
			i = len(lines)
			continue
		case rule.MatchString(t):
			i = len(lines)
			continue
		case attribution.MatchString(t):
			i = len(lines)
			continue
		case i+1 < len(lines) && strings.HasPrefix(strings.ToLower(t), "on ") && !strings.HasSuffix(t, ":") &&
			attribution.MatchString(t+" "+strings.TrimSpace(lines[i+1])):
			// The attribution wrapped onto a second line.
			i = len(lines)
			continue
		case outlookFrom.MatchString(t) && nextMatches(lines, i+1, 3, outlookNext):
			i = len(lines)
			continue
		case strings.HasPrefix(t, ">"):
			continue // a quoted line
		case sentFrom.MatchString(t):
			continue
		}
		keep = append(keep, l)
	}
	out := strings.TrimSpace(collapseBlankKeepIndent(strings.Join(keep, "\n")))
	if out == "" {
		return strings.TrimSpace(text)
	}
	return out
}

func nextMatches(lines []string, from, n int, re *regexp.Regexp) bool {
	for i := from; i < len(lines) && i < from+n; i++ {
		if re.MatchString(strings.TrimSpace(lines[i])) {
			return true
		}
	}
	return false
}

// collapseBlankKeepIndent squeezes runs of blank lines to one.
func collapseBlankKeepIndent(s string) string {
	var out []string
	blank := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
			l = ""
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// capText cuts s to at most max characters at a word boundary. The second
// result says how many characters were left out.
func capText(s string, max int) (string, int) {
	r := []rune(s)
	if len(r) <= max {
		return s, 0
	}
	cut := max
	for i := max; i > max-80 && i > 0; i-- {
		if unicode.IsSpace(r[i]) {
			cut = i
			break
		}
	}
	return strings.TrimRight(string(r[:cut]), " \n\t"), len(r) - cut
}

// clean makes a header value safe to show: no control characters or line
// breaks, one line, at most max characters.
func clean(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max]) + "..."
	}
	return s
}

// addrName is how a person is shown: their name, or the address.
func addrName(a *mail.Address) string {
	if a == nil {
		return "unknown sender"
	}
	if n := clean(a.Name, 80); n != "" {
		return n
	}
	return clean(a.Address, 120)
}
