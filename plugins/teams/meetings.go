package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Teams meetings come from the owner's Outlook calendar through Microsoft
// Graph (Calendars.Read): the events of a time range that are online
// meetings in Teams. Times are asked for in UTC and said in the owner's
// zone.

// teamsHosts are where a Teams meeting's join link may point. The manifest's
// [permissions].open_urls says the same, and the core holds the plugin to it.
var teamsHosts = []string{"teams.microsoft.com", "teams.live.com", "teams.cloud.microsoft"}

// maxMeetings caps the events one range reads.
const maxMeetings = 100

type dateTimeTZ struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

// at reads a Graph date and time, asked for in UTC.
func (d dateTimeTZ) at() (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.9999999", time.RFC3339Nano} {
		if t, err := time.ParseInLocation(layout, d.DateTime, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

type graphEvent struct {
	ID                    string     `json:"id"`
	Subject               string     `json:"subject"`
	Start                 dateTimeTZ `json:"start"`
	End                   dateTimeTZ `json:"end"`
	IsAllDay              bool       `json:"isAllDay"`
	IsCancelled           bool       `json:"isCancelled"`
	IsOnlineMeeting       bool       `json:"isOnlineMeeting"`
	OnlineMeetingProvider string     `json:"onlineMeetingProvider"`
	OnlineMeeting         *struct {
		JoinURL string `json:"joinUrl"`
	} `json:"onlineMeeting"`
	Organizer *struct {
		EmailAddress struct {
			Name string `json:"name"`
		} `json:"emailAddress"`
	} `json:"organizer"`
}

// meeting is one Teams meeting.
type meeting struct {
	Title      string
	Start, End time.Time
	Organizer  string
	// JoinURL is the meeting's join link when it points at Teams.
	JoinURL string
}

// isTeamsLink reports whether u is an https link on a Teams host.
func isTeamsLink(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.User != nil || (p.Port() != "" && p.Port() != "443") {
		return false
	}
	h := strings.ToLower(p.Hostname())
	for _, ok := range teamsHosts {
		if h == ok || strings.HasSuffix(h, "."+ok) {
			return true
		}
	}
	return false
}

// meetings lists the Teams meetings that overlap [from, to), by start.
func (t *teams) meetings(ctx context.Context, from, to time.Time) ([]meeting, error) {
	q := url.Values{
		"startDateTime": {from.UTC().Format("2006-01-02T15:04:05Z")},
		"endDateTime":   {to.UTC().Format("2006-01-02T15:04:05Z")},
		"$select":       {"subject,start,end,isAllDay,isCancelled,isOnlineMeeting,onlineMeetingProvider,onlineMeeting,organizer"},
		"$orderby":      {"start/dateTime"},
		"$top":          {"50"},
	}
	header := http.Header{"Prefer": {`outlook.timezone="UTC"`}}
	var out []meeting
	err := t.g.list(ctx, "/me/calendarView?"+q.Encode(), t.s.readScopes(), header, maxMeetings, func(raw json.RawMessage) bool {
		var e graphEvent
		if json.Unmarshal(raw, &e) != nil || e.IsCancelled || e.IsAllDay {
			return true
		}
		join := ""
		if e.OnlineMeeting != nil && isTeamsLink(e.OnlineMeeting.JoinURL) {
			join = e.OnlineMeeting.JoinURL
		}
		if e.OnlineMeetingProvider != "teamsForBusiness" && join == "" {
			return true // not a Teams meeting
		}
		s, ok1 := e.Start.at()
		en, ok2 := e.End.at()
		if !ok1 || !ok2 {
			return true
		}
		m := meeting{Title: clean(e.Subject, 80), Start: s.In(t.loc), End: en.In(t.loc), JoinURL: join}
		if m.Title == "" {
			m.Title = "A meeting with no title"
		}
		if e.Organizer != nil {
			m.Organizer = clean(e.Organizer.EmailAddress.Name, 60)
		}
		out = append(out, m)
		return true
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}
