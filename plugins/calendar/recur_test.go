package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teambition/rrule-go"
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
	// A ceiling for a runaway search, not a benchmark: the expansion itself
	// takes well under a second, but -race on a loaded CI machine runs it
	// several times slower, and a real runaway never finishes.
	if d := time.Since(start); d > 20*time.Second {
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

const customEastern = "BEGIN:VTIMEZONE\nTZID:My Eastern\n" +
	"BEGIN:STANDARD\nDTSTART:16011104T020000\nRRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=11\nTZOFFSETFROM:-0400\nTZOFFSETTO:-0500\nEND:STANDARD\n" +
	"BEGIN:DAYLIGHT\nDTSTART:16010311T020000\nRRULE:FREQ=YEARLY;BYDAY=2SU;BYMONTH=3\nTZOFFSETFROM:-0500\nTZOFFSETTO:-0400\nEND:DAYLIGHT\n" +
	"END:VTIMEZONE\n"

// A zone known only from the file's VTIMEZONE reads a time in the
// spring-forward gap as goZone does: 2:30 becomes 3:30 in the new time.
func TestVTimezoneGapIsReadWithTheOffsetBefore(t *testing.T) {
	src := "BEGIN:VCALENDAR\n" + customEastern +
		"BEGIN:VEVENT\nUID:a\nSUMMARY:Before\nDTSTART;TZID=My Eastern:20260308T013000\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:b\nSUMMARY:Gap\nDTSTART;TZID=My Eastern:20260308T023000\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:c\nSUMMARY:After\nDTSTART;TZID=My Eastern:20260308T033000\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:d\nSUMMARY:Summer\nDTSTART;TZID=My Eastern:20260701T090000\nEND:VEVENT\n" +
		"END:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	evs := readEvents(root, time.UTC, "c")
	got := map[string]string{}
	for _, e := range expand(evs, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), time.UTC) {
		got[e.Title] = e.Start.UTC().Format("01-02 15:04Z")
	}
	want := map[string]string{"Before": "03-08 06:30Z", "Gap": "03-08 07:30Z", "After": "03-08 07:30Z", "Summer": "07-01 13:00Z"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

// A VTIMEZONE whose observance recurs daily from 1601 is not a time zone;
// its rule is ignored rather than searched from 1601 for every time read.
func TestVTimezoneWithADailyRuleIsCheap(t *testing.T) {
	src := "BEGIN:VCALENDAR\nBEGIN:VTIMEZONE\nTZID:Odd\n" +
		"BEGIN:STANDARD\nDTSTART:16010101T000000\nRRULE:FREQ=DAILY\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0100\nEND:STANDARD\n" +
		"BEGIN:DAYLIGHT\nDTSTART:16010101T120000\nRRULE:FREQ=HOURLY\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:DAYLIGHT\n" +
		"END:VTIMEZONE\n" +
		"BEGIN:VEVENT\nUID:a\nSUMMARY:Daily\nDTSTART;TZID=Odd:20260101T090000\nRRULE:FREQ=DAILY\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	evs := readEvents(root, time.UTC, "c")
	start := time.Now()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got := expand(evs, from, from.AddDate(0, 0, 31), time.UTC)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
	if len(got) != 31 {
		t.Errorf("got %d occurrences, want 31", len(got))
	}
}

// Many rules that can never match again (each searched to the year 9999
// by rrule-go) stop at the time budget, and an ordinary event is still read.
func TestManyImpossibleRulesStopAtTheBudget(t *testing.T) {
	old := expandBudget
	expandBudget = 300 * time.Millisecond
	defer func() { expandBudget = old }()
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\n")
	for i := range 200 {
		fmt.Fprintf(&b, "BEGIN:VEVENT\nUID:never-%d\nSUMMARY:Never\nDTSTART:19000101T090000Z\nRRULE:FREQ=HOURLY;BYMONTH=2;BYMONTHDAY=30\nEND:VEVENT\n", i)
	}
	b.WriteString("BEGIN:VEVENT\nUID:once\nSUMMARY:Dentist\nDTSTART:20261214T150000Z\nDTEND:20261214T153000Z\nEND:VEVENT\nEND:VCALENDAR\n")
	root, err := parseICS(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	evs := readEvents(root, time.UTC, "c")
	start := time.Now()
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	got := expand(evs, from, from.AddDate(0, 0, 1), time.UTC)
	// A ceiling for a runaway search, not a benchmark: the expansion itself
	// takes well under a second, but -race on a loaded CI machine runs it
	// several times slower, and a real runaway never finishes.
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s", d)
	}
	if len(got) != 1 || got[0].Title != "Dentist" {
		t.Errorf("got %v", brief(got, time.UTC))
	}
}

// Events read once (a feed's copy in memory) are expanded by a question and
// the reminders at the same time; a zone from the file's VTIMEZONE must be
// safe for that (run with -race).
func TestVTimezoneZoneIsSafeToShare(t *testing.T) {
	// An old rule that ended (UNTIL) is the case where rrule-go writes to
	// the rule as it reads it.
	src := "BEGIN:VCALENDAR\n" + strings.Replace(customEastern, "END:VTIMEZONE\n",
		"BEGIN:DAYLIGHT\nDTSTART:19870405T020000\nRRULE:FREQ=YEARLY;BYDAY=1SU;BYMONTH=4;UNTIL=20060402T070000Z\nTZOFFSETFROM:-0500\nTZOFFSETTO:-0400\nEND:DAYLIGHT\nEND:VTIMEZONE\n", 1) +
		"BEGIN:VEVENT\nUID:w\nSUMMARY:Weekly\nDTSTART;TZID=My Eastern:20260105T090000\nRRULE:FREQ=WEEKLY\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	evs := readEvents(root, time.UTC, "c")
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	counts := make([]int, 4)
	for i := range counts {
		wg.Go(func() { counts[i] = len(expand(evs, from, from.AddDate(0, 1, 0), time.UTC)) })
	}
	wg.Wait()
	for i, n := range counts {
		if n != 5 {
			t.Errorf("expand %d: %d occurrences, want 5", i, n)
		}
	}
}

// An hourly rule from decades back is started just before the range, so it
// is not stepped through hour by hour to reach it (it used to hit the step
// cap and show nothing), and it keeps its alignment.
func TestOldHourlyRuleIsSkippedAhead(t *testing.T) {
	start := time.Date(1950, 1, 1, 8, 30, 0, 0, time.UTC)
	src := "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:h\nSUMMARY:Every hour\nDTSTART:19500101T083000Z\nRRULE:FREQ=HOURLY\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:f\nSUMMARY:Every five\nDTSTART:19500101T083000Z\nRRULE:FREQ=HOURLY;INTERVAL=5\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:w\nSUMMARY:Weekday nine\nDTSTART:19500101T090000Z\nRRULE:FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:c\nSUMMARY:Counted\nDTSTART:19500101T083000Z\nRRULE:FREQ=HOURLY;COUNT=3\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC) // a Monday
	to := from.AddDate(0, 0, 1)
	got, cut := expandAll(readEvents(root, time.UTC, "c"), from, to, time.UTC)
	if cut != 0 {
		t.Errorf("%d rule(s) cut short", cut)
	}
	var five []time.Time
	n := map[string]int{}
	for _, e := range got {
		n[e.Title]++
		if e.Title == "Every five" {
			five = append(five, e.Start)
		}
	}
	if n["Every hour"] != 24 || n["Weekday nine"] != 1 || n["Counted"] != 0 {
		t.Errorf("counts = %v", n)
	}
	var want []time.Time
	for w := from; w.Before(to); w = w.Add(30 * time.Minute) {
		if w.Sub(start)%(5*time.Hour) == 0 {
			want = append(want, w)
		}
	}
	if fmt.Sprint(five) != fmt.Sprint(want) {
		t.Errorf("every five hours: %v, want %v", five, want)
	}
}

// A rule that cannot be started later (BYSETPOS) keeps the step cap, and
// says it was cut short.
func TestOldHourlyRuleWithSetposIsCutShort(t *testing.T) {
	src := "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:s\nSUMMARY:Half hours\nDTSTART:19900101T000000Z\nRRULE:FREQ=HOURLY;BYMINUTE=0,30;BYSETPOS=1,2\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	got, cut := expandAll(readEvents(root, time.UTC, "c"), from, from.AddDate(0, 0, 1), time.UTC)
	if cut != 1 {
		t.Errorf("cut = %d, want 1 (got %d occurrences)", cut, len(got))
	}
}

func TestSkipAhead(t *testing.T) {
	start := time.Date(1601, 1, 1, 2, 15, 0, 0, time.UTC)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	opt := &rrule.ROption{Freq: rrule.HOURLY, Interval: 7}
	got := skipAhead(opt, start, from)
	if !got.Before(from) || from.Sub(got) > 14*time.Hour {
		t.Errorf("start %v is not just before %v", got, from)
	}
	if (got.Unix()-start.Unix())%(7*3600) != 0 {
		t.Errorf("start %v is not a whole number of intervals after %v", got, start)
	}
	for _, o := range []*rrule.ROption{
		{Freq: rrule.HOURLY, Count: 5},
		{Freq: rrule.HOURLY, Bysetpos: []int{1}},
		{Freq: rrule.DAILY},
	} {
		if got := skipAhead(o, start, from); !got.Equal(start) {
			t.Errorf("%+v: start moved to %v", o, got)
		}
	}
	if got := skipAhead(opt, from, start); !got.Equal(from) {
		t.Errorf("a start after the range moved to %v", got)
	}
}

// Started later, an old hourly rule in a zone with DST still gives exactly
// the occurrences stepping from its real start would, across the clock
// change, with an EXDATE and a moved occurrence (RECURRENCE-ID) inside the
// range.
func TestOldHourlyRuleSkippedAheadKeepsExceptions(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	src := "BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:h\nSUMMARY:Check\n" +
		"DTSTART;TZID=America/New_York:20000103T013000\nDTEND;TZID=America/New_York:20000103T014500\n" +
		"RRULE:FREQ=HOURLY;INTERVAL=5;BYDAY=SA,SU,MO\n" +
		"EXDATE;TZID=America/New_York:20260308T123000\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:h\nSUMMARY:Moved\nRECURRENCE-ID;TZID=America/New_York:20260309T083000\n" +
		"DTSTART;TZID=America/New_York:20260309T090000\nDTEND;TZID=America/New_York:20260309T091500\nEND:VEVENT\nEND:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	// Saturday to Tuesday, over the spring-forward of Sunday 8 March 2026.
	from := time.Date(2026, 3, 7, 0, 0, 0, 0, ny)
	to := time.Date(2026, 3, 10, 0, 0, 0, 0, ny)
	got, cut := expandAll(readEvents(root, ny, "c"), from, to, ny)
	if cut != 0 {
		t.Errorf("%d rule(s) cut short", cut)
	}
	// Step the wall clock from the real start, five hours at a time.
	start := time.Date(2000, 1, 3, 1, 30, 0, 0, time.UTC)
	var want []string
	for w := start; w.Before(time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)); w = w.Add(5 * time.Hour) {
		at := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), 0, 0, ny)
		if at.Hour() != w.Hour() {
			// A wall time the clock skips is the one an hour later.
			at = at.Add(time.Hour)
		}
		if at.Before(from) || (w.Weekday() > time.Monday && w.Weekday() < time.Saturday) {
			continue
		}
		switch w {
		case time.Date(2026, 3, 8, 12, 30, 0, 0, time.UTC): // EXDATE
			continue
		case time.Date(2026, 3, 9, 8, 30, 0, 0, time.UTC): // moved
			want = append(want, "Moved "+time.Date(2026, 3, 9, 9, 0, 0, 0, ny).Format(time.RFC3339))
			continue
		}
		want = append(want, "Check "+at.Format(time.RFC3339))
	}
	var have []string
	for _, e := range got {
		have = append(have, e.Title+" "+e.Start.In(ny).Format(time.RFC3339))
	}
	if strings.Join(have, "\n") != strings.Join(want, "\n") {
		t.Errorf("occurrences:\n%s\nwant:\n%s", strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
}
