package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/plugins/host"
)

func TestPluginAnnounceSpeaksWhenItCanAndShowsOtherwise(t *testing.T) {
	type shown struct{ title, body string }
	for _, tc := range []struct {
		name      string
		n         host.Notice
		canSpeak  bool
		wantSaid  string
		wantShown *shown
	}{
		{"spoken", host.Notice{Name: "Signal", Text: "New message from Kate.", Speak: true}, true, "New message from Kate.", nil},
		{"busy, so shown", host.Notice{Name: "Signal", Text: "New message from Kate.", Speak: true}, false, "", &shown{"Signal", "New message from Kate."}},
		{"not asked to speak", host.Notice{Name: "Signal", Title: "Inbox", Text: "Hi."}, true, "", &shown{"Signal: Inbox", "Hi."}},
	} {
		said := make(chan string, 1)
		showed := make(chan shown, 1)
		announce := pluginAnnounce(
			func(text string) bool {
				if tc.canSpeak {
					said <- text
				}
				return tc.canSpeak
			},
			func(title, body string) { showed <- shown{title, body} })
		announce(tc.n)
		select {
		case got := <-said:
			if got != tc.wantSaid {
				t.Errorf("%s: said %q", tc.name, got)
			}
		case got := <-showed:
			if tc.wantShown == nil || got != *tc.wantShown {
				t.Errorf("%s: shown %+v", tc.name, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: nothing happened", tc.name)
		}
	}
}

// The events a plugin may subscribe to are few and carry no message text.
func TestPluginEventsForwardOnlyCountsAndNames(t *testing.T) {
	b := bus.New()
	defer b.Close()
	src := pluginEvents{b: b}
	if got := src.Names(); len(got) != 2 {
		t.Fatalf("names = %v", got)
	}
	got := make(chan json.RawMessage, 4)
	cancel := src.Subscribe("inbox.changed", func(d json.RawMessage) { got <- d })
	bus.Publish(b, core.InboxChanged, core.InboxChange{Source: "Signal", Total: 3, Unread: 2})
	select {
	case d := <-got:
		if string(d) != `{"source":"Signal","total":3,"unread":2}` {
			t.Errorf("event = %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	cancel()
}
