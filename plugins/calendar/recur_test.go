package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// fixture reads a file of testdata as one calendar.
func fixture(t *testing.T, name, calendar string, local *time.Location) []vevent {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	root, err := parseICS(f)
	if err != nil {
		t.Fatal(err)
	}
	return readEvents(root, local, calendar)
}

// brief is "title start-end" in loc, for comparing lists.
func brief(evs []event, loc *time.Location) []string {
	var out []string
	for _, e := range evs {
		if e.AllDay {
			out = append(out, e.Title+" "+e.Start.In(loc).Format("01-02")+" all day to "+e.End.In(loc).Format("01-02"))
			continue
		}
		out = append(out, e.Title+" "+e.Start.In(loc).Format("01-02 15:04")+"-"+e.End.In(loc).Format("15:04"))
	}
	return out
}

func sameList(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestExpandPersonalWeek(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "personal.ics", "Kate Personal", ny)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, ny)
	got := brief(expand(evs, from, from.AddDate(0, 0, 7), ny), ny)
	sameList(t, got, []string{
		"Planning session about the new office layout with Kate and Noah and everyone from the design team who wants to join 12-14 11:00-12:00",
		"Dentist 12-14 15:00-15:30",
		"Team sync 12-14 16:00-16:30",
		"Gym 12-15 07:00-07:45", // floating: the owner's zone
		"Call with Sam Lee 12-15 15:00-16:00",
		// Lunch is cancelled; Wednesday's sync is an EXDATE.
		"Winter conference 12-16 all day to 12-19",
	})
}

func TestExpandOverridesAndCancelledOccurrences(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "personal.ics", "Kate Personal", ny)
	from := time.Date(2026, 12, 21, 0, 0, 0, 0, ny)
	got := brief(expand(evs, from, from.AddDate(0, 0, 4), ny), ny)
	sameList(t, got, []string{
		// The Monday occurrence moved to 17:00 and was renamed; the 16:00
		// one is gone. Wednesday's is cancelled by its override.
		"Team sync (moved) 12-21 17:00-17:30",
	})
}

func TestExpandYearlyAllDayAndDayBoundaries(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "personal.ics", "p", ny)
	day := time.Date(2027, 1, 15, 0, 0, 0, 0, ny)
	got := expand(evs, day, day.AddDate(0, 0, 1), ny)
	var titles []string
	for _, e := range got {
		titles = append(titles, e.Title)
	}
	if strings.Join(titles, ",") != "Noah's birthday" {
		t.Fatalf("on Jan 15: %v", brief(got, ny))
	}
	if b := got[0]; !b.AllDay || b.Busy || !b.Start.Equal(day) || !b.End.Equal(day.AddDate(0, 0, 1)) {
		t.Errorf("birthday = %+v", b)
	}
	// The day before and after do not show it.
	if n := len(expand(evs, day.AddDate(0, 0, 1), day.AddDate(0, 0, 2), ny)); n != 0 {
		t.Errorf("Jan 16 has %d events", n)
	}
	// The conference is busy (TRANSP:OPAQUE written) and shows on each of
	// its days.
	mid := time.Date(2026, 12, 17, 0, 0, 0, 0, ny)
	got = expand(evs, mid, mid.AddDate(0, 0, 1), ny)
	if len(got) != 1 || got[0].Title != "Winter conference" || !got[0].Busy {
		t.Errorf("Dec 17: %+v", got)
	}
}

func TestExpandAcrossDaylightSavingChange(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "dst.ics", "dst", ny)
	from := time.Date(2026, 3, 6, 0, 0, 0, 0, ny)
	var utc []string
	for _, e := range expand(evs, from, from.AddDate(0, 0, 4), ny) {
		if e.Title == "Standup" {
			utc = append(utc, e.Start.In(ny).Format("01-02 15:04 MST")+"="+e.Start.UTC().Format("15:04Z"))
		}
	}
	// 9:00 every day, before and after the change on Sunday March 8.
	sameList(t, utc, []string{
		"03-06 09:00 EST=14:00Z", "03-07 09:00 EST=14:00Z", "03-08 09:00 EDT=13:00Z", "03-09 09:00 EDT=13:00Z",
	})
	// COUNT=14 ends it on March 15.
	late := expand(evs, time.Date(2026, 3, 15, 0, 0, 0, 0, ny), time.Date(2026, 3, 20, 0, 0, 0, 0, ny), ny)
	var days []string
	for _, e := range late {
		if e.Title == "Standup" {
			days = append(days, e.Start.In(ny).Format("01-02"))
		}
	}
	sameList(t, days, []string{"03-15"})
}

func TestTimeInTheSpringForwardGap(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "dst.ics", "dst", ny)
	day := time.Date(2026, 3, 8, 0, 0, 0, 0, ny)
	for _, e := range expand(evs, day, day.AddDate(0, 0, 1), ny) {
		if e.Title != "In the gap" {
			continue
		}
		// 2:30 does not exist that night; it is read as 3:30 EDT, the
		// time an hour after 1:30 EST (RFC 5545 section 3.3.5).
		if got := e.Start.UTC().Format("15:04"); got != "07:30" {
			t.Errorf("start = %s (%s)", e.Start.In(ny), got)
		}
		return
	}
	t.Fatal("the event in the gap is missing")
}

func TestZonesFromVTimezoneWindowsAndVendorNames(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "dst.ics", "dst", ny)
	find := func(title string, from time.Time, days int) []event {
		var out []event
		for _, e := range expand(evs, from, from.AddDate(0, 0, days), ny) {
			if e.Title == title {
				out = append(out, e)
			}
		}
		return out
	}
	// An Outlook zone name Go does not know: the file's own VTIMEZONE
	// says +01:00 until the last Sunday of March, then +02:00.
	review := find("Review with Kate", time.Date(2026, 3, 19, 0, 0, 0, 0, time.UTC), 30)
	var got []string
	for _, e := range review {
		got = append(got, e.Start.UTC().Format("01-02 15:04Z"))
	}
	// UNTIL=20260410T070000Z (in UTC) includes April 10 at 07:00Z.
	sameList(t, got, []string{"03-20 08:00Z", "03-27 08:00Z", "04-03 07:00Z", "04-10 07:00Z"})

	if e := find("Berlin call", time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC), 1); len(e) != 1 || e[0].Start.UTC().Format("15:04") != "07:00" {
		t.Errorf("Windows zone name: %+v", e)
	}
	if e := find("Old Thunderbird event", time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), 1); len(e) != 1 || e[0].Start.UTC().Format("15:04") != "08:00" {
		t.Errorf("vendor prefix: %+v", e)
	}
	// A zone nobody knows, with no VTIMEZONE: the owner's zone, and the
	// event is kept.
	if e := find("Unknown zone", time.Date(2026, 6, 1, 0, 0, 0, 0, ny), 1); len(e) != 1 || e[0].Start.In(ny).Format("15:04") != "10:00" || e[0].End.Sub(e[0].Start) != time.Hour {
		t.Errorf("unknown zone: %+v", e)
	}
}

func TestMonthlyLastFridayAllDay(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	evs := fixture(t, "dst.ics", "dst", ny)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	var days []string
	for _, e := range expand(evs, from, from.AddDate(0, 2, 0), ny) {
		if e.Title == "Payday" {
			days = append(days, e.Start.In(ny).Format("2006-01-02 Mon"))
		}
	}
	sameList(t, days, []string{"2026-11-27 Fri", "2026-12-25 Fri"})
}

func TestEveryWindowsZoneLoads(t *testing.T) {
	for win, iana := range windowsZones {
		if loadIANA(iana) == nil {
			t.Errorf("%s: %s does not load", win, iana)
		}
	}
}

// A rule that can never match again must not be searched to the year
// 9999, and a minutely rule is not expanded at all.
func TestImpossibleAndTooFrequentRulesAreCheap(t *testing.T) {
	src := "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:x\nSUMMARY:Never\nDTSTART:20200101T090000Z\nRRULE:FREQ=DAILY;BYMONTH=2;BYMONTHDAY=31\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:y\nSUMMARY:Often\nDTSTART:20200101T090000Z\nRRULE:FREQ=MINUTELY\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:z\nSUMMARY:Hourly\nDTSTART:20200101T000000Z\nRRULE:FREQ=HOURLY;INTERVAL=6\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	evs := readEvents(root, time.UTC, "c")
	start := time.Now()
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	got := expand(evs, from, from.AddDate(0, 0, 1), time.UTC)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
	n := map[string]int{}
	for _, e := range got {
		n[e.Title]++
	}
	if n["Never"] != 0 || n["Often"] != 0 || n["Hourly"] != 4 {
		t.Errorf("counts = %v", n)
	}
}

func TestRDateAndExdateAsDate(t *testing.T) {
	src := "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:r\nSUMMARY:Class\n" +
		"DTSTART;TZID=Europe/London:20261201T180000\nDTEND;TZID=Europe/London:20261201T190000\n" +
		"RRULE:FREQ=WEEKLY;COUNT=4\nRDATE;TZID=Europe/London:20261203T180000\nEXDATE;VALUE=DATE:20261215\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	ldn := mustLoc(t, "Europe/London")
	evs := readEvents(root, ldn, "c")
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, ldn)
	got := brief(expand(evs, from, from.AddDate(0, 1, 0), ldn), ldn)
	sameList(t, got, []string{"Class 12-01 18:00-19:00", "Class 12-03 18:00-19:00", "Class 12-08 18:00-19:00", "Class 12-22 18:00-19:00"})
}

func TestSameEventInTwoCalendarsIsReadOnce(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	a := fixture(t, "personal.ics", "one", ny)
	b := fixture(t, "personal.ics", "two", ny)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, ny)
	got := expand(append(a, b...), from, from.AddDate(0, 0, 1), ny)
	if len(got) != 3 {
		t.Errorf("got %v", brief(got, ny))
	}
}
