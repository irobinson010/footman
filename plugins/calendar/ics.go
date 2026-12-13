package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// icsSource is a calendar feed: one .ics file at a secret address (Google's
// "secret address in iCal format", an exported Nextcloud or Fastmail
// calendar, a public holidays feed). It is fetched whole and kept in memory
// for Settings.Refresh.
type icsSource struct {
	url     *url.URL
	client  *http.Client
	local   *time.Location
	refresh time.Duration
	now     func() time.Time
	account string

	mu      sync.Mutex
	at      time.Time
	evs     []vevent
	name    string // X-WR-CALNAME, if the feed has one
	etag    string
	lastMod string
}

func (s *icsSource) host() string { return hostOf(s.url) }

// get returns the feed's events, fetching it again when the copy in memory
// is older than the refresh time.
func (s *icsSource) get(ctx context.Context) ([]vevent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.at.IsZero() && s.now().Sub(s.at) < s.refresh {
		return s.evs, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url.String(), nil)
	if err != nil {
		return nil, errors.New("the calendar address cannot be used")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/calendar, */*;q=0.5")
	if s.etag != "" {
		req.Header.Set("If-None-Match", s.etag)
	}
	if s.lastMod != "" {
		req.Header.Set("If-Modified-Since", s.lastMod)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, classify(s.host(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified && !s.at.IsZero() {
		s.at = s.now()
		return s.evs, nil
	}
	if resp.StatusCode/100 != 2 {
		err := statusError(s.host(), resp.StatusCode)
		var fe *fetchError
		if errors.As(err, &fe) {
			fe.Feed = true
		}
		return nil, err
	}
	body, err := readBody(s.host(), resp.Body)
	if err != nil {
		return nil, err
	}
	root, err := parseICS(bytes.NewReader(body))
	if err != nil {
		return nil, &fetchError{Kind: failFormat, Host: s.host(), Err: err}
	}
	s.name = ""
	for _, c := range root.Children {
		if n := strings.TrimSpace(unescapeText(c.value("X-WR-CALNAME"))); n != "" {
			s.name = n
			break
		}
	}
	s.evs = readEvents(root, s.local, s.account)
	s.at = s.now()
	s.etag = resp.Header.Get("ETag")
	s.lastMod = resp.Header.Get("Last-Modified")
	return s.evs, nil
}

func (s *icsSource) events(ctx context.Context, _, _ time.Time) ([]vevent, error) {
	return s.get(ctx)
}

func (s *icsSource) calendars(ctx context.Context) ([]string, error) {
	if _, err := s.get(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.name != "" {
		return []string{s.name}, nil
	}
	return nil, nil
}

// count is how many events the feed holds, for the setup check.
func (s *icsSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.evs)
}
