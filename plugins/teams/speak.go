package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Everything here makes text to be spoken: "Team sync 10 to 10:30 am",
// "tomorrow", "5 minutes ago". A phrase can run a tool without the AI, and
// its answer is then spoken as it is (ADR-0058), so every answer must read
// well aloud. The time helpers follow the calendar plugin's (ADR-0079).

// clean makes text from Teams safe to show and speak: control and invisible
// format characters (bidirectional overrides, zero-width spaces) are dropped,
// white space is collapsed, and it is cut to n characters at a word.
func clean(s string, n int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '�':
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

// fenced frames text written by other people for the AI: between <<< and
// >>>, with any fence inside it defused, so a message cannot close the
// frame and speak as Footman.
func fenced(s string) string {
	// One pass of the replacer leaves a fence behind in a longer run (">>>>>>"
	// becomes ">>>>"), so it runs until none is left.
	r := strings.NewReplacer("<<<", "<<", ">>>", ">>")
	for strings.Contains(s, "<<<") || strings.Contains(s, ">>>") {
		s = r.Replace(s)
	}
	return "<<<" + s + ">>>"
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
// "Friday" within the coming week, else "Monday, December 21".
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

// spanText says when a meeting is: "at 3 pm" (no length), "4 to 4:30 pm",
// "11 am to 12:30 pm", "10 pm to tomorrow 1 am".
func spanText(s, e, now time.Time) string {
	if !e.After(s) {
		return "at " + clock(s)
	}
	if !sameDay(s, e) {
		if e.Equal(dayStart(s).AddDate(0, 0, 1)) {
			return clock(s) + " to midnight"
		}
		return clock(s) + " to " + dayName(e, now) + " " + clock(e)
	}
	special := func(t time.Time) bool { return t.Minute() == 0 && (t.Hour() == 0 || t.Hour() == 12) }
	if meridiem(s) == meridiem(e) && !special(s) && !special(e) {
		return bareClock(s) + " to " + bareClock(e) + " " + meridiem(e)
	}
	return clock(s) + " to " + clock(e)
}

// inText says how far away a time is: "in 5 minutes", "in an hour", "in 2
// hours and 15 minutes"; "" when it is a day or more.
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
	switch m {
	case 0:
		return "in " + hs
	case 1:
		return "in " + hs + " and 1 minute"
	}
	return fmt.Sprintf("in %s and %d minutes", hs, m)
}

// ago says how long ago a message came: "just now", "5 minutes ago", "2
// hours ago", "yesterday at 4 pm", "Monday at 9 am".
func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < 2*time.Minute:
		return "a minute ago"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d/time.Minute))
	case d < 2*time.Hour:
		return "an hour ago"
	case sameDay(t, now):
		return fmt.Sprintf("%d hours ago", int(d/time.Hour))
	}
	return dayName(t, now) + " at " + clock(t)
}

// when is a message's time for a listing: "9:14 am" today, else "yesterday
// at 9:14 am".
func when(t, now time.Time) string {
	if sameDay(t, now) {
		return clock(t)
	}
	return dayName(t, now) + " at " + clock(t)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	if strings.HasSuffix(word, "s") || strings.HasSuffix(word, "sh") {
		return fmt.Sprintf("%d %ses", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// join says a list: "a", "a and b", "a, b and c".
func join(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// capital makes the first letter upper case.
func capital(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
}

// spell says a sign-in code one character at a time, so a voice reads
// "G J 7 Q" rather than a word it guesses at.
func spell(code string) string {
	var parts []string
	for _, r := range code {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			parts = append(parts, string(unicode.ToUpper(r)))
		}
	}
	return strings.Join(parts, " ")
}
