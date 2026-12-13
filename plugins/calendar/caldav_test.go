package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	davUser = "kate@example.com"
	davPass = "app-pass-1234"
)

// davCal is one calendar collection of the fake server.
type davCal struct {
	name  string
	comps []string // supported components; nil says nothing
	files []string // calendar resources, as iCalendar text
}

// davServer is a small CalDAV server: principal discovery, the calendar
// home listing and calendar-query REPORTs, behind basic auth. It answers the
// way Nextcloud, Fastmail and iCloud do in the parts the plugin uses.
type davServer struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	cals    map[string]davCal // path -> calendar
	reports []string          // REPORT bodies, to check the time range
	// rootFails makes "/" answer 404, so only /.well-known/caldav works.
	rootFails bool
	// homeHref overrides the calendar-home-set href.
	homeHref string
	requests []string
}

func newDAVServer(t *testing.T) *davServer {
	d := &davServer{t: t, cals: map[string]davCal{}}
	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *davServer) url(path string) string { return d.srv.URL + path }

func (d *davServer) add(path string, c davCal) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cals[path] = c
}

func (d *davServer) reportBodies() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.reports...)
}

func (d *davServer) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+r.URL.Path+" depth="+r.Header.Get("Depth"))
	d.mu.Unlock()
	if u, p, ok := r.BasicAuth(); !ok || u != davUser || p != davPass {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	switch r.Method {
	case "PROPFIND":
		d.propfind(w, r)
	case "REPORT":
		d.mu.Lock()
		d.reports = append(d.reports, string(body))
		cal, ok := d.cals[r.URL.Path]
		d.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		var b bytes.Buffer
		b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:cal="urn:ietf:params:xml:ns:caldav">`)
		for i, f := range cal.files {
			fmt.Fprintf(&b, `<d:response><d:href>%sevent-%d.ics</d:href><d:propstat><d:prop><d:getetag>"%d"</d:getetag><cal:calendar-data>`, r.URL.Path, i, i)
			_ = xml.EscapeText(&b, []byte(f))
			b.WriteString(`</cal:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
		}
		b.WriteString(`</d:multistatus>`)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write(b.Bytes())
	default:
		http.Error(w, "read only", http.StatusMethodNotAllowed)
	}
}

func (d *davServer) propfind(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	type resp struct{ href, props string }
	var out []resp
	notFound := `<d:propstat><d:prop><cal:calendar-home-set/></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat>`
	switch path := r.URL.Path; {
	case path == "/" && d.rootFails:
		http.NotFound(w, r)
		return
	case path == "/" || path == "/.well-known/caldav":
		out = append(out, resp{path, `<d:resourcetype><d:collection/></d:resourcetype><d:current-user-principal><d:href>/principals/kate/</d:href></d:current-user-principal>`})
	case path == "/principals/kate/":
		home := "/calendars/kate/"
		if d.homeHref != "" {
			home = d.homeHref
		}
		out = append(out, resp{path, `<d:resourcetype><d:principal/></d:resourcetype><cal:calendar-home-set><d:href>` + home + `</d:href></cal:calendar-home-set>`})
	case path == "/calendars/kate/":
		out = append(out, resp{path, `<d:resourcetype><d:collection/></d:resourcetype><d:displayname>Kate</d:displayname>`})
		if r.Header.Get("Depth") == "1" {
			out = append(out, resp{"/calendars/kate/inbox/", `<d:resourcetype><d:collection/><cal:schedule-inbox/></d:resourcetype>`})
			paths := make([]string, 0, len(d.cals))
			for p := range d.cals {
				paths = append(paths, p)
			}
			slices.Sort(paths)
			for _, p := range paths {
				c := d.cals[p]
				comps := ""
				if c.comps != nil {
					comps = "<cal:supported-calendar-component-set>"
					for _, n := range c.comps {
						comps += `<cal:comp name="` + n + `"/>`
					}
					comps += "</cal:supported-calendar-component-set>"
				}
				out = append(out, resp{p, `<d:resourcetype><d:collection/><cal:calendar/></d:resourcetype><d:displayname>` + c.name + `</d:displayname>` + comps})
			}
		}
	default:
		c, ok := d.cals[path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		out = append(out, resp{path, `<d:resourcetype><d:collection/><cal:calendar/></d:resourcetype><d:displayname>` + c.name + `</d:displayname>`})
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:cal="urn:ietf:params:xml:ns:caldav">`)
	for _, o := range out {
		b.WriteString(`<d:response><d:href>` + o.href + `</d:href><d:propstat><d:prop>` + o.props + `</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat>` + notFound + `</d:response>`)
	}
	b.WriteString(`</d:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write([]byte(b.String()))
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// workFiles are the resources of the "Work" calendar: each event its own
// resource, as CalDAV servers keep them.
const workStandup = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Footman tests//CalDAV//EN
BEGIN:VEVENT
UID:standup@work.example.com
SUMMARY:Standup
DTSTART;TZID=America/New_York:20261207T093000
DTEND;TZID=America/New_York:20261207T094500
RRULE:FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR
END:VEVENT
BEGIN:VEVENT
UID:standup@work.example.com
RECURRENCE-ID;TZID=America/New_York:20261215T093000
SUMMARY:Standup
DTSTART;TZID=America/New_York:20261215T100000
DTEND;TZID=America/New_York:20261215T101500
END:VEVENT
END:VCALENDAR
`

const workOneOnOne = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Footman tests//CalDAV//EN
BEGIN:VEVENT
UID:one-on-one@work.example.com
SUMMARY:1:1 with Noah
DTSTART:20261214T190000Z
DTEND:20261214T193000Z
END:VEVENT
END:VCALENDAR
`

func workServer(t *testing.T) *davServer {
	d := newDAVServer(t)
	d.add("/calendars/kate/work/", davCal{name: "Work", comps: []string{"VEVENT", "VTODO"}, files: []string{workStandup, workOneOnOne}})
	d.add("/calendars/kate/tasks/", davCal{name: "Tasks", comps: []string{"VTODO"}})
	d.add("/calendars/kate/home/", davCal{name: "Home", files: []string{readFixture(t, "personal.ics")}})
	return d
}

func davSource(t *testing.T, base, user, pass string, loc *time.Location) *caldavSource {
	t.Helper()
	u, err := normalizeURL(base)
	if err != nil {
		t.Fatal(err)
	}
	return &caldavSource{base: u, user: user, pass: pass, client: newHTTPClient(nil), local: loc, now: time.Now, account: "work"}
}

func calNames(cals []davCalendar) string {
	var names []string
	for _, c := range cals {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func TestCalDAVDiscoversCalendarsFromTheServerAddress(t *testing.T) {
	d := workServer(t)
	s := davSource(t, d.url("/"), davUser, davPass, time.UTC)
	cals, err := s.listCalendars(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The tasks-only calendar and the scheduling inbox are left out.
	if got := calNames(cals); got != "Home,Work" {
		t.Errorf("calendars = %s; requests %v", got, d.requests)
	}
	// The list is kept: a second look sends nothing.
	n := len(d.requests)
	if _, err := s.listCalendars(context.Background()); err != nil || len(d.requests) != n {
		t.Errorf("listed again: %v", d.requests[n:])
	}
}

func TestCalDAVFindsThePrincipalThroughWellKnown(t *testing.T) {
	d := workServer(t)
	d.rootFails = true
	s := davSource(t, d.url(""), davUser, davPass, time.UTC)
	cals, err := s.listCalendars(context.Background())
	if err != nil || calNames(cals) != "Home,Work" {
		t.Fatalf("calendars = %v, %v; requests %v", cals, err, d.requests)
	}
}

func TestCalDAVAddressOfOneCalendar(t *testing.T) {
	d := workServer(t)
	s := davSource(t, d.url("/calendars/kate/work/"), davUser, davPass, time.UTC)
	cals, err := s.listCalendars(context.Background())
	if err != nil || calNames(cals) != "Work" {
		t.Fatalf("calendars = %v, %v", cals, err)
	}
}

func TestCalDAVWrongPassword(t *testing.T) {
	d := workServer(t)
	s := davSource(t, d.url("/"), davUser, "wrong", time.UTC)
	_, err := s.listCalendars(context.Background())
	var fe *fetchError
	if !errors.As(err, &fe) || fe.Kind != failAuth {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), davUser) {
		t.Errorf("the error repeats a secret: %v", err)
	}
}

func TestCalDAVRefusesAHomeOnAnotherSite(t *testing.T) {
	d := workServer(t)
	d.homeHref = "https://calendars.example.net/kate/"
	s := davSource(t, d.url("/"), davUser, davPass, time.UTC)
	if _, err := s.listCalendars(context.Background()); err == nil || !strings.Contains(err.Error(), "another site") {
		t.Fatalf("err = %v", err)
	}
}

func TestSameDomain(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"p42-caldav.icloud.com", "caldav.icloud.com", true},
		{"caldav.fastmail.com", "evil.example.com", false},
		{"icloud.com.evil.net", "caldav.icloud.com", false},
		{"localhost", "localhost", false},
		// Two names under a public suffix are different owners.
		{"mine.co.uk", "evil.co.uk", false},
		{"kate.github.io", "evil.github.io", false},
		{"cal.example.co.uk", "dav.example.co.uk", true},
		// Addresses share no domain, whatever their last numbers.
		{"10.0.3.4", "192.168.3.4", false},
	} {
		if got := sameDomain(c.a, c.b); got != c.want {
			t.Errorf("sameDomain(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// An href never takes the password to plain http, even on the same host,
// nor to another owner's site.
func TestCalDAVResolveNeverDowngradesOrLeaves(t *testing.T) {
	base, err := url.Parse("https://dav.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	s := &caldavSource{base: base}
	for _, c := range []struct {
		href string
		ok   bool
	}{
		{"/kate/home/", true},
		{"https://p42-dav.example.com/kate/", true},
		{"http://dav.example.com/kate/home/", false},
		{"http://p42-dav.example.com/kate/", false},
		{"https://dav.example.net/kate/", false},
		{"ftp://dav.example.com/kate/", false},
	} {
		_, err := s.resolve(base, c.href)
		if (err == nil) != c.ok {
			t.Errorf("resolve(%s): err = %v, want ok %v", c.href, err, c.ok)
		}
	}
}

func TestCalDAVQueryAsksForTheRangeAndExpandsHere(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	d := workServer(t)
	s := davSource(t, d.url("/"), davUser, davPass, ny)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, ny)
	raw, err := s.events(context.Background(), from, from.AddDate(0, 0, 2))
	if err != nil {
		t.Fatal(err)
	}
	reports := d.reportBodies()
	if len(reports) != 2 {
		t.Fatalf("%d REPORTs", len(reports))
	}
	for _, r := range reports {
		if !strings.Contains(r, `<c:time-range start="20261214T050000Z" end="20261216T050000Z"/>`) || !strings.Contains(r, `name="VEVENT"`) {
			t.Errorf("REPORT body:\n%s", r)
		}
	}
	var work []vevent
	for _, v := range raw {
		if v.calendar == "Work" {
			work = append(work, v)
		}
	}
	got := brief(expand(work, from, from.AddDate(0, 0, 2), ny), ny)
	sameList(t, got, []string{
		"Standup 12-14 09:30-09:45",
		"1:1 with Noah 12-14 14:00-14:30",
		"Standup 12-15 10:00-10:15", // moved by its override
	})
}

func TestCalDAVOneFailingCalendarDoesNotHideTheOthers(t *testing.T) {
	d := workServer(t)
	s := davSource(t, d.url("/"), davUser, davPass, time.UTC)
	if _, err := s.listCalendars(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The Home calendar disappears after it was listed.
	d.mu.Lock()
	delete(d.cals, "/calendars/kate/home/")
	d.mu.Unlock()
	raw, err := s.events(context.Background(), time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	if err != nil || len(raw) != 3 {
		t.Fatalf("events = %d, %v", len(raw), err)
	}
}

func TestPlainHTTPOnlyToThisMachine(t *testing.T) {
	if _, err := normalizeURL("http://calendar.example.com/feed.ics"); err == nil {
		t.Error("plain http to another host was accepted")
	}
	for in, want := range map[string]string{
		"webcal://calendar.example.com/a.ics":     "https://calendar.example.com/a.ics",
		" https://caldav.fastmail.com/dav/ ":      "https://caldav.fastmail.com/dav/",
		"caldav.icloud.com":                       "https://caldav.icloud.com",
		"http://127.0.0.1:8080/x.ics":             "http://127.0.0.1:8080/x.ics",
		"WEBCAL://p01-calendars.icloud.com/x.ics": "https://p01-calendars.icloud.com/x.ics",
	} {
		u, err := normalizeURL(in)
		if err != nil || u.String() != want {
			t.Errorf("%q = %v, %v", in, u, err)
		}
	}
	if _, err := normalizeURL("ftp://example.com/x.ics"); err == nil {
		t.Error("ftp accepted")
	}
}

func TestRedirectToPlainHTTPIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://calendar.example.com/feed.ics", http.StatusFound)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL + "/feed.ics")
	s := &icsSource{url: u, client: newHTTPClient(nil), local: time.UTC, refresh: time.Minute, now: time.Now}
	if _, err := s.get(context.Background()); err == nil {
		t.Fatal("followed a redirect to plain http")
	}
}

// A cancelled fetch's error never carries the address (a *url.Error does).
func TestCancelledFetchErrorHasNoAddress(t *testing.T) {
	const secret = "https://cal.example.com/private-abc123/basic.ics"
	err := classify("cal.example.com", &url.Error{Op: "Get", URL: secret, Err: context.Canceled})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "private-abc123") {
		t.Errorf("the error carries the address: %v", err)
	}
}
