package main

import (
	"strings"
	"testing"
	"time"
)

func TestClockAndSpans(t *testing.T) {
	_, ny := testNow(t)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 14, h, m, 0, 0, ny) }
	now := at(9, 0)
	for _, c := range []struct {
		s, e time.Time
		want string
	}{
		{at(15, 0), at(15, 0), "at 3 pm"},
		{at(16, 0), at(16, 30), "4 to 4:30 pm"},
		{at(11, 0), at(12, 30), "11 am to 12:30 pm"},
		{at(11, 30), at(12, 0), "11:30 am to noon"},
		{at(0, 0), at(1, 0), "midnight to 1 am"},
		{at(23, 0), at(24, 0), "11 pm to midnight"},
		{at(22, 0), at(25, 30), "10 pm to tomorrow 1:30 am"},
		{at(9, 5), at(9, 50), "9:05 to 9:50 am"},
	} {
		if got := spanText(c.s, c.e, now); got != c.want {
			t.Errorf("%s-%s = %q, want %q", c.s.Format("15:04"), c.e.Format("15:04"), got, c.want)
		}
	}
}

func TestDayNames(t *testing.T) {
	now, ny := testNow(t) // a Monday
	day := func(m time.Month, d, y int) time.Time { return time.Date(y, m, d, 10, 0, 0, 0, ny) }
	for _, c := range []struct {
		d    time.Time
		want string
	}{
		{day(12, 14, 2026), "today"},
		{day(12, 15, 2026), "tomorrow"},
		{day(12, 13, 2026), "yesterday"},
		{day(12, 18, 2026), "Friday"},
		{day(12, 20, 2026), "Sunday"},
		{day(12, 21, 2026), "Monday, December 21"},
		{day(1, 4, 2027), "Monday, January 4, 2027"},
	} {
		if got := dayName(c.d, now); got != c.want {
			t.Errorf("%s = %q, want %q", c.d.Format("2006-01-02"), got, c.want)
		}
	}
	// Across the spring change, days still count right.
	march := time.Date(2026, 3, 7, 23, 30, 0, 0, ny)
	if got := dayName(time.Date(2026, 3, 9, 0, 30, 0, 0, ny), march); got != "Monday" {
		t.Errorf("across DST = %q", got)
	}
}

func TestInText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "now", 30 * time.Second: "in 1 minute", 10 * time.Minute: "in 10 minutes", 9*time.Minute + 10*time.Second: "in 10 minutes",
		time.Hour: "in an hour", 75 * time.Minute: "in 1 hour and 15 minutes", 2 * time.Hour: "in 2 hours",
		150 * time.Minute: "in 2 hours and 30 minutes", 30 * time.Hour: "",
	} {
		if got := inText(d); got != want {
			t.Errorf("%s = %q, want %q", d, got, want)
		}
	}
}

func TestParseClock(t *testing.T) {
	for in, want := range map[string][2]int{
		"15:00": {15, 0}, "3 pm": {15, 0}, "3pm": {15, 0}, "3:30 p.m.": {15, 30}, "12 am": {0, 0}, "12 pm": {12, 0},
		"noon": {12, 0}, "midnight": {0, 0}, "9": {9, 0}, "3": {15, 0}, "09:15": {9, 15}, "1530": {15, 30}, "11am": {11, 0},
	} {
		h, m, err := parseClock(in)
		if err != nil || h != want[0] || m != want[1] {
			t.Errorf("%q = %d:%02d, %v", in, h, m, err)
		}
	}
	for _, bad := range []string{"", "half past", "25:00", "13 pm", "3:7", "0 am"} {
		if _, _, err := parseClock(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseRange(t *testing.T) {
	now, ny := testNow(t) // Monday, December 14
	d := func(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, ny) }
	for _, c := range []struct {
		rng, from, to string
		start, end    time.Time
		name          string
	}{
		{"", "", "", d(14), d(15), "today"},
		{"tomorrow", "", "", d(15), d(16), "tomorrow"},
		{"This Week", "", "", d(14), d(21), "this week"},
		{"next week", "", "", d(21), d(28), "next week"},
		{"this weekend", "", "", d(19), d(21), "this weekend"},
		{"friday", "", "", d(18), d(19), "Friday"},
		{"monday", "", "", d(14), d(15), "today"},
		{"next monday", "", "", d(21), d(22), "Monday, December 21"},
		{"", "2026-12-15", "2026-12-17", d(15), d(18), "from tomorrow to Thursday"},
	} {
		s, e, name, err := parseRange(c.rng, c.from, c.to, now)
		if err != nil || !s.Equal(c.start) || !e.Equal(c.end) || name != c.name {
			t.Errorf("%q %q %q = %s %s %q, %v", c.rng, c.from, c.to, s.Format("01-02"), e.Format("01-02"), name, err)
		}
	}
	// On a Saturday, "this weekend" starts today.
	sat := time.Date(2026, 12, 19, 10, 0, 0, 0, ny)
	if s, e, _, _ := parseRange("weekend", "", "", sat); !s.Equal(d(19)) || !e.Equal(d(21)) {
		t.Errorf("weekend on Saturday = %s..%s", s, e)
	}
	if _, _, _, err := parseRange("", "2026-12-20", "2026-12-10", now); err == nil {
		t.Error("an end before the start was accepted")
	}
}

func TestCleanDropsControlAndInvisibleCharacters(t *testing.T) {
	in := "Team\u202e sync\x00\n\n with \u200bNoah\t" // a right-to-left override, NUL, a zero-width space
	if got := clean(in, 80); got != "Team sync with Noah" {
		t.Errorf("clean = %q", got)
	}
	long := strings.Repeat("word ", 40)
	if got := clean(long, 30); len([]rune(got)) > 33 || !strings.HasSuffix(got, "...") {
		t.Errorf("cut = %q", got)
	}
}
