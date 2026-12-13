package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// A minimal CalDAV client (RFC 4791): it finds the owner's calendars from
// the address they gave (a server, a principal, a calendar home or one
// calendar) and asks each for the events in a time range with a
// calendar-query REPORT. Recurring events come back whole (the master and
// its changed occurrences) and are expanded here, the same way as a feed.
// It only reads: PROPFIND and REPORT, never PUT or DELETE.

const (
	nsDAV    = "DAV:"
	nsCalDAV = "urn:ietf:params:xml:ns:caldav"
	// calendarsTTL is how long the list of calendars is kept.
	calendarsTTL = time.Hour
)

type davCalendar struct {
	URL  *url.URL
	Name string
}

type caldavSource struct {
	base     *url.URL
	user     string
	pass     string
	client   *http.Client
	local    *time.Location
	now      func() time.Time
	account  string
	logf     func(string, ...any)
	listedAt time.Time

	mu   sync.Mutex
	cals []davCalendar
}

// multistatus is the answer to PROPFIND and REPORT.
type multistatus struct {
	XMLName   xml.Name      `xml:"DAV: multistatus"`
	Responses []davResponse `xml:"DAV: response"`
}

type davResponse struct {
	Href      string        `xml:"DAV: href"`
	Propstats []davPropstat `xml:"DAV: propstat"`
}

type davPropstat struct {
	Status string  `xml:"DAV: status"`
	Prop   davProp `xml:"DAV: prop"`
}

type davProp struct {
	ResourceType struct {
		Types []struct {
			XMLName xml.Name
		} `xml:",any"`
	} `xml:"DAV: resourcetype"`
	DisplayName     string   `xml:"DAV: displayname"`
	Principal       hrefProp `xml:"DAV: current-user-principal"`
	CalendarHomeSet hrefProp `xml:"urn:ietf:params:xml:ns:caldav calendar-home-set"`
	ComponentSet    compSet  `xml:"urn:ietf:params:xml:ns:caldav supported-calendar-component-set"`
	CalendarData    string   `xml:"urn:ietf:params:xml:ns:caldav calendar-data"`
}

type hrefProp struct {
	Hrefs []string `xml:"DAV: href"`
}

type compSet struct {
	Comps []struct {
		Name string `xml:"name,attr"`
	} `xml:"urn:ietf:params:xml:ns:caldav comp"`
}

// ok is the propstat with a 200 status (a server lists missing properties
// under 404).
func (r davResponse) ok() (davProp, bool) {
	for _, ps := range r.Propstats {
		if ps.Status == "" || strings.Contains(ps.Status, " 200") {
			return ps.Prop, true
		}
	}
	return davProp{}, false
}

func (p davProp) isCalendar() bool {
	for _, t := range p.ResourceType.Types {
		if t.XMLName.Space == nsCalDAV && t.XMLName.Local == "calendar" {
			return true
		}
	}
	return false
}

// hasEvents says whether a calendar holds events (not only tasks). A
// calendar that does not say holds anything.
func (p davProp) hasEvents() bool {
	if len(p.ComponentSet.Comps) == 0 {
		return true
	}
	for _, c := range p.ComponentSet.Comps {
		if strings.EqualFold(c.Name, "VEVENT") {
			return true
		}
	}
	return false
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
  <d:prop>
    <d:resourcetype/>
    <d:displayname/>
    <d:current-user-principal/>
    <c:calendar-home-set/>
    <c:supported-calendar-component-set/>
  </d:prop>
</d:propfind>`

// do sends one WebDAV request and reads the multistatus answer.
func (s *caldavSource) do(ctx context.Context, method string, u *url.URL, depth, body string) (*multistatus, error) {
	host := hostOf(u)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, errors.New("the calendar address cannot be used")
	}
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	req.Header.Set("Depth", depth)
	req.Header.Set("User-Agent", userAgent)
	if s.user != "" {
		req.SetBasicAuth(s.user, s.pass)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, classify(host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusMultiStatus {
		if resp.StatusCode/100 == 2 {
			return nil, &fetchError{Kind: failFormat, Host: host, Err: errors.New("it is not a CalDAV server (for a calendar feed address, leave the user name empty)")}
		}
		return nil, statusError(host, resp.StatusCode)
	}
	b, err := readBody(host, resp.Body)
	if err != nil {
		return nil, err
	}
	var ms multistatus
	if err := xml.NewDecoder(bytes.NewReader(b)).Decode(&ms); err != nil {
		return nil, &fetchError{Kind: failFormat, Host: host, Err: errors.New("the server's answer could not be read")}
	}
	return &ms, nil
}

// resolve turns an href from the server into an address. An href on
// another host is followed only over https and within the same domain
// (iCloud keeps calendars on pNN-caldav.icloud.com), so the password is
// never sent somewhere the owner did not name.
func (s *caldavSource) resolve(from *url.URL, href string) (*url.URL, error) {
	ref, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return nil, err
	}
	u := from.ResolveReference(ref)
	// Never downgrade: the password goes only over https (or plain http to
	// this machine, as the address itself may).
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return nil, fmt.Errorf("the server pointed to an address that is not encrypted (%s), which Footman does not follow", u.Hostname())
	}
	if strings.EqualFold(u.Host, s.base.Host) {
		return u, nil
	}
	if u.Scheme == "https" && sameDomain(u.Hostname(), s.base.Hostname()) {
		return u, nil
	}
	return nil, fmt.Errorf("the server pointed to another site (%s), which Footman does not follow", u.Hostname())
}

// sameDomain reports whether two host names belong to the same registered
// domain (caldav.icloud.com and p42-caldav.icloud.com), by the public
// suffix list: two names under co.uk or github.io are not the same domain,
// and IP addresses never match another address.
func sameDomain(a, b string) bool {
	a = strings.ToLower(strings.TrimSuffix(a, "."))
	b = strings.ToLower(strings.TrimSuffix(b, "."))
	if net.ParseIP(a) != nil || net.ParseIP(b) != nil {
		return false
	}
	da, err1 := publicsuffix.EffectiveTLDPlusOne(a)
	db, err2 := publicsuffix.EffectiveTLDPlusOne(b)
	return err1 == nil && err2 == nil && da == db
}

// calendars finds the calendars behind the address, and keeps the list
// for an hour.
func (s *caldavSource) listCalendars(ctx context.Context) ([]davCalendar, error) {
	s.mu.Lock()
	if s.cals != nil && s.now().Sub(s.listedAt) < calendarsTTL {
		cals := s.cals
		s.mu.Unlock()
		return cals, nil
	}
	s.mu.Unlock()
	cals, err := s.discover(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cals, s.listedAt = cals, s.now()
	s.mu.Unlock()
	return cals, nil
}

func (s *caldavSource) discover(ctx context.Context) ([]davCalendar, error) {
	host := hostOf(s.base)
	root := s.base.Path == "" || s.base.Path == "/"
	ms, err := s.do(ctx, "PROPFIND", s.base, "0", propfindBody)
	var fe *fetchError
	if err != nil && (!root || errors.As(err, &fe) && fe.Kind == failAuth) {
		return nil, err
	}
	if err != nil {
		ms = &multistatus{} // a server root that does not answer: try /.well-known/caldav
	}
	var home, principal *url.URL
	for _, r := range ms.Responses {
		p, ok := r.ok()
		if !ok {
			continue
		}
		if p.isCalendar() {
			// The address is one calendar.
			return []davCalendar{{URL: s.base, Name: strings.TrimSpace(p.DisplayName)}}, nil
		}
		if len(p.CalendarHomeSet.Hrefs) > 0 && home == nil {
			home, _ = s.resolve(s.base, p.CalendarHomeSet.Hrefs[0])
		}
		if len(p.Principal.Hrefs) > 0 && principal == nil {
			principal, _ = s.resolve(s.base, p.Principal.Hrefs[0])
		}
	}
	if home == nil && principal == nil && root {
		wk := s.base.ResolveReference(&url.URL{Path: "/.well-known/caldav"})
		if ms, werr := s.do(ctx, "PROPFIND", wk, "0", propfindBody); werr == nil {
			for _, r := range ms.Responses {
				if p, ok := r.ok(); ok && len(p.Principal.Hrefs) > 0 {
					principal, _ = s.resolve(wk, p.Principal.Hrefs[0])
					break
				}
			}
		} else if err != nil {
			return nil, err
		}
	}
	if home == nil && principal != nil {
		ms, err := s.do(ctx, "PROPFIND", principal, "0", propfindBody)
		if err != nil {
			return nil, err
		}
		for _, r := range ms.Responses {
			if p, ok := r.ok(); ok && len(p.CalendarHomeSet.Hrefs) > 0 {
				if home, err = s.resolve(principal, p.CalendarHomeSet.Hrefs[0]); err != nil {
					return nil, &fetchError{Kind: failFormat, Host: host, Err: err}
				}
				break
			}
		}
	}
	if home == nil {
		home = s.base // perhaps the address is the calendar home itself
	}
	ms, err = s.do(ctx, "PROPFIND", home, "1", propfindBody)
	if err != nil {
		return nil, err
	}
	var cals []davCalendar
	for _, r := range ms.Responses {
		p, ok := r.ok()
		if !ok || !p.isCalendar() || !p.hasEvents() {
			continue
		}
		u, err := s.resolve(home, r.Href)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(p.DisplayName)
		if name == "" {
			name = lastSegment(u.Path)
		}
		cals = append(cals, davCalendar{URL: u, Name: name})
	}
	if len(cals) == 0 {
		return nil, &fetchError{Kind: failNotFound, Host: host, Err: errors.New("no calendars")}
	}
	return cals, nil
}

func lastSegment(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

// queryBody asks for the events that touch [from, to), with their whole
// data. Expansion is done here, not by the server: servers differ in how
// well they do it.
func queryBody(from, to time.Time) string {
	f := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
	return `<?xml version="1.0" encoding="utf-8"?>
<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
  <d:prop>
    <d:getetag/>
    <c:calendar-data/>
  </d:prop>
  <c:filter>
    <c:comp-filter name="VCALENDAR">
      <c:comp-filter name="VEVENT">
        <c:time-range start="` + f(from) + `" end="` + f(to) + `"/>
      </c:comp-filter>
    </c:comp-filter>
  </c:filter>
</c:calendar-query>`
}

// events asks every calendar of the account for [from, to), in parallel.
// A calendar that fails does not hide the others, unless they all fail.
func (s *caldavSource) events(ctx context.Context, from, to time.Time) ([]vevent, error) {
	cals, err := s.listCalendars(ctx)
	if err != nil {
		return nil, err
	}
	type res struct {
		evs []vevent
		err error
	}
	results := make([]res, len(cals))
	var wg sync.WaitGroup
	for i, c := range cals {
		wg.Add(1)
		go func() {
			defer wg.Done()
			evs, err := s.query(ctx, c, from, to)
			results[i] = res{evs, err}
		}()
	}
	wg.Wait()
	var out []vevent
	var firstErr error
	failed := 0
	for i, r := range results {
		if r.err != nil {
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
			if s.logf != nil {
				s.logf("calendar %d of account %s failed: %v", i+1, s.account, kindOf(r.err))
			}
			continue
		}
		out = append(out, r.evs...)
	}
	if failed == len(results) && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (s *caldavSource) query(ctx context.Context, c davCalendar, from, to time.Time) ([]vevent, error) {
	ms, err := s.do(ctx, "REPORT", c.URL, "1", queryBody(from, to))
	if err != nil {
		return nil, err
	}
	var out []vevent
	for _, r := range ms.Responses {
		p, ok := r.ok()
		if !ok || strings.TrimSpace(p.CalendarData) == "" {
			continue
		}
		root, err := parseICS(strings.NewReader(p.CalendarData))
		if err != nil {
			continue // one broken event does not hide the rest
		}
		out = append(out, readEvents(root, s.local, c.Name)...)
	}
	return out, nil
}

func (s *caldavSource) calendars(ctx context.Context) ([]string, error) {
	cals, err := s.listCalendars(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, c := range cals {
		names = append(names, c.Name)
	}
	return names, nil
}

// kindOf is an error for the log: its kind, never the address.
func kindOf(err error) string {
	var fe *fetchError
	if errors.As(err, &fe) {
		if fe.Status != 0 {
			return fmt.Sprintf("%s (%d)", fe.Kind, fe.Status)
		}
		return fe.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}
