package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Limits on chats.
const (
	// maxChats is how many recent chats are looked at.
	maxChats = 50
	// maxChatMessages is the most messages read_chat reads.
	maxChatMessages = 30
	// membersFor is how long a chat's members are remembered.
	membersFor = 10 * time.Minute
	// chatsFor is how long the chat list is remembered.
	chatsFor = 30 * time.Second
	// maxSendRunes caps an outgoing message.
	maxSendRunes = 4000
)

type user struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

type identitySet struct {
	User        *user `json:"user"`
	Application *user `json:"application"`
}

// name is who a message is from: a person, else an app or bot.
func (s *identitySet) name() string {
	switch {
	case s == nil:
		return ""
	case s.User != nil && s.User.DisplayName != "":
		return s.User.DisplayName
	case s.Application != nil:
		return s.Application.DisplayName
	}
	return ""
}

func (s *identitySet) userID() string {
	if s == nil || s.User == nil {
		return ""
	}
	return s.User.ID
}

type itemBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

// message is a chat or channel message.
type message struct {
	ID              string       `json:"id"`
	MessageType     string       `json:"messageType"`
	CreatedDateTime time.Time    `json:"createdDateTime"`
	DeletedDateTime *time.Time   `json:"deletedDateTime"`
	IsDeleted       bool         `json:"isDeleted"`
	Subject         string       `json:"subject"`
	From            *identitySet `json:"from"`
	Body            itemBody     `json:"body"`
	Attachments     []struct {
		Name        string `json:"name"`
		ContentType string `json:"contentType"`
	} `json:"attachments"`
}

// shown reports whether a message is one a person wrote and that still
// exists (not a system event such as "Kate added Noah").
func (m message) shown() bool {
	return (m.MessageType == "" || m.MessageType == "message") && m.DeletedDateTime == nil && !m.IsDeleted
}

// text is the message as plain text, cut to n characters.
func (m message) text(n int) string {
	t := m.Body.Content
	if !strings.EqualFold(m.Body.ContentType, "text") {
		t = htmlText(t)
	}
	t = clean(t, n)
	if m.Subject != "" {
		t = clean(m.Subject, 120) + ": " + t
	}
	if t == "" && len(m.Attachments) > 0 {
		t = "(an attachment)"
	}
	return t
}

// chat is one of the owner's chats.
type chat struct {
	ID        string `json:"id"`
	Topic     string `json:"topic"`
	ChatType  string `json:"chatType"`
	Viewpoint *struct {
		IsHidden                bool       `json:"isHidden"`
		LastMessageReadDateTime *time.Time `json:"lastMessageReadDateTime"`
	} `json:"viewpoint"`
	LastMessagePreview *message `json:"lastMessagePreview"`

	// name is what the chat is called, worked out by named.
	name string
}

func (c *chat) displayName() string { return c.name }

// unread reports whether the chat's latest message is someone else's and
// came after the owner last read the chat.
func (c *chat) unread(me string) bool {
	p := c.LastMessagePreview
	if p == nil || p.IsDeleted || c.Viewpoint == nil || c.Viewpoint.LastMessageReadDateTime == nil {
		return false
	}
	if me != "" && p.From.userID() == me {
		return false
	}
	return p.CreatedDateTime.After(*c.Viewpoint.LastMessageReadDateTime)
}

// last is when the chat's latest message came.
func (c *chat) last() time.Time {
	if c.LastMessagePreview == nil {
		return time.Time{}
	}
	return c.LastMessagePreview.CreatedDateTime
}

type member struct {
	DisplayName string `json:"displayName"`
	UserID      string `json:"userId"`
}

// teams is the Microsoft Graph route: chats, channels and meetings.
type teams struct {
	g    *graph
	s    Settings
	now  func() time.Time
	loc  *time.Location
	logf func(string, ...any)

	mu       sync.Mutex
	members  map[string]membersEntry
	chats    []*chat
	chatsAt  time.Time
	channels []*channel
	chansAt  time.Time
}

type membersEntry struct {
	list []member
	at   time.Time
}

// listChats returns the owner's recent chats, newest first, each named.
func (t *teams) listChats(ctx context.Context) ([]*chat, error) {
	t.mu.Lock()
	if t.chats != nil && t.now().Sub(t.chatsAt) < chatsFor {
		out := t.chats
		t.mu.Unlock()
		return out, nil
	}
	t.mu.Unlock()
	q := url.Values{
		"$expand":  {"lastMessagePreview"},
		"$orderby": {"lastMessagePreview/createdDateTime desc"},
		"$top":     {"50"},
	}
	var out []*chat
	err := t.g.list(ctx, "/me/chats?"+q.Encode(), t.s.readScopes(), nil, maxChats, func(raw json.RawMessage) bool {
		var c chat
		if json.Unmarshal(raw, &c) == nil && c.ID != "" && (c.Viewpoint == nil || !c.Viewpoint.IsHidden) {
			out = append(out, &c)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].last().After(out[j].last()) })
	me := t.g.auth.who()
	for _, c := range out {
		c.name = t.chatName(ctx, c, me)
	}
	t.mu.Lock()
	t.chats, t.chatsAt = out, t.now()
	t.mu.Unlock()
	return out, nil
}

// chatName names a chat: its topic, else the other people in it.
func (t *teams) chatName(ctx context.Context, c *chat, me identity) string {
	if topic := clean(c.Topic, 80); topic != "" {
		return topic
	}
	// A one-on-one chat whose latest message is the other person's names
	// itself with no further call.
	if c.ChatType == "oneOnOne" && c.LastMessagePreview != nil {
		if f := c.LastMessagePreview.From; f.userID() != "" && f.userID() != me.ID {
			return clean(f.name(), 80)
		}
	}
	var others []string
	for _, m := range t.chatMembers(ctx, c.ID) {
		if m.UserID != "" && m.UserID == me.ID {
			continue
		}
		if n := clean(m.DisplayName, 60); n != "" {
			others = append(others, n)
		}
	}
	switch {
	case len(others) == 0:
		return "a chat with no name"
	case len(others) > 3:
		return join(others[:3]) + " and others"
	}
	return join(others)
}

// chatMembers lists a chat's members, remembered for a while. A failure
// gives none: the chat is still listed, with a plainer name.
func (t *teams) chatMembers(ctx context.Context, id string) []member {
	t.mu.Lock()
	if t.members == nil {
		t.members = map[string]membersEntry{}
	}
	if e, ok := t.members[id]; ok && t.now().Sub(e.at) < membersFor {
		t.mu.Unlock()
		return e.list
	}
	t.mu.Unlock()
	var list []member
	err := t.g.list(ctx, "/chats/"+url.PathEscape(id)+"/members", t.s.readScopes(), nil, 50, func(raw json.RawMessage) bool {
		var m member
		if json.Unmarshal(raw, &m) == nil {
			list = append(list, m)
		}
		return true
	})
	if err != nil {
		t.logf("chat members: %v", err)
		return nil
	}
	t.mu.Lock()
	t.members[id] = membersEntry{list: list, at: t.now()}
	t.mu.Unlock()
	return list
}

// chatMessages reads the newest n messages people wrote in a chat, oldest
// first.
func (t *teams) chatMessages(ctx context.Context, id string, n int) ([]message, error) {
	q := url.Values{"$top": {"50"}, "$orderby": {"createdDateTime desc"}}
	var out []message
	err := t.g.list(ctx, "/chats/"+url.PathEscape(id)+"/messages?"+q.Encode(), t.s.readScopes(), nil, 200, func(raw json.RawMessage) bool {
		var m message
		if json.Unmarshal(raw, &m) == nil && m.shown() {
			out = append(out, m)
		}
		return len(out) < n
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedDateTime.Before(out[j].CreatedDateTime) })
	return out, nil
}

// send posts text to a chat as the owner, with the sending permission
// asked for on its own (ADR-0087).
func (t *teams) send(ctx context.Context, chatID, text string) error {
	body := map[string]any{"body": map[string]any{"contentType": "text", "content": text}}
	return t.g.do(ctx, http.MethodPost, t.g.base+"/chats/"+url.PathEscape(chatID)+"/messages", sendScopes, nil, body, nil)
}

// sendText cleans an outgoing message: control and invisible characters go,
// line breaks stay.
func sendText(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = clean(l, 2*maxSendRunes)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
