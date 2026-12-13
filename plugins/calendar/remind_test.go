package main

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func TestReminders(t *testing.T) {
	a, feed, clock := personalApp(t)
	var said []string
	r := newReminder(a, 10*time.Minute, time.Minute, 5*time.Minute, func(s string) { said = append(said, s) })
	ctx := context.Background()

	*clock = clock.Add(5*time.Hour + 45*time.Minute) // 2:45 pm
	r.look(ctx)
	if len(said) != 0 {
		t.Fatalf("too early: %v", said)
	}
	*clock = clock.Add(5 * time.Minute) // 2:50 pm, ten minutes before the dentist
	r.look(ctx)
	*clock = clock.Add(time.Minute)
	r.look(ctx)
	if len(said) != 1 || said[0] != "Dentist in 10 minutes." {
		t.Fatalf("said %v", said)
	}
	*clock = clock.Add(59 * time.Minute) // 3:50 pm, the sync starts at 4
	r.look(ctx)
	if len(said) != 2 || said[1] != "Team sync in 10 minutes." {
		t.Fatalf("said %v", said)
	}
	// Fetched once at the start and once more after five minutes passed.
	if n := feed.fetches.Load(); n < 2 || n > 3 {
		t.Errorf("fetched %d times", n)
	}
}

func TestRemindersTogetherAndNotForAllDay(t *testing.T) {
	feed := newICSServer(t, "personal.ics")
	feed.body.Store(`BEGIN:VCALENDAR
BEGIN:VEVENT
UID:a
SUMMARY:Call with Noah
DTSTART;TZID=America/New_York:20261214T091000
END:VEVENT
BEGIN:VEVENT
UID:b
SUMMARY:Review with Sam Lee
DTSTART;TZID=America/New_York:20261214T090500
END:VEVENT
BEGIN:VEVENT
UID:c
SUMMARY:Holiday
DTSTART;VALUE=DATE:20261215
END:VEVENT
END:VCALENDAR
`)
	a, clock := newTestApp(t, map[string]string{"FOOTMAN_CONFIG_URL": feed.url()})
	*clock = clock.Add(-time.Hour) // 8 am: the holiday starts in 16 hours
	var said []string
	r := newReminder(a, 30*time.Minute, time.Minute, 5*time.Minute, func(s string) { said = append(said, s) })
	r.look(context.Background())
	*clock = clock.Add(time.Hour) // 9 am
	r.look(context.Background())
	if len(said) != 1 || said[0] != "Review with Sam Lee in 5 minutes, and Call with Noah in 10 minutes." {
		t.Fatalf("said %v", said)
	}
}

// Reminders start once per process, however many handshakes offer
// footman/notify, so no reminder is said twice.
func TestRemindersStartOnceAcrossHandshakes(t *testing.T) {
	started := 0
	s := &server{app: &app{}, out: io.Discard, onNotify: func() { started++ }}
	with := request{ID: json.RawMessage(`1`), Method: "initialize", Params: json.RawMessage(`{"capabilities":{"experimental":{"footman":{"extensions":["footman/notify"]}}}}`)}
	without := request{ID: json.RawMessage(`2`), Method: "initialize", Params: json.RawMessage(`{}`)}
	s.initialize(with)
	s.initialize(without)
	s.initialize(with)
	if started != 1 {
		t.Errorf("reminders started %d times, want 1", started)
	}
}
