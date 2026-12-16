package main

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/teambition/rrule-go"
)

// vevent is one VEVENT as read from a file, its times tied to their zones.
// A recurring event is one vevent (the master) plus one per changed
// occurrence (an override, with RECURRENCE-ID).
type vevent struct {
	uid         string
	summary     string
	location    string
	description string
	start       dt
	end         *dt
	dur         *icalDuration
	rrules      []string
	rdates      []dt
	exdates     []dt
	recurID     *dt
	cancelled   bool
	transparent bool
	opaque      bool // TRANSP:OPAQUE was written (it is the default)
	calendar    string
}

// event is one occurrence, as the tools show it.
type event struct {
	UID      string
	Title    string
	Location string
	Notes    string
	Start    time.Time // for an all-day event, the start of its first day
	End      time.Time // exclusive
	AllDay   bool
	Calendar string // the calendar's own name, or the account's for a feed
	Account  string
	// Busy is whether the event makes the time busy: a timed event unless
	// it is marked free (TRANSP:TRANSPARENT), an all-day event only when it
	// is marked busy (holidays and birthdays are not).
	Busy bool
}

// readEvents collects every VEVENT of every VCALENDAR in root.
func readEvents(root *component, local *time.Location, calendar string) []vevent {
	var out []vevent
	for _, cal := range root.Children {
		if cal.Name != "VCALENDAR" {
			continue
		}
		zs := newZones(cal, local)
		for _, c := range cal.Children {
			if c.Name != "VEVENT" {
				continue
			}
			if v, ok := readVEvent(c, zs); ok {
				v.calendar = calendar
				out = append(out, v)
			}
		}
	}
	return out
}

func readVEvent(c *component, zs *zones) (vevent, bool) {
	p, ok := c.first("DTSTART")
	if !ok {
		return vevent{}, false
	}
	start, err := parseDT(p.Value, p.param("TZID"), p.param("VALUE"), zs)
	if err != nil {
		return vevent{}, false
	}
	v := vevent{
		uid:         strings.TrimSpace(c.value("UID")),
		summary:     unescapeText(c.value("SUMMARY")),
		location:    unescapeText(c.value("LOCATION")),
		description: unescapeText(c.value("DESCRIPTION")),
		start:       start,
		cancelled:   strings.EqualFold(strings.TrimSpace(c.value("STATUS")), "CANCELLED"),
	}
	switch strings.ToUpper(strings.TrimSpace(c.value("TRANSP"))) {
	case "TRANSPARENT":
		v.transparent = true
	case "OPAQUE":
		v.opaque = true
	}
	if p, ok := c.first("DTEND"); ok {
		if e, err := parseDT(p.Value, p.param("TZID"), p.param("VALUE"), zs); err == nil {
			v.end = &e
		}
	} else if p, ok := c.first("DURATION"); ok {
		if d, err := parseDuration(p.Value); err == nil {
			v.dur = &d
		}
	}
	for _, rp := range c.all("RRULE") {
		v.rrules = append(v.rrules, rp.Value)
	}
	for _, rp := range c.all("RDATE") {
		v.rdates = append(v.rdates, parseDTs(rp, zs)...)
	}
	for _, rp := range c.all("EXDATE") {
		v.exdates = append(v.exdates, parseDTs(rp, zs)...)
	}
	if p, ok := c.first("RECURRENCE-ID"); ok {
		if r, err := parseDT(p.Value, p.param("TZID"), p.param("VALUE"), zs); err == nil {
			v.recurID = &r
		}
	}
	return v, true
}

// icalDuration is a DURATION value: nominal days (which follow the clock
// across a daylight-saving change) and exact seconds.
type icalDuration struct {
	days int
	secs int
}

// parseDuration reads P1D, PT1H30M, P2W, -PT15M, P1DT2H.
func parseDuration(s string) (icalDuration, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg = true
		s = s[1:]
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	}
	if !strings.HasPrefix(s, "P") || len(s) < 3 {
		return icalDuration{}, errors.New("bad duration")
	}
	s = s[1:]
	var d icalDuration
	inTime := false
	num := ""
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			num += string(c)
		case c == 'T':
			inTime = true
		default:
			n, err := strconv.Atoi(num)
			if err != nil || n > 100000 {
				return icalDuration{}, errors.New("bad duration")
			}
			num = ""
			switch {
			case c == 'W' && !inTime:
				d.days += 7 * n
			case c == 'D' && !inTime:
				d.days += n
			case c == 'H' && inTime:
				d.secs += 3600 * n
			case c == 'M' && inTime:
				d.secs += 60 * n
			case c == 'S' && inTime:
				d.secs += n
			default:
				return icalDuration{}, errors.New("bad duration")
			}
		}
	}
	if num != "" {
		return icalDuration{}, errors.New("bad duration")
	}
	if neg {
		d.days, d.secs = -d.days, -d.secs
	}
	return d, nil
}

// rruleKeys are the parts of an RRULE handed to rrule-go. UNTIL is taken
// out and read here, because its zone depends on DTSTART's.
var rruleKeys = map[string]bool{
	"FREQ": true, "INTERVAL": true, "COUNT": true, "WKST": true, "BYSETPOS": true,
	"BYMONTH": true, "BYMONTHDAY": true, "BYYEARDAY": true, "BYWEEKNO": true,
	"BYDAY": true, "BYHOUR": true, "BYMINUTE": true, "BYSECOND": true,
}

// buildRule turns an RRULE value into a rule over wall times starting at
// start. untilWall turns the UNTIL value (a wall time, and whether it was
// written in UTC) into a wall time of DTSTART's zone. When wFrom is not
// zero, only occurrences from wFrom on are wanted, and a rule that allows it
// is started later (see skipAhead).
func buildRule(value string, start, wFrom time.Time, untilWall func(time.Time, bool) time.Time) (*rrule.RRule, error) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "RRULE:")
	var parts []string
	var until time.Time
	for _, part := range strings.Split(value, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.ToUpper(strings.TrimSpace(k))
		v = strings.ToUpper(strings.TrimSpace(v))
		switch {
		case k == "UNTIL":
			w, kind, err := parseWall(v)
			if err != nil {
				return nil, fmt.Errorf("bad UNTIL %q", v)
			}
			if kind == kindDate {
				w = w.Add(24*time.Hour - time.Second) // the whole of that day
			}
			until = untilWall(w, kind == kindUTC)
		case k == "FREQ" && (v == "SECONDLY" || v == "MINUTELY"):
			// Not a calendar event anyone keeps; expanding it over a range
			// could take a very long time.
			return nil, errors.New("frequency not supported")
		case rruleKeys[k]:
			parts = append(parts, k+"="+v)
		}
	}
	opt, err := rrule.StrToROptionInLocation(strings.Join(parts, ";"), time.UTC)
	if err != nil {
		return nil, err
	}
	// rrule-go goes wrong for a start about three centuries back, which
	// Outlook writes in every VTIMEZONE (1601). A yearly rule with no COUNT
	// means the same from any year, so it starts in 1904 instead (a leap
	// year, so February 29 stays a real day).
	if start.Year() < 1904 && opt.Freq == rrule.YEARLY && opt.Count == 0 && opt.Interval <= 1 {
		start = time.Date(1904, start.Month(), start.Day(), start.Hour(), start.Minute(), start.Second(), 0, time.UTC)
	}
	opt.Dtstart = skipAhead(opt, start, wFrom)
	if !until.IsZero() {
		opt.Until = until
	}
	return rrule.NewRRule(*opt)
}

// skipAhead moves an hourly rule's start forward by whole intervals to just
// before wFrom, so a rule that started years ago is not stepped through
// hour by hour to reach the asked range (it would hit maxIterations first
// and show nothing). That gives the same occurrences from wFrom on: every
// part of an hourly rule repeats with the interval (its BY parts are either
// filters on the date and hour, or minutes and seconds within the hour), so
// only COUNT, which counts from the real start, and BYSETPOS, kept out to be
// safe, stop it. Other frequencies are left alone: a daily rule from even
// a thousand years back is within the cap.
func skipAhead(opt *rrule.ROption, start, wFrom time.Time) time.Time {
	if wFrom.IsZero() || opt.Freq != rrule.HOURLY || opt.Count != 0 || len(opt.Bysetpos) != 0 {
		return start
	}
	step := int64(max(opt.Interval, 1)) * 3600
	k := (wFrom.Unix()-start.Unix())/step - 1 // stay a whole step early
	if k <= 0 {
		return start
	}
	return time.Unix(start.Unix()+k*step, int64(start.Nanosecond())).In(start.Location())
}

const (
	// maxOccurrences caps one recurring event inside one range.
	maxOccurrences = 2000
	// maxIterations caps the steps of one rule inside one range (an hourly
	// rule from years ago is the slow case).
	maxIterations = 500000
	// wallMargin widens a range in wall time, so every zone (UTC-12 to
	// UTC+14) is covered before the real instants are compared.
	wallMargin = 26 * time.Hour
)

// expandBudget is the most time one expand spends searching recurrence
// rules. A rule that can never match again (February 30) is searched by
// rrule-go to the year 9999 inside one step, a fraction of a second each;
// a feed or an invitation with thousands of them must not hold a question
// for minutes. Past the budget, the remaining recurring events show only
// their first occurrence. A variable so tests can shorten it.
var expandBudget = 5 * time.Second

// occKeys are the keys an occurrence (or an EXDATE or RECURRENCE-ID) is
// matched by: its instant, and for a date its day.
func instantKey(t time.Time) string { return "i" + strconv.FormatInt(t.Unix(), 10) }
func dateKey(w time.Time) string    { return "d" + w.Format("20060102") }

func (d dt) key(local *time.Location) string {
	if d.date {
		return dateKey(d.wall)
	}
	return instantKey(d.instant(local))
}

// expand returns every occurrence of evs that overlaps [from, to), sorted.
// local is the owner's zone: all-day events and floating times are in it.
func expand(evs []vevent, from, to time.Time, local *time.Location) []event {
	out, _ := expandAll(evs, from, to, local)
	return out
}

// expandAll is expand, and also counts the recurring events whose rules
// could not be worked out in full (the step cap or the time budget), so
// some of their occurrences may be missing.
func expandAll(evs []vevent, from, to time.Time, local *time.Location) ([]event, int) {
	type group struct {
		masters   []*vevent
		overrides []*vevent
	}
	groups := map[string]*group{}
	var order []string
	for i := range evs {
		v := &evs[i]
		key := v.calendar + "\x00" + v.uid
		if v.uid == "" {
			key = fmt.Sprintf("%s\x00#%d", v.calendar, i)
		}
		g := groups[key]
		if g == nil {
			g = &group{}
			groups[key] = g
			order = append(order, key)
		}
		if v.recurID != nil {
			g.overrides = append(g.overrides, v)
		} else {
			g.masters = append(g.masters, v)
		}
	}
	var out []event
	cut := 0
	deadline := time.Now().Add(expandBudget)
	for _, key := range order {
		g := groups[key]
		replaced := map[string]bool{}
		for _, o := range g.overrides {
			replaced[o.recurID.key(local)] = true
		}
		for _, m := range g.masters {
			occ, whole := occurrences(m, replaced, from, to, local, deadline)
			out = append(out, occ...)
			if !whole {
				cut++
			}
		}
		for _, o := range g.overrides {
			if o.cancelled {
				continue
			}
			s, e := span(o, o.start, local)
			if overlaps(s, e, from, to) {
				out = append(out, makeEvent(o, s, e))
			}
		}
	}
	for i := range out { // every time is said in the owner's zone
		out[i].Start, out[i].End = out[i].Start.In(local), out[i].End.In(local)
	}
	sortEvents(out)
	return dedupe(out), cut
}

// occurrences expands one master. whole is false when one of its rules was
// cut short by the step cap or the time budget.
func occurrences(m *vevent, replaced map[string]bool, from, to time.Time, local *time.Location, deadline time.Time) (_ []event, whole bool) {
	whole = true
	if m.cancelled {
		return nil, whole
	}
	if len(m.rrules) == 0 && len(m.rdates) == 0 {
		s, e := span(m, m.start, local)
		if overlaps(s, e, from, to) && !replaced[m.start.key(local)] {
			return []event{makeEvent(m, s, e)}, whole
		}
		return nil, whole
	}
	z := m.start.zone
	if m.start.date || z == nil {
		z = goZone{local}
	}
	s0, e0 := span(m, m.start, local)
	length := e0.Sub(s0)
	if length < 0 {
		length = 0
	}
	wFrom := z.wall(from.Add(-length)).Add(-wallMargin)
	wTo := z.wall(to).Add(wallMargin)

	walls := map[time.Time]bool{m.start.wall: true} // DTSTART is always the first
	for _, rv := range m.rrules {
		if time.Now().After(deadline) {
			whole = false
			break // out of time: DTSTART and the RDATEs still count
		}
		r, err := buildRule(rv, m.start.wall, wFrom, func(u time.Time, utc bool) time.Time {
			if utc && !m.start.date {
				return z.wall(u)
			}
			if m.start.date {
				return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
			}
			return u
		})
		if err != nil {
			continue // a rule nobody can read: the event shows once, at DTSTART
		}
		// Stop at the end of the range: a rule that can never match again
		// must not be searched to the year 9999.
		if r.GetUntil().IsZero() || r.GetUntil().After(wTo) {
			r.Until(wTo)
		}
		next := r.Iterator()
		n := 0
		for w, ok := next(); ok; w, ok = next() {
			n++
			if n > maxIterations || (n%4096 == 0 && time.Now().After(deadline)) {
				whole = false
				break
			}
			if w.Before(wFrom) {
				continue
			}
			if w.After(wTo) {
				break
			}
			walls[w] = true
		}
	}
	for _, rd := range m.rdates {
		if rd.date || m.start.date {
			walls[time.Date(rd.wall.Year(), rd.wall.Month(), rd.wall.Day(), m.start.wall.Hour(), m.start.wall.Minute(), m.start.wall.Second(), 0, time.UTC)] = true
		} else {
			walls[z.wall(rd.instant(local))] = true
		}
	}
	excluded := map[string]bool{}
	for _, x := range m.exdates {
		excluded[x.key(local)] = true
	}
	var list []time.Time
	for w := range walls {
		list = append(list, w)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Before(list[j]) })

	var out []event
	for _, w := range list {
		if len(out) >= maxOccurrences {
			break
		}
		occ := dt{wall: w, date: m.start.date, zone: m.start.zone}
		ik, dk := occ.key(local), dateKey(w)
		if excluded[ik] || excluded[dk] || replaced[ik] || replaced[dk] {
			continue
		}
		s, e := span(m, occ, local)
		if overlaps(s, e, from, to) {
			out = append(out, makeEvent(m, s, e))
		}
	}
	return out, whole
}

// span is the start and end instants of an occurrence of v that starts at
// start.
func span(v *vevent, start dt, local *time.Location) (time.Time, time.Time) {
	s := start.instant(local)
	if start.date {
		days := 1
		switch {
		case v.end != nil:
			if n := int(v.end.wall.Sub(v.start.wall).Hours() / 24); n > 0 {
				days = n
			}
		case v.dur != nil && v.dur.days > 0:
			days = v.dur.days
		}
		e := goZone{local}.instant(start.wall.AddDate(0, 0, days))
		return s, e
	}
	switch {
	case v.end != nil:
		d := v.end.instant(local).Sub(v.start.instant(local))
		if d < 0 {
			d = 0
		}
		return s, s.Add(d)
	case v.dur != nil:
		z := start.zone
		if z == nil {
			z = goZone{local}
		}
		e := z.instant(start.wall.AddDate(0, 0, v.dur.days)).Add(time.Duration(v.dur.secs) * time.Second)
		if e.Before(s) {
			e = s
		}
		return s, e
	}
	return s, s
}

// overlaps reports whether [s, e) touches [from, to). An event with no
// length counts when it starts inside the range.
func overlaps(s, e, from, to time.Time) bool {
	if !e.After(s) {
		return !s.Before(from) && s.Before(to)
	}
	return s.Before(to) && e.After(from)
}

func makeEvent(v *vevent, s, e time.Time) event {
	ev := event{
		UID: v.uid, Title: v.summary, Location: v.location, Notes: v.description,
		Start: s, End: e, AllDay: v.start.date, Calendar: v.calendar,
	}
	if ev.AllDay {
		ev.Busy = v.opaque
	} else {
		ev.Busy = !v.transparent
	}
	return ev
}

// sortEvents orders by start; on the same start, all-day events first,
// then shorter ones, then by title.
func sortEvents(evs []event) {
	sort.SliceStable(evs, func(i, j int) bool {
		a, b := evs[i], evs[j]
		if !a.Start.Equal(b.Start) {
			return a.Start.Before(b.Start)
		}
		if a.AllDay != b.AllDay {
			return a.AllDay
		}
		if !a.End.Equal(b.End) {
			return a.End.Before(b.End)
		}
		return a.Title < b.Title
	})
}

// dedupe drops an occurrence seen twice: the same invitation in two
// calendars, or a server that sent a resource twice. evs is sorted.
func dedupe(evs []event) []event {
	seen := map[string]bool{}
	out := evs[:0]
	for _, e := range evs {
		if e.UID != "" {
			k := e.UID + "\x00" + strconv.FormatInt(e.Start.Unix(), 10)
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, e)
	}
	return out
}
