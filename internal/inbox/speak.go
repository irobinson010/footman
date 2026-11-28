package inbox

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// How much of one message is spoken, in characters, and how many messages one
// reading speaks before saying how many more there are.
const (
	MaxSpokenChars = 400
	MaxSpoken      = 5
)

// chatSource reports whether messages from source are said as "<source>,
// from <sender>: <text>", which is true of the chat and mail applications
// Classify knows by name. For other applications the title is not a person.
func chatSource(source string) bool {
	for _, k := range known {
		if k.name == source {
			return true
		}
	}
	return false
}

// Spoken renders one message for reading aloud: "Teams, from Sam Lee: can you
// look at the deploy?". The text is cut at MaxSpokenChars.
func Spoken(m Message) string {
	text := spokenText(m.Text)
	var s string
	switch {
	case chatSource(m.Source) && m.Sender != "" && text != "":
		s = fmt.Sprintf("%s, from %s: %s", m.Source, m.Sender, text)
	case chatSource(m.Source) && m.Sender != "":
		s = fmt.Sprintf("%s, from %s", m.Source, m.Sender)
	case chatSource(m.Source):
		s = fmt.Sprintf("%s: %s", m.Source, text)
	case m.Sender != "" && text != "":
		s = fmt.Sprintf("%s: %s. %s", m.Source, m.Sender, text)
	case m.Sender != "":
		s = fmt.Sprintf("%s: %s", m.Source, m.Sender)
	default:
		s = fmt.Sprintf("%s: %s", m.Source, text)
	}
	return endSentence(s)
}

// spokenText joins a body's lines and cuts it at MaxSpokenChars.
func spokenText(s string) string {
	s = oneLine(s)
	if utf8.RuneCountInString(s) > MaxSpokenChars {
		s = strings.TrimSpace(string([]rune(s)[:MaxSpokenChars])) + " and so on"
	}
	return s
}

func endSentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if r, _ := utf8.DecodeLastRuneInString(s); !strings.ContainsRune(".!?…", r) {
		s += "."
	}
	return s
}

// ReadOut renders msgs, newest first as given, for reading aloud: up to
// MaxSpoken of them, then "And N more." It returns the text and the messages
// that were spoken, in the order they were spoken. With no messages the text
// is empty.
func ReadOut(msgs []Message) (text string, spoken []Message) {
	if len(msgs) == 0 {
		return "", nil
	}
	spoken = msgs[:min(len(msgs), MaxSpoken)]
	parts := make([]string, 0, len(spoken)+1)
	for _, m := range spoken {
		parts = append(parts, Spoken(m))
	}
	if more := len(msgs) - len(spoken); more > 0 {
		parts = append(parts, fmt.Sprintf("And %d more.", more))
	}
	return strings.Join(parts, " "), spoken
}

// Announcement says that msgs have arrived, without their text: "New Teams
// message from Sam Lee." or "3 new Teams messages from Sam Lee. 2 new Slack
// messages from Alex Kim." Messages of one source are counted together, and
// the senders named are the distinct ones, at most two and then a count of
// the others. With ask set it ends with a question ("Read it?" or "Read
// them?") so the follow-up window opens for the answer (ADR-0047).
func Announcement(msgs []Message, ask bool) string {
	if len(msgs) == 0 {
		return ""
	}
	type group struct {
		source  string
		n       int
		senders []string
	}
	var groups []*group
	for _, m := range msgs {
		var g *group
		for _, x := range groups {
			if x.source == m.Source {
				g = x
			}
		}
		if g == nil {
			g = &group{source: m.Source}
			groups = append(groups, g)
		}
		g.n++
		if m.Sender != "" && chatSource(m.Source) && !contains(g.senders, m.Sender) {
			g.senders = append(g.senders, m.Sender)
		}
	}
	var parts []string
	for _, g := range groups {
		if !chatSource(g.source) {
			if g.n == 1 {
				parts = append(parts, "New notification from "+g.source+".")
			} else {
				parts = append(parts, fmt.Sprintf("%d new notifications from %s.", g.n, g.source))
			}
			continue
		}
		var s string
		if g.n == 1 {
			s = "New " + g.source + " message"
		} else {
			s = fmt.Sprintf("%d new %s messages", g.n, g.source)
		}
		if who := nameList(g.senders); who != "" {
			s += " from " + who
		}
		parts = append(parts, s+".")
	}
	out := strings.Join(parts, " ")
	if ask {
		if len(msgs) == 1 {
			out += " Read it?"
		} else {
			out += " Read them?"
		}
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// nameList joins up to two names with "and", and counts the rest.
func nameList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	others := len(names) - 2
	word := "others"
	if others == 1 {
		word = "other"
	}
	return fmt.Sprintf("%s, %s and %d %s", names[0], names[1], others, word)
}
