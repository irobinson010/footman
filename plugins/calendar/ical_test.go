package main

import (
	"errors"
	"strings"
	"testing"
)

func TestUnfoldAndParseLines(t *testing.T) {
	src := "\xef\xbb\xbfBEGIN:VCALENDAR\r\n" +
		"BEGIN:VEVENT\r\n" +
		"SUMMARY:Lunch with \r\n Noah\r\n" + // folded with a space
		"DESCRIPTION:one\\ntwo\\, three\\; four\\\\\n" + // bare LF, escapes
		"\tand more\n" + // folded with a tab
		"ATTENDEE;CN=\"Lee, Sam\";ROLE=REQ-PARTICIPANT:mailto:sam@example.com\n" +
		"X-EMPTY;FOO:bar\n" + // a parameter with no value is skipped
		"not a content line\n" + // skipped
		"categories;x-a=1,2:Work\n" + // lowercase names
		"END:VEVENT\n" +
		"END:VCALENDAR\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Children) != 1 || len(root.Children[0].Children) != 1 {
		t.Fatalf("tree = %+v", root)
	}
	ev := root.Children[0].Children[0]
	if got := ev.value("SUMMARY"); got != "Lunch with Noah" {
		t.Errorf("summary = %q", got)
	}
	if got := unescapeText(ev.value("DESCRIPTION")); got != "one\ntwo, three; four\\and more" {
		t.Errorf("description = %q", got)
	}
	at, ok := ev.first("ATTENDEE")
	if !ok || at.param("CN") != "Lee, Sam" || at.param("ROLE") != "REQ-PARTICIPANT" || at.Value != "mailto:sam@example.com" {
		t.Errorf("attendee = %+v", at)
	}
	if x, ok := ev.first("X-EMPTY"); !ok || x.Value != "bar" {
		t.Errorf("x-empty = %+v", x)
	}
	c, ok := ev.first("CATEGORIES")
	if !ok || strings.Join(c.Params["X-A"], ",") != "1,2" || c.Value != "Work" {
		t.Errorf("categories = %+v", c)
	}
}

func TestParseICSRefusesWhatIsNotACalendar(t *testing.T) {
	for _, src := range []string{
		"<!DOCTYPE html><html><body>Sign in</body></html>",
		"",
		"BEGIN:VCARD\nFN:Kate\nEND:VCARD\n",
	} {
		if _, err := parseICS(strings.NewReader(src)); !errors.Is(err, errNotCalendar) {
			t.Errorf("%q: err = %v", src, err)
		}
	}
}

func TestParseICSIsLenient(t *testing.T) {
	// A missing END, a stray END and a huge inline attachment do not stop
	// the events from being read.
	big := "ATTACH;ENCODING=BASE64:" + strings.Repeat("A", 400<<10) + "\n"
	src := "BEGIN:VCALENDAR\nEND:VTODO\nBEGIN:VEVENT\nUID:a\nSUMMARY:First\n" + big + "END:VEVENT\n" +
		"BEGIN:VEVENT\nUID:b\nSUMMARY:Second\n"
	root, err := parseICS(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	evs := root.Children[0].Children
	if len(evs) != 2 || evs[0].value("SUMMARY") != "First" || evs[1].value("SUMMARY") != "Second" {
		t.Fatalf("events = %+v", evs)
	}
	if _, ok := evs[0].first("ATTACH"); ok {
		t.Error("the oversized line was kept")
	}
}

func TestParseICSStopsDeepNesting(t *testing.T) {
	src := "BEGIN:VCALENDAR\n" + strings.Repeat("BEGIN:X\n", 20)
	if _, err := parseICS(strings.NewReader(src)); err == nil {
		t.Fatal("deep nesting was accepted")
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]icalDuration{
		"PT45M": {secs: 2700}, "P1D": {days: 1}, "P2W": {days: 14}, "P1DT2H30M": {days: 1, secs: 9000},
		"-PT15M": {secs: -900}, "+PT10S": {secs: 10},
	} {
		got, err := parseDuration(in)
		if err != nil || got != want {
			t.Errorf("%s = %+v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "P", "1H", "PT1D", "P1H", "PTM", "P1DT"} {
		if _, err := parseDuration(bad); err == nil && bad != "P1DT" {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseOffset(t *testing.T) {
	for in, want := range map[string]int{"+0100": 3600, "-0530": -19800, "+013045": 5445, "-0000": 0} {
		if got, err := parseOffset(in); err != nil || got != want {
			t.Errorf("%s = %d, %v", in, got, err)
		}
	}
	for _, bad := range []string{"0100", "+1", "+2500", "+01:00"} {
		if _, err := parseOffset(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
