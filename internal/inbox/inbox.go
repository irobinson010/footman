// Package inbox keeps the notifications other applications posted, in memory
// (ADR-0054). It is a small ring: the last few notifications, dropped after a
// while, never written to disk and never logged. Everything in it is
// untrusted text (ADR-0015); callers that hand it to the AI must say so.
package inbox

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/platform"
)

// Defaults for notifications.keep and notifications.keep_for.
const (
	DefaultMax = 50
	DefaultTTL = 12 * time.Hour
)

// Limits on what is kept of one notification, in characters. Longer text is
// cut; the rest is of no use read aloud.
const (
	maxSender = 200
	maxText   = 2000
)

// dupWindow is how soon an identical notification is taken to be the same
// one posted twice.
const dupWindow = 3 * time.Second

// Message is one notification in the inbox.
type Message struct {
	// ID identifies it within the inbox; later notifications have larger IDs.
	ID uint64
	// Source is where it came from, such as "Teams" (Classify).
	Source string
	// App is the application's own name, such as "Brave".
	App string
	// Sender is the notification's title: the person for a chat message.
	Sender string
	// Text is the notification's body.
	Text string
	// Urgency is the urgency it was posted with.
	Urgency platform.Urgency
	// At is when it arrived.
	At time.Time
	// Read is true once it has been read aloud or handed to the AI.
	Read bool
}

// Filter selects messages. The zero value selects every message.
type Filter struct {
	// Source, if set, keeps only that source (SameSource).
	Source string
	// UnreadOnly keeps only messages not yet read.
	UnreadOnly bool
	// Limit, if positive, keeps at most that many, newest first.
	Limit int
}

// Inbox is the ring of messages. It is safe for concurrent use.
type Inbox struct {
	mu   sync.Mutex
	max  int
	ttl  time.Duration
	now  func() time.Time
	seq  uint64
	msgs []Message // oldest first
	last uint64    // the message most recently read aloud, or 0
}

// New returns an empty inbox holding at most max messages (DefaultMax if not
// positive) for ttl each (DefaultTTL if not positive). now is the clock
// (default time.Now).
func New(max int, ttl time.Duration, now func() time.Time) *Inbox {
	if now == nil {
		now = time.Now
	}
	b := &Inbox{now: now}
	b.Configure(max, ttl)
	return b
}

// Configure changes how many messages are kept and for how long, taking
// effect at once.
func (b *Inbox) Configure(max int, ttl time.Duration) {
	if max <= 0 {
		max = DefaultMax
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.max, b.ttl = max, ttl
	b.pruneLocked()
}

// Add classifies and stores n, dropping the oldest message when the ring is
// full. It reports false, storing nothing, for Footman's own notifications,
// ones with no text, and a repeat of the message just stored.
func (b *Inbox) Add(n platform.IncomingNotification) (Message, bool) {
	if IsOwn(n) {
		return Message{}, false
	}
	m := Message{
		Source: Classify(n),
		App:    strings.TrimSpace(n.App),
		Sender: cut(oneLine(n.Summary), maxSender),
		Text:   cut(strings.TrimSpace(n.Body), maxText),
		At:     n.At, Urgency: n.Urgency,
	}
	if m.Sender == "" && m.Text == "" {
		return Message{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if m.At.IsZero() {
		m.At = b.now()
	}
	b.pruneLocked()
	if i := len(b.msgs) - 1; i >= 0 {
		p := b.msgs[i]
		if p.Source == m.Source && p.Sender == m.Sender && p.Text == m.Text && m.At.Sub(p.At) < dupWindow {
			return Message{}, false
		}
	}
	b.seq++
	m.ID = b.seq
	b.msgs = append(b.msgs, m)
	if len(b.msgs) > b.max {
		b.msgs = append([]Message(nil), b.msgs[len(b.msgs)-b.max:]...)
	}
	return m, true
}

// List returns the messages f selects, newest first.
func (b *Inbox) List(f Filter) []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	var out []Message
	for i := len(b.msgs) - 1; i >= 0; i-- {
		m := b.msgs[i]
		if f.UnreadOnly && m.Read {
			continue
		}
		if f.Source != "" && !SameSource(m.Source, f.Source) {
			continue
		}
		out = append(out, m)
		if f.Limit > 0 && len(out) == f.Limit {
			break
		}
	}
	return out
}

// Get returns the message with the given ID, if it is still kept.
func (b *Inbox) Get(id uint64) (Message, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	for _, m := range b.msgs {
		if m.ID == id {
			return m, true
		}
	}
	return Message{}, false
}

// MarkRead marks the messages with the given IDs as read. The first ID is
// remembered as the last message read aloud, for "read it again"; pass IDs
// newest first.
func (b *Inbox) MarkRead(ids ...uint64) {
	if len(ids) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.msgs {
		for _, id := range ids {
			if b.msgs[i].ID == id {
				b.msgs[i].Read = true
			}
		}
	}
	b.last = ids[0]
}

// Last returns the message most recently marked read, if it is still kept.
func (b *Inbox) Last() (Message, bool) {
	b.mu.Lock()
	id := b.last
	b.mu.Unlock()
	if id == 0 {
		return Message{}, false
	}
	return b.Get(id)
}

// Clear removes the messages f selects (Limit is ignored) and returns how
// many it removed.
func (b *Inbox) Clear(f Filter) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	kept := b.msgs[:0]
	n := 0
	for _, m := range b.msgs {
		if (!f.UnreadOnly || !m.Read) && (f.Source == "" || SameSource(m.Source, f.Source)) {
			n++
			continue
		}
		kept = append(kept, m)
	}
	b.msgs = kept
	return n
}

// Counts returns how many messages are kept and how many of them are unread.
func (b *Inbox) Counts() (total, unread int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	for _, m := range b.msgs {
		if !m.Read {
			unread++
		}
	}
	return len(b.msgs), unread
}

// pruneLocked drops messages older than the ttl and any beyond the maximum.
func (b *Inbox) pruneLocked() {
	cut := b.now().Add(-b.ttl)
	i := 0
	for i < len(b.msgs) && b.msgs[i].At.Before(cut) {
		i++
	}
	if over := len(b.msgs) - i - b.max; over > 0 {
		i += over
	}
	if i > 0 {
		b.msgs = append([]Message(nil), b.msgs[i:]...)
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
