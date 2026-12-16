package main

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teambition/rrule-go"
)

// Time in a calendar file is "wall time": the numbers on a clock in some
// zone. The plugin keeps wall times as time.Time values in UTC (a stand-in
// with no daylight saving), expands recurrence rules on them, and turns a
// wall time into a real instant through its zone only at the end. That is
// what makes "every Monday at 9" stay at 9 across a daylight-saving change
// (RFC 5545 section 3.3.10).

// zone turns a wall time into an instant and back.
type zone interface {
	instant(wall time.Time) time.Time
	wall(t time.Time) time.Time
}

// goZone is a zone Go knows (an IANA name, UTC, or the owner's local zone).
type goZone struct{ loc *time.Location }

func (z goZone) instant(w time.Time) time.Time {
	t := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), 0, z.loc)
	if asWall(t).Equal(w) {
		return t
	}
	// The clock skips this time (the spring-forward gap). RFC 5545 section
	// 3.3.5 reads it with the offset in force before the change: 2:30 on
	// that night is 3:30 in the new time.
	before := time.Date(w.Year(), w.Month(), w.Day()-1, w.Hour(), w.Minute(), w.Second(), 0, z.loc)
	_, off := before.Zone()
	return w.Add(-time.Duration(off) * time.Second).In(z.loc)
}

func (z goZone) wall(t time.Time) time.Time {
	t = t.In(z.loc)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// asWall reads the clock of t, in its own location, as a wall time.
func asWall(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// observance is one STANDARD or DAYLIGHT block of a VTIMEZONE: from its
// onsets (DTSTART, then its RRULE or RDATEs, all in the wall time before
// the change) the offset is TZOFFSETTO.
type observance struct {
	start time.Time // wall time of the first onset
	// ruleMu guards rule: rrule-go writes to a rule as it reads it, and a
	// feed's events (and their zones) are read by a question and the
	// reminders at once.
	ruleMu     sync.Mutex
	rule       *rrule.RRule
	rdates     []time.Time
	offsetFrom int // seconds east of UTC
	offsetTo   int
}

// lastOnset is the latest onset at or before w, if any.
func (o *observance) lastOnset(w time.Time) (time.Time, bool) {
	var best time.Time
	found := false
	if !o.start.After(w) {
		best, found = o.start, true
	}
	if o.rule != nil {
		o.ruleMu.Lock()
		t := o.rule.Before(w, true)
		o.ruleMu.Unlock()
		if !t.IsZero() && (!found || t.After(best)) {
			best, found = t, true
		}
	}
	for _, r := range o.rdates {
		if !r.After(w) && (!found || r.After(best)) {
			best, found = r, true
		}
	}
	return best, found
}

// vtzZone is a zone defined by the file's own VTIMEZONE, used when the TZID
// is not a name Go knows (a custom or an old Outlook zone).
type vtzZone struct{ obs []*observance }

func (z *vtzZone) offset(w time.Time) int {
	var best *observance
	var bestAt time.Time
	for _, o := range z.obs {
		if t, ok := o.lastOnset(w); ok && (best == nil || t.After(bestAt)) {
			best, bestAt = o, t
		}
	}
	if best != nil {
		// A wall time in the gap the clocks skip (2:30 on the night they go
		// forward at 2 to 3) is read with the offset before the change, as
		// goZone does (RFC 5545 section 3.3.5): it becomes 3:30.
		if gap := best.offsetTo - best.offsetFrom; gap > 0 && w.Before(bestAt.Add(time.Duration(gap)*time.Second)) {
			return best.offsetFrom
		}
		return best.offsetTo
	}
	// Before every onset: the offset in force before the earliest one.
	var earliest *observance
	for _, o := range z.obs {
		if earliest == nil || o.start.Before(earliest.start) {
			earliest = o
		}
	}
	if earliest == nil {
		return 0
	}
	return earliest.offsetFrom
}

func (z *vtzZone) instant(w time.Time) time.Time {
	return w.Add(-time.Duration(z.offset(w)) * time.Second)
}

func (z *vtzZone) wall(t time.Time) time.Time {
	t = t.UTC()
	for _, o := range z.obs {
		for _, off := range []int{o.offsetTo, o.offsetFrom} {
			w := t.Add(time.Duration(off) * time.Second)
			if z.instant(w).Equal(t) {
				return w
			}
		}
	}
	if len(z.obs) > 0 {
		return t.Add(time.Duration(z.obs[0].offsetTo) * time.Second)
	}
	return t
}

// parseVTimezone reads a VTIMEZONE block, or returns nil if it has no
// usable observance.
func parseVTimezone(c *component) *vtzZone {
	z := &vtzZone{}
	for _, ch := range c.Children {
		if ch.Name != "STANDARD" && ch.Name != "DAYLIGHT" {
			continue
		}
		from, err1 := parseOffset(ch.value("TZOFFSETFROM"))
		to, err2 := parseOffset(ch.value("TZOFFSETTO"))
		if err2 != nil {
			continue
		}
		if err1 != nil {
			from = to
		}
		start, _, err := parseWall(ch.value("DTSTART"))
		if err != nil {
			continue
		}
		o := &observance{start: start, offsetFrom: from, offsetTo: to}
		for _, rp := range ch.all("RRULE") {
			// A real change of clocks happens once a year. Any other rule is
			// not a time zone, and a daily or hourly one from 1601 would be
			// searched from 1601 at every time read in this zone.
			if !strings.Contains(strings.ToUpper(strings.ReplaceAll(rp.Value, " ", "")), "FREQ=YEARLY") {
				continue
			}
			// An observance's UNTIL is in UTC; as a wall time it is close
			// enough (within a day) for a zone that ended years ago.
			if r, err := buildRule(rp.Value, start, time.Time{}, func(u time.Time, _ bool) time.Time { return u }); err == nil {
				o.rule = r
				break
			}
		}
		for _, rp := range ch.all("RDATE") {
			for _, v := range strings.Split(rp.Value, ",") {
				if w, _, err := parseWall(v); err == nil {
					o.rdates = append(o.rdates, w)
				}
			}
		}
		z.obs = append(z.obs, o)
	}
	if len(z.obs) == 0 {
		return nil
	}
	return z
}

// parseOffset reads +0100, -0530 or +013045.
func parseOffset(s string) (int, error) {
	s = strings.TrimSpace(s)
	if len(s) != 5 && len(s) != 7 || (s[0] != '+' && s[0] != '-') {
		return 0, errors.New("bad offset")
	}
	h, err1 := strconv.Atoi(s[1:3])
	m, err2 := strconv.Atoi(s[3:5])
	sec := 0
	var err3 error
	if len(s) == 7 {
		sec, err3 = strconv.Atoi(s[5:7])
	}
	if err1 != nil || err2 != nil || err3 != nil || h > 23 || m > 59 || sec > 59 {
		return 0, errors.New("bad offset")
	}
	n := h*3600 + m*60 + sec
	if s[0] == '-' {
		n = -n
	}
	return n, nil
}

// zones resolves the TZID values of one VCALENDAR.
type zones struct {
	local *time.Location
	defs  map[string]*vtzZone
	cache map[string]zone
}

func newZones(cal *component, local *time.Location) *zones {
	z := &zones{local: local, defs: map[string]*vtzZone{}, cache: map[string]zone{}}
	for _, ch := range cal.Children {
		if ch.Name == "VTIMEZONE" {
			if id := strings.TrimSpace(unescapeText(ch.value("TZID"))); id != "" {
				if def := parseVTimezone(ch); def != nil {
					z.defs[id] = def
				}
			}
		}
	}
	// X-WR-TIMEZONE (Google, Apple) names the calendar's zone; it does not
	// change times that carry their own TZID or a Z.
	return z
}

// get is the zone of a TZID, in this order: an IANA name Go knows, the
// same with a vendor prefix taken off ("/mozilla.org/20050126_1/Europe/
// Berlin"), a Windows zone name ("W. Europe Standard Time"), the file's
// own VTIMEZONE, and finally the owner's local zone, so an event is never
// dropped for an unknown zone.
func (z *zones) get(tzid string) zone {
	tzid = strings.TrimSpace(tzid)
	if c, ok := z.cache[tzid]; ok {
		return c
	}
	var out zone
	if loc := loadIANA(tzid); loc != nil {
		out = goZone{loc}
	} else if name, ok := windowsZones[tzid]; ok {
		if loc := loadIANA(name); loc != nil {
			out = goZone{loc}
		}
	}
	if out == nil {
		if def := z.defs[tzid]; def != nil {
			out = def
		} else {
			out = goZone{z.local}
		}
	}
	z.cache[tzid] = out
	return out
}

func loadIANA(name string) *time.Location {
	name = strings.Trim(name, `"' `)
	if name == "" || strings.EqualFold(name, "local") {
		return nil
	}
	if strings.EqualFold(name, "UTC") || strings.EqualFold(name, "GMT") || strings.EqualFold(name, "Z") || name == "Etc/UTC" {
		return time.UTC
	}
	for {
		if loc, err := time.LoadLocation(name); err == nil && strings.Contains(name, "/") {
			return loc
		}
		i := strings.IndexByte(name, '/')
		if i < 0 {
			return nil
		}
		name = name[i+1:]
	}
}

// windowsZones maps the Windows names Outlook and Exchange write as TZID to
// IANA names (from CLDR's windowsZones.xml, the "001" territory). Only the
// common ones; anything else falls back to the file's VTIMEZONE.
var windowsZones = map[string]string{
	"Dateline Standard Time":          "Etc/GMT+12",
	"Hawaiian Standard Time":          "Pacific/Honolulu",
	"Alaskan Standard Time":           "America/Anchorage",
	"Pacific Standard Time":           "America/Los_Angeles",
	"Pacific Standard Time (Mexico)":  "America/Tijuana",
	"US Mountain Standard Time":       "America/Phoenix",
	"Mountain Standard Time":          "America/Denver",
	"Central America Standard Time":   "America/Guatemala",
	"Central Standard Time":           "America/Chicago",
	"Central Standard Time (Mexico)":  "America/Mexico_City",
	"Canada Central Standard Time":    "America/Regina",
	"SA Pacific Standard Time":        "America/Bogota",
	"Eastern Standard Time":           "America/New_York",
	"US Eastern Standard Time":        "America/Indiana/Indianapolis",
	"Atlantic Standard Time":          "America/Halifax",
	"Newfoundland Standard Time":      "America/St_Johns",
	"E. South America Standard Time":  "America/Sao_Paulo",
	"Argentina Standard Time":         "America/Argentina/Buenos_Aires",
	"UTC":                             "UTC",
	"GMT Standard Time":               "Europe/London",
	"Greenwich Standard Time":         "Atlantic/Reykjavik",
	"W. Europe Standard Time":         "Europe/Berlin",
	"Central Europe Standard Time":    "Europe/Budapest",
	"Romance Standard Time":           "Europe/Paris",
	"Central European Standard Time":  "Europe/Warsaw",
	"W. Central Africa Standard Time": "Africa/Lagos",
	"GTB Standard Time":               "Europe/Bucharest",
	"FLE Standard Time":               "Europe/Kiev",
	"E. Europe Standard Time":         "Europe/Chisinau",
	"Israel Standard Time":            "Asia/Jerusalem",
	"South Africa Standard Time":      "Africa/Johannesburg",
	"Turkey Standard Time":            "Europe/Istanbul",
	"Russian Standard Time":           "Europe/Moscow",
	"Arab Standard Time":              "Asia/Riyadh",
	"Arabian Standard Time":           "Asia/Dubai",
	"Iran Standard Time":              "Asia/Tehran",
	"Pakistan Standard Time":          "Asia/Karachi",
	"India Standard Time":             "Asia/Kolkata",
	"Nepal Standard Time":             "Asia/Kathmandu",
	"Bangladesh Standard Time":        "Asia/Dhaka",
	"SE Asia Standard Time":           "Asia/Bangkok",
	"China Standard Time":             "Asia/Shanghai",
	"Singapore Standard Time":         "Asia/Singapore",
	"Taipei Standard Time":            "Asia/Taipei",
	"W. Australia Standard Time":      "Australia/Perth",
	"Tokyo Standard Time":             "Asia/Tokyo",
	"Korea Standard Time":             "Asia/Seoul",
	"Cen. Australia Standard Time":    "Australia/Adelaide",
	"AUS Central Standard Time":       "Australia/Darwin",
	"E. Australia Standard Time":      "Australia/Brisbane",
	"AUS Eastern Standard Time":       "Australia/Sydney",
	"Tasmania Standard Time":          "Australia/Hobart",
	"New Zealand Standard Time":       "Pacific/Auckland",
}

// valueKind is what a DATE or DATE-TIME value was written as.
type valueKind int

const (
	kindDate     valueKind = iota // 20261213: a day, with no time or zone
	kindFloating                  // 20261213T150000: the owner's local time
	kindUTC                       // 20261213T150000Z
)

// parseWall reads a DATE or DATE-TIME value as a wall time.
func parseWall(v string) (time.Time, valueKind, error) {
	v = strings.TrimSpace(v)
	switch {
	case len(v) == 8:
		t, err := time.Parse("20060102", v)
		return t, kindDate, err
	case len(v) == 16 && (v[15] == 'Z' || v[15] == 'z'):
		t, err := time.Parse("20060102T150405", v[:15])
		return t, kindUTC, err
	case len(v) == 15:
		t, err := time.Parse("20060102T150405", v)
		return t, kindFloating, err
	}
	return time.Time{}, 0, errors.New("not a date or date-time")
}

// dt is a DATE or DATE-TIME value with its zone.
type dt struct {
	wall time.Time
	date bool
	zone zone // nil for a date
}

func (d dt) instant(local *time.Location) time.Time {
	if d.date || d.zone == nil {
		return goZone{local}.instant(d.wall)
	}
	return d.zone.instant(d.wall)
}

// parseDT reads a DTSTART, DTEND, EXDATE, RDATE or RECURRENCE-ID value
// (one of a comma-separated list) with the zone its TZID names.
func parseDT(v, tzid, valueType string, zs *zones) (dt, error) {
	w, kind, err := parseWall(v)
	if err != nil {
		return dt{}, err
	}
	if strings.EqualFold(valueType, "DATE") && kind != kindDate {
		w = time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC)
		kind = kindDate
	}
	switch kind {
	case kindDate:
		return dt{wall: w, date: true}, nil
	case kindUTC:
		return dt{wall: w, zone: goZone{time.UTC}}, nil
	}
	if tzid != "" {
		return dt{wall: w, zone: zs.get(tzid)}, nil
	}
	return dt{wall: w, zone: goZone{zs.local}}, nil // floating: the owner's zone
}

// parseDTs reads every value of a list-valued property (EXDATE, RDATE).
func parseDTs(p prop, zs *zones) []dt {
	var out []dt
	if strings.EqualFold(p.param("VALUE"), "PERIOD") {
		for _, v := range strings.Split(p.Value, ",") {
			start, _, _ := strings.Cut(v, "/")
			if d, err := parseDT(start, p.param("TZID"), "", zs); err == nil {
				out = append(out, d)
			}
		}
		return out
	}
	for _, v := range strings.Split(p.Value, ",") {
		if d, err := parseDT(v, p.param("TZID"), p.param("VALUE"), zs); err == nil {
			out = append(out, d)
		}
	}
	return out
}
