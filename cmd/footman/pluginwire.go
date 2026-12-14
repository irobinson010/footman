package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/inbox"
	"github.com/irobinson010/footman/internal/plugins/host"
)

// pluginAnnounce shows a plugin's footman/notify, and speaks it first when
// the plugin asked and Footman is free to (core.Pipeline.SpeakNotice). It
// never blocks the plugin's connection. A spoken line is not also shown.
func pluginAnnounce(speak func(text string) bool, show func(title, body string)) func(host.Notice) {
	return func(n host.Notice) {
		go func() {
			if n.Speak && speak != nil && speak(n.Text) {
				return
			}
			title := n.Name
			if n.Title != "" {
				title = n.Name + ": " + n.Title
			}
			show(title, n.Text)
		}()
	}
}

// pluginEvents offers a plugin the few bus events that carry nothing the
// user said or a message says (footman/events.subscribe, ADR-0058).
type pluginEvents struct{ b *bus.Bus }

var _ host.EventSource = pluginEvents{}

// Names implements host.EventSource.
func (pluginEvents) Names() []string { return []string{"wake", "inbox.changed"} }

// Subscribe implements host.EventSource.
func (e pluginEvents) Subscribe(name string, send func(json.RawMessage)) func() {
	forward := func(v any) {
		if b, err := json.Marshal(v); err == nil {
			send(b)
		}
	}
	switch name {
	case "wake":
		sub := bus.Subscribe(e.b, core.WakeHeard, 16)
		go func() {
			for ev := range sub.C() {
				forward(map[string]any{"at": ev.At.Format(time.RFC3339Nano)})
			}
		}()
		return sub.Close
	case "inbox.changed":
		sub := bus.Subscribe(e.b, core.InboxChanged, 16)
		go func() {
			for ev := range sub.C() {
				forward(ev.Data) // the source's name and the counts, never the text
			}
		}()
		return sub.Close
	}
	return func() {}
}

// logRejected writes the plugin phrases the router refused to register.
func logRejected(logf func(string, ...any), rejected []core.PhraseRejected) {
	for _, r := range rejected {
		logf("plugins: %s", fmt.Sprint(r))
	}
}

// inboxReader is the part of the pipeline footman/notifications.list reads.
type inboxReader interface {
	InboxFor(sources []string, unreadOnly bool, limit int, markRead bool) ([]inbox.Message, bool)
}

// pluginInbox is host.Config.Notifications over the pipeline's notification
// inbox (ADR-0054, ADR-0087). Before the pipeline exists the inbox is off.
func pluginInbox(get func() inboxReader) func(host.NotificationQuery) ([]host.InboxMessage, bool) {
	return func(q host.NotificationQuery) ([]host.InboxMessage, bool) {
		r := get()
		if r == nil {
			return nil, false
		}
		msgs, on := r.InboxFor(q.Sources, q.UnreadOnly, q.Limit, q.MarkRead)
		out := make([]host.InboxMessage, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, host.InboxMessage{ID: m.ID, Source: m.Source, App: m.App, Sender: m.Sender, Text: m.Text, At: m.At, Read: m.Read})
		}
		return out, on
	}
}
