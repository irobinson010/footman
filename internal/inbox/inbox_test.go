package inbox_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/inbox"
	"github.com/irobinson010/footman/internal/platform"
)

var t0 = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func note(app, sender, text string) platform.IncomingNotification {
	return platform.IncomingNotification{App: app, Summary: sender, Body: text, Urgency: platform.UrgencyNormal}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		n    platform.IncomingNotification
		want string
	}{
		{"teams in a browser", platform.IncomingNotification{App: "Brave", DesktopEntry: "brave-browser", Origin: "teams.microsoft.com"}, "Teams"},
		{"teams as an installed web app", platform.IncomingNotification{App: "Microsoft Teams", DesktopEntry: "brave-cifhbcnohmdccbgoicgdjpfamggdegmo-Default", Origin: "teams.microsoft.com"}, "Teams"},
		{"installed web app named by the app", platform.IncomingNotification{App: "Microsoft Teams", DesktopEntry: "brave-cifhbcnohmdccbgoicgdjpfamggdegmo-Default"}, "Teams"},
		{"teams-for-linux", platform.IncomingNotification{App: "teams-for-linux", DesktopEntry: "teams-for-linux"}, "Teams"},
		{"teams desktop app by entry", platform.IncomingNotification{App: "Teams", DesktopEntry: "com.microsoft.Teams"}, "Teams"},
		{"a sub-domain of the site", platform.IncomingNotification{App: "Chromium", Origin: "emea.teams.microsoft.com"}, "Teams"},
		{"slack in a browser", platform.IncomingNotification{App: "Brave", Origin: "app.slack.com"}, "Slack"},
		{"slack desktop", platform.IncomingNotification{App: "Slack", DesktopEntry: "slack"}, "Slack"},
		{"outlook web", platform.IncomingNotification{App: "Brave", Origin: "outlook.office.com"}, "Outlook"},
		{"another site", platform.IncomingNotification{App: "Brave", Origin: "news.example.org"}, "news.example.org"},
		{"a browser without a site", platform.IncomingNotification{App: "Brave"}, "Brave"},
		{"an ordinary app", platform.IncomingNotification{App: "Calendar", DesktopEntry: "org.example.calendar"}, "Calendar"},
		{"the entry alone", platform.IncomingNotification{DesktopEntry: "org.example.player"}, "org.example.player"},
		{"nothing", platform.IncomingNotification{}, "Unknown app"},
		{"a look-alike host", platform.IncomingNotification{App: "Brave", Origin: "evilteams.microsoft.com.example.net"}, "evilteams.microsoft.com.example.net"},
	}
	for _, c := range cases {
		if got := inbox.Classify(c.n); got != c.want {
			t.Errorf("%s: Classify = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSourceNames(t *testing.T) {
	for _, s := range []string{"teams", "Teams", "Microsoft Teams", "the teams", "ms-teams"} {
		if !inbox.SameSource("Teams", s) || !inbox.KnownSource(s) {
			t.Errorf("%q should be Teams", s)
		}
	}
	if inbox.SameSource("Teams", "slack") || inbox.KnownSource("calendar") || inbox.KnownSource("email") {
		t.Error("unrelated names matched")
	}
	if !inbox.SameSource("Calendar", "calendar") {
		t.Error("unknown names compare by case-insensitive text")
	}
}

func TestOwnNotificationsAreIgnored(t *testing.T) {
	b := inbox.New(0, 0, nil)
	for _, n := range []platform.IncomingNotification{
		{App: "Footman", Summary: "Ashford", Body: "I opened it"},
		{App: "footman", Summary: "x", Body: "y"},
		{App: "Something", DesktopEntry: "footman", Summary: "x", Body: "y"},
	} {
		if _, ok := b.Add(n); ok {
			t.Errorf("kept %+v", n)
		}
	}
	if total, _ := b.Counts(); total != 0 {
		t.Errorf("total = %d", total)
	}
	if _, ok := b.Add(note("Slack", "", "  ")); ok {
		t.Error("kept an empty notification")
	}
}

func TestRingKeepsTheNewest(t *testing.T) {
	c := &clock{t0}
	b := inbox.New(3, time.Hour, c.Now)
	for i := range 5 {
		c.advance(time.Minute)
		n := note("Slack", "Alex Kim", fmt.Sprintf("message %d", i))
		n.At = c.now
		b.Add(n)
	}
	got := b.List(inbox.Filter{})
	if len(got) != 3 || got[0].Text != "message 4" || got[2].Text != "message 2" {
		t.Errorf("ring = %+v", got)
	}
	if total, unread := b.Counts(); total != 3 || unread != 3 {
		t.Errorf("counts = %d, %d", total, unread)
	}
	// Shrinking the ring applies at once.
	b.Configure(1, time.Hour)
	if got := b.List(inbox.Filter{}); len(got) != 1 || got[0].Text != "message 4" {
		t.Errorf("after Configure: %+v", got)
	}
}

func TestMessagesExpire(t *testing.T) {
	c := &clock{t0}
	b := inbox.New(10, 12*time.Hour, c.Now)
	old := note("Slack", "Alex Kim", "old")
	old.At = c.now
	b.Add(old)
	c.advance(11 * time.Hour)
	fresh := note("Slack", "Alex Kim", "fresh")
	fresh.At = c.now
	b.Add(fresh)
	if got := b.List(inbox.Filter{}); len(got) != 2 {
		t.Fatalf("before expiry: %+v", got)
	}
	c.advance(2 * time.Hour)
	got := b.List(inbox.Filter{})
	if len(got) != 1 || got[0].Text != "fresh" {
		t.Errorf("after 13h: %+v", got)
	}
	if _, ok := b.Get(1); ok {
		t.Error("the expired message is still there")
	}
}

func TestRepeatedNotificationIsOne(t *testing.T) {
	c := &clock{t0}
	b := inbox.New(10, time.Hour, c.Now)
	n := note("Brave", "Sam Lee", "ping")
	n.Origin, n.At = "teams.microsoft.com", c.now
	b.Add(n)
	n.At = c.now.Add(time.Second)
	if _, ok := b.Add(n); ok {
		t.Error("the same notification twice in a second was kept")
	}
	n.At = c.now.Add(10 * time.Second)
	if _, ok := b.Add(n); !ok {
		t.Error("the same words ten seconds later are a new message")
	}
}

func TestFiltersReadAndClear(t *testing.T) {
	c := &clock{t0}
	b := inbox.New(10, time.Hour, c.Now)
	add := func(app, origin, sender, text string) inbox.Message {
		c.advance(10 * time.Second)
		n := note(app, sender, text)
		n.Origin, n.At = origin, c.now
		m, ok := b.Add(n)
		if !ok {
			t.Fatalf("not kept: %+v", n)
		}
		return m
	}
	t1 := add("Brave", "teams.microsoft.com", "Sam Lee", "one")
	add("Slack", "", "Alex Kim", "two")
	t3 := add("Brave", "teams.microsoft.com", "Sam Lee", "three")

	if got := b.List(inbox.Filter{Source: "teams"}); len(got) != 2 || got[0].ID != t3.ID {
		t.Errorf("teams = %+v", got)
	}
	if got := b.List(inbox.Filter{Limit: 2}); len(got) != 2 || got[0].Text != "three" || got[1].Text != "two" {
		t.Errorf("limit = %+v", got)
	}
	b.MarkRead(t3.ID, t1.ID)
	if got := b.List(inbox.Filter{UnreadOnly: true}); len(got) != 1 || got[0].Text != "two" {
		t.Errorf("unread = %+v", got)
	}
	if last, ok := b.Last(); !ok || last.ID != t3.ID {
		t.Errorf("last = %+v, %v", last, ok)
	}
	if n := b.Clear(inbox.Filter{Source: "Microsoft Teams"}); n != 2 {
		t.Errorf("cleared %d", n)
	}
	if got := b.List(inbox.Filter{}); len(got) != 1 || got[0].Source != "Slack" {
		t.Errorf("left = %+v", got)
	}
	if _, ok := b.Last(); ok {
		t.Error("the last message read is gone but Last found it")
	}
	if n := b.Clear(inbox.Filter{}); n != 1 {
		t.Errorf("cleared %d", n)
	}
}

func TestLongTextIsCut(t *testing.T) {
	b := inbox.New(0, 0, nil)
	m, _ := b.Add(note("Slack", strings.Repeat("n", 500), strings.Repeat("x", 5000)))
	if len([]rune(m.Sender)) != 200 || len([]rune(m.Text)) != 2000 {
		t.Errorf("sender %d, text %d characters", len([]rune(m.Sender)), len([]rune(m.Text)))
	}
}

func msg(source, sender, text string) inbox.Message {
	return inbox.Message{Source: source, Sender: sender, Text: text}
}

func TestSpoken(t *testing.T) {
	cases := []struct {
		m    inbox.Message
		want string
	}{
		{msg("Teams", "Sam Lee", "can you look at the deploy?"), "Teams, from Sam Lee: can you look at the deploy?"},
		{msg("Teams", "Sam Lee", "ok"), "Teams, from Sam Lee: ok."},
		{msg("Slack", "Alex Kim", "line one\nline two"), "Slack, from Alex Kim: line one line two."},
		{msg("Teams", "Sam Lee", ""), "Teams, from Sam Lee."},
		{msg("Calendar", "Standup in 5 minutes", "Room 4"), "Calendar: Standup in 5 minutes. Room 4."},
		{msg("Calendar", "Standup", ""), "Calendar: Standup."},
	}
	for _, c := range cases {
		if got := inbox.Spoken(c.m); got != c.want {
			t.Errorf("Spoken = %q, want %q", got, c.want)
		}
	}
	long := inbox.Spoken(msg("Teams", "Sam Lee", strings.Repeat("word ", 200)))
	if !strings.HasSuffix(long, "and so on.") || len(long) > 500 {
		t.Errorf("long message: %d characters, ends %q", len(long), long[len(long)-20:])
	}
}

func TestReadOutSpeaksFiveThenCountsTheRest(t *testing.T) {
	var msgs []inbox.Message
	for i := range 8 {
		m := msg("Teams", "Sam Lee", fmt.Sprintf("message %d", i))
		m.ID = uint64(8 - i) // newest first
		msgs = append(msgs, m)
	}
	text, spoken := inbox.ReadOut(msgs)
	if len(spoken) != 5 || spoken[0].ID != 8 || spoken[4].ID != 4 {
		t.Errorf("spoken = %+v", spoken)
	}
	if !strings.HasPrefix(text, "Teams, from Sam Lee: message 0.") || !strings.HasSuffix(text, " And 3 more.") {
		t.Errorf("text = %q", text)
	}
	if text, spoken := inbox.ReadOut(msgs[:2]); strings.Contains(text, "more") || len(spoken) != 2 {
		t.Errorf("two messages: %q", text)
	}
	if text, spoken := inbox.ReadOut(nil); text != "" || spoken != nil {
		t.Errorf("none: %q", text)
	}
}

func TestAnnouncement(t *testing.T) {
	sam, alex, kim, lee := "Sam Lee", "Alex Kim", "Pat Kim", "Jo Lee"
	cases := []struct {
		name string
		msgs []inbox.Message
		want string
	}{
		{"one", []inbox.Message{msg("Teams", sam, "hi")}, "New Teams message from Sam Lee. Read it?"},
		{"one without a sender", []inbox.Message{msg("Teams", "", "hi")}, "New Teams message. Read it?"},
		{"a burst from one person", []inbox.Message{msg("Teams", sam, "a"), msg("Teams", sam, "b"), msg("Teams", sam, "c")}, "3 new Teams messages from Sam Lee. Read them?"},
		{"two people", []inbox.Message{msg("Teams", sam, "a"), msg("Teams", alex, "b"), msg("Teams", sam, "c")}, "3 new Teams messages from Sam Lee and Alex Kim. Read them?"},
		{"four people", []inbox.Message{msg("Teams", sam, "a"), msg("Teams", alex, "b"), msg("Teams", kim, "c"), msg("Teams", lee, "d")}, "4 new Teams messages from Sam Lee, Alex Kim and 2 others. Read them?"},
		{"three people", []inbox.Message{msg("Teams", sam, "a"), msg("Teams", alex, "b"), msg("Teams", kim, "c")}, "3 new Teams messages from Sam Lee, Alex Kim and 1 other. Read them?"},
		{"two apps", []inbox.Message{msg("Teams", sam, "a"), msg("Slack", alex, "b")}, "New Teams message from Sam Lee. New Slack message from Alex Kim. Read them?"},
		{"not a chat app", []inbox.Message{msg("Calendar", "Standup", "")}, "New notification from Calendar. Read it?"},
		{"several of them", []inbox.Message{msg("Calendar", "a", ""), msg("Calendar", "b", "")}, "2 new notifications from Calendar. Read them?"},
	}
	for _, c := range cases {
		if got := inbox.Announcement(c.msgs, true); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := inbox.Announcement([]inbox.Message{msg("Teams", sam, "a")}, false); got != "New Teams message from Sam Lee." {
		t.Errorf("without a question: %q", got)
	}
	if inbox.Announcement(nil, true) != "" {
		t.Error("announced nothing")
	}
}
