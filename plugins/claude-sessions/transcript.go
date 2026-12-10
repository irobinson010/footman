package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// A transcript is one JSON object per line, appended as the session runs,
// and can be tens of megabytes. It is never read whole: readTail reads a
// window from the end, and a larger one only when the answer is not in it,
// up to maxTail.
const (
	firstTail = 256 << 10
	maxTail   = 4 << 20
)

// questionTools are tools whose call means the session is asking the owner
// something and waits for the answer.
var questionTools = map[string]bool{"AskUserQuestion": true, "ExitPlanMode": true}

// tailWant says what to look for.
type tailWant struct {
	title bool // the latest ai-title
	last  bool // the latest assistant text, branch, PR link and pending question
	// messages is how many user and assistant texts to collect (0: none),
	// newest last, up to chars characters in all.
	messages int
	chars    int
	// limit is the most to read from the end (0: maxTail).
	limit int64
}

// message is one user or assistant text.
type message struct {
	Role string // "user" or "assistant"
	Text string
	id   string // the assistant message id, to join its parts
}

// tail is what readTail found.
type tail struct {
	Title    string
	Branch   string
	PR       int
	LastText string
	Asking   bool
	Messages []message // oldest first
}

// line is the part of a transcript line the plugin reads. Everything else,
// including line types it does not know, is ignored.
type line struct {
	Type        string       `json:"type"`
	IsSidechain bool         `json:"isSidechain"`
	IsMeta      bool         `json:"isMeta"`
	GitBranch   string       `json:"gitBranch"`
	AITitle     string       `json:"aiTitle"`
	PRNumber    json.Number  `json:"prNumber"`
	Message     *lineMessage `json:"message"`
}

type lineMessage struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

// blocks returns the content as blocks; a plain string is one text block.
// Content that is neither gives nothing.
func (m *lineMessage) blocks() []block {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	if json.Unmarshal(m.Content, &bs) == nil {
		return bs
	}
	return nil
}

// texts joins the text blocks.
func texts(bs []block) string {
	var parts []string
	for _, b := range bs {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// userText cleans what the owner typed: Claude Code wraps slash commands,
// command output and reminders in tags, which are not something the owner
// said.
func userText(s string) string {
	s = stripTagged(s, "system-reminder")
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "<command-") || strings.HasPrefix(t, "<local-command-") ||
		strings.HasPrefix(t, "[Request interrupted") || strings.HasPrefix(t, "Caveat: ") {
		return ""
	}
	return t
}

// stripTagged removes <tag>...</tag> sections.
func stripTagged(s, tag string) string {
	open, end := "<"+tag+">", "</"+tag+">"
	for {
		i := strings.Index(s, open)
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], end)
		if j < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+j+len(end):]
	}
}

// readTail reads the end of a transcript for what w asks.
func readTail(path string, w tailWant) (tail, error) {
	f, err := os.Open(path) //nolint:gosec // a transcript under the configured folder
	if err != nil {
		return tail{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return tail{}, err
	}
	size := fi.Size()
	limit := int64(maxTail)
	if w.limit > 0 {
		limit = min(w.limit, maxTail)
	}
	var t tail
	for n := int64(firstTail); ; n *= 4 {
		n = min(n, size, limit)
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, size-n); err != nil && err != io.EOF {
			return tail{}, err
		}
		var done bool
		t, done = scanTail(buf, size-n == 0, w)
		if done || n >= size || n >= limit {
			return t, nil
		}
	}
}

// scanTail goes through buf's lines from the last to the first. whole says
// buf starts at the start of the file; otherwise its first line is partial
// and skipped. done reports that everything asked for was found.
func scanTail(buf []byte, whole bool, w tailWant) (tail, bool) {
	var t tail
	if !whole {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			buf = nil
		}
	}
	needTitle, needLast := w.title, w.last
	lastSeen := false // a user or assistant line was seen (for Asking)
	lastID := ""      // the message id of the latest assistant text
	chars := 0
	var msgs []message // newest first while scanning
	collecting := w.messages > 0
	for len(buf) > 0 {
		i := bytes.LastIndexByte(buf[:len(buf)-1], '\n')
		raw := buf[i+1:]
		if i < 0 {
			raw = buf
			buf = nil
		} else {
			buf = buf[:i+1]
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var l line
		if json.Unmarshal(raw, &l) != nil {
			continue // a bad or cut line never stops the scan
		}
		switch l.Type {
		case "ai-title":
			if needTitle && strings.TrimSpace(l.AITitle) != "" {
				t.Title, needTitle = strings.TrimSpace(l.AITitle), false
			}
		case "pr-link":
			if needLast && t.PR == 0 {
				if n, err := l.PRNumber.Int64(); err == nil && n > 0 && n < 1e9 {
					t.PR = int(n)
				}
			}
		case "user", "assistant":
			if l.IsSidechain || l.Message == nil {
				continue
			}
			// The latest reply is complete once a line of another message
			// comes up. (The PR link can be further back; it is looked for
			// in this window only, so a long session is not read further.)
			if needLast && t.LastText != "" && t.Branch != "" && (l.Type == "user" || lastID == "" || l.Message.ID != lastID) {
				needLast = false
			}
			if needLast && t.Branch == "" && l.GitBranch != "" {
				t.Branch = l.GitBranch
			}
			bs := l.Message.blocks()
			if l.Type == "assistant" {
				if needLast && !lastSeen && len(bs) > 0 {
					last := bs[len(bs)-1]
					t.Asking = last.Type == "tool_use" && questionTools[last.Name]
				}
				lastSeen = true
				txt := texts(bs)
				if needLast && txt != "" {
					switch {
					case t.LastText == "":
						t.LastText, lastID = txt, l.Message.ID
					case lastID != "" && l.Message.ID == lastID:
						// Claude Code writes one line per content block, so
						// a reply in several parts is put back together.
						t.LastText = txt + "\n" + t.LastText
					}
				}
				if collecting && txt != "" && !l.IsMeta {
					if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" && l.Message.ID != "" && l.Message.ID == lastIDOf(msgs) {
						msgs[len(msgs)-1].Text = txt + "\n" + msgs[len(msgs)-1].Text
					} else {
						msgs = append(msgs, message{Role: "assistant", Text: txt, id: l.Message.ID})
					}
					chars += len(txt)
				}
			} else {
				// A later user line (a tool result, an answer) means the
				// question, if any, was answered.
				lastSeen = true
				if collecting && !l.IsMeta {
					if txt := userText(texts(bs)); txt != "" {
						msgs = append(msgs, message{Role: "user", Text: txt})
						chars += len(txt)
					}
				}
			}
		}
		if collecting && (len(msgs) >= w.messages || (w.chars > 0 && chars >= w.chars)) {
			collecting = false
		}
		if !needTitle && !needLast && !collecting {
			break
		}
	}
	// Oldest first.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	t.Messages = msgs
	return t, !needTitle && !needLast && !collecting
}

func lastIDOf(ms []message) string { return ms[len(ms)-1].id }
