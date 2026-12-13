package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Everything here makes text to be spoken: "Dentist at 3 pm", "Team sync
// 4 to 4:30 pm", "tomorrow", "Friday". The answers of the tools are spoken
// as they are when a phrase runs a tool without the AI (ADR-0058), so they
// must already read well aloud.

// clean makes text from a calendar safe to show and speak: control and
// invisible format characters (including bidirectional overrides) are
// dropped, white space is collapsed, and it is cut to n characters.
func clean(s string, n int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\uFFFD':
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := b.String()
	if r := []rune(out); len(r) > n {
		cut := string(r[:n])
		if i := strings.LastIndexByte(cut, ' '); i > n/2 {
			cut = cut[:i]
		}
		out = strings.TrimRight(cut, " ,.;:-") + "..."
	}
	return out
}

// title is an event's title for speaking.
func title(e event) string {
	if t := clean(e.Title, 80); t != "" {
		return t
	}
	return "An event with no title"
}

// clock says a time of day: "3 pm", "3:30 pm", "noon", "midnight".
func clock(t time.Time) string {
	h, m := t.Hour(), t.Minute()
	switch {
	case h == 0 && m == 0:
		return "midnight"
	case h == 12 && m == 0:
		return "noon"
	}
	return bareClock(t) + " " + meridiem(t)
}

func bareClock(t time.Time) string {
	h, m := t.Hour()%12, t.Minute()
	if h == 0 {
		h = 12
	}
	if m == 0 {
		return strconv.Itoa(h)
	}
	return fmt.Sprintf("%d:%02d", h, m)
}

func meridiem(t time.Time) string {
	if t.Hour() < 12 {
		return "am"
	}
	return "pm"
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func dayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// dayName says a day relative to today: "today", "tomorrow", "yesterday",
// "Friday" within the coming week, else "Monday, December 21" (with the
// year when it is not this year).
func dayName(d, now time.Time) string {
	d, now = dayStart(d), dayStart(now)
	days := int(math.Round(d.Sub(now).Hours() / 24)) // safe across DST
	switch {
	case days == 0:
		return "today"
	case days == 1:
		return "tomorrow"
	case days == -1:
		return "yesterday"
	case days > 1 && days < 7:
		return d.Weekday().String()
	}
	if d.Year() != now.Year() {
		return d.Format("Monday, January 2, 2006")
	}
	return d.Format("Monday, January 2")
}

// capital makes the first letter upper case.
func capital(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
}

// spanText says when a timed event is: "at 3 pm" (no length), "4 to 4:30
// pm", "11 am to 12:30 pm", "10 pm to tomorrow 1 am".
func spanText(s, e time.Time, now time.Time) string {
	if !e.After(s) {
		return "at " + clock(s)
	}
	end := e
	if !sameDay(s, end) {
		if end.Equal(dayStart(s).AddDate(0, 0, 1)) {
			return clock(s) + " to midnight"
		}
		return clock(s) + " to " + dayName(end, now) + " " + clock(end)
	}
	special := func(t time.Time) bool { return t.Minute() == 0 && (t.Hour() == 0 || t.Hour() == 12) }
	if meridiem(s) == meridiem(end) && !special(s) && !special(end) {
		return bareClock(s) + " to " + bareClock(end) + " " + meridiem(end)
	}
	return clock(s) + " to " + clock(end)
}

// eventText is one event for a day's list. day is the day being read
// out; an event that started before it says so.
func eventText(e event, day, now time.Time, label string) string {
	var b strings.Builder
	b.WriteString(title(e))
	switch {
	case e.AllDay:
		last := e.End.AddDate(0, 0, -1)
		if sameDay(last, day) || !last.After(day) {
			b.WriteString(", all day")
		} else {
			b.WriteString(", all day until " + dayName(last, now))
		}
	case e.Start.Before(dayStart(day)):
		b.WriteString(", until " + whenEnd(e, now))
	default:
		b.WriteString(" " + spanText(e.Start, e.End, now))
	}
	if label != "" {
		b.WriteString(" (" + label + ")")
	}
	return b.String()
}

func whenEnd(e event, now time.Time) string {
	if sameDay(e.End, now) {
		return clock(e.End)
	}
	return dayName(e.End, now) + " " + clock(e.End)
}

// inText says how far away a time is: "in 5 minutes", "in an hour", "in
// 2 hours and 15 minutes"; "" when it is more than a day.
func inText(d time.Duration) string {
	mins := int((d + 59*time.Second) / time.Minute) // round up: "in 1 minute", not "in 0"
	switch {
	case mins <= 0:
		return "now"
	case mins == 1:
		return "in 1 minute"
	case mins < 60:
		return fmt.Sprintf("in %d minutes", mins)
	case mins >= 24*60:
		return ""
	}
	h, m := mins/60, mins%60
	hs := "an hour"
	if h > 1 {
		hs = fmt.Sprintf("%d hours", h)
	}
	switch {
	case m == 0:
		return "in " + hs
	case h == 1:
		return fmt.Sprintf("in 1 hour and %d minutes", m)
	}
	return fmt.Sprintf("in %s and %d minutes", hs, m)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// ---- reading dates and times ----

var weekdays = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "tues": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// parseDay reads one day: "today", "tomorrow", "yesterday", a weekday (the
// next one, today included), or YYYY-MM-DD.
func parseDay(s string, now time.Time) (time.Time, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "on ")
	s = strings.TrimPrefix(s, "this ")
	today := dayStart(now)
	switch s {
	case "", "today":
		return today, nil
	case "tomorrow":
		return today.AddDate(0, 0, 1), nil
	case "yesterday":
		return today.AddDate(0, 0, -1), nil
	}
	next := strings.HasPrefix(s, "next ")
	s = strings.TrimPrefix(s, "next ")
	if wd, ok := weekdays[s]; ok {
		n := (int(wd) - int(today.Weekday()) + 7) % 7
		if next && n == 0 {
			n = 7
		}
		return today.AddDate(0, 0, n), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a day I can read; use YYYY-MM-DD, today, tomorrow or a weekday", s)
}

// maxRangeDays is the longest range one call reads.
const maxRangeDays = 31

// parseRange reads a range of days. It returns the first day and the day
// after the last, and a name for it ("today", "this week").
func parseRange(rng, from, to string, now time.Time) (time.Time, time.Time, string, error) {
	today := dayStart(now)
	if strings.TrimSpace(from) != "" {
		f, err := parseDay(from, now)
		if err != nil {
			return time.Time{}, time.Time{}, "", err
		}
		t := f
		if strings.TrimSpace(to) != "" {
			if t, err = parseDay(to, now); err != nil {
				return time.Time{}, time.Time{}, "", err
			}
		}
		if t.Before(f) {
			return time.Time{}, time.Time{}, "", errors.New("the end date is before the start date")
		}
		end := t.AddDate(0, 0, 1)
		if end.Sub(f) > maxRangeDays*24*time.Hour+time.Hour {
			return time.Time{}, time.Time{}, "", fmt.Errorf("that is more than %d days; ask for a shorter range", maxRangeDays)
		}
		name := dayName(f, now)
		if !sameDay(f, t) {
			name = "from " + dayName(f, now) + " to " + dayName(t, now)
		}
		return f, end, name, nil
	}
	r := strings.ToLower(strings.Join(strings.Fields(rng), " "))
	r = strings.TrimPrefix(r, "the ")
	// Days counted from Monday: 0 is Monday, 6 is Sunday.
	fromMonday := (int(today.Weekday()) + 6) % 7
	switch r {
	case "this week", "week", "rest of the week", "the rest of this week":
		return today, today.AddDate(0, 0, 7-fromMonday), "this week", nil
	case "next week":
		start := today.AddDate(0, 0, 7-fromMonday)
		return start, start.AddDate(0, 0, 7), "next week", nil
	case "this weekend", "weekend":
		if today.Weekday() == time.Sunday {
			return today, today.AddDate(0, 0, 1), "this weekend", nil
		}
		start := today.AddDate(0, 0, 5-fromMonday)
		if today.Weekday() == time.Saturday {
			start = today
		}
		return start, today.AddDate(0, 0, 7-fromMonday), "this weekend", nil
	case "next 7 days", "the next 7 days", "next seven days":
		return today, today.AddDate(0, 0, 7), "in the next 7 days", nil
	}
	d, err := parseDay(r, now)
	if err != nil {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%q is not a range I can read; use today, tomorrow, this week, next week, this weekend, a weekday or a date (YYYY-MM-DD), or from and to", rng)
	}
	return d, d.AddDate(0, 0, 1), dayName(d, now), nil
}

// parseClock reads a time of day: "15:00", "3 pm", "3:30pm", "3", "noon",
// "midnight". A bare hour from 1 to 6 is taken as afternoon, as people
// mean it ("at 3"); 7 to 11 as morning.
func parseClock(s string) (int, int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, ".", "")
	switch s {
	case "noon", "midday":
		return 12, 0, nil
	case "midnight":
		return 0, 0, nil
	}
	mer := ""
	for _, suf := range []string{"am", "pm", "a", "p"} {
		if strings.HasSuffix(s, suf) {
			mer = suf[:1]
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
	}
	hs, ms, hasMin := strings.Cut(s, ":")
	if !hasMin && len(s) == 4 && mer == "" { // 1530
		hs, ms, hasMin = s[:2], s[2:], true
	}
	h, err := strconv.Atoi(hs)
	if err != nil || h < 0 || h > 23 {
		return 0, 0, fmt.Errorf("%q is not a time I can read; use 15:00 or 3 pm", s)
	}
	m := 0
	if hasMin {
		if m, err = strconv.Atoi(ms); err != nil || m < 0 || m > 59 || len(ms) != 2 {
			return 0, 0, fmt.Errorf("%q is not a time I can read; use 15:00 or 3 pm", s)
		}
	}
	switch mer {
	case "a":
		if h > 12 || h == 0 {
			return 0, 0, fmt.Errorf("%q is not a time", s)
		}
		if h == 12 {
			h = 0
		}
	case "p":
		if h > 12 || h == 0 {
			return 0, 0, fmt.Errorf("%q is not a time", s)
		}
		if h != 12 {
			h += 12
		}
	default:
		if !hasMin && h >= 1 && h <= 6 {
			h += 12
		}
	}
	return h, m, nil
}
