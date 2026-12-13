package main

import (
	"strings"
	"testing"
	"time"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadAccounts(t *testing.T) {
	accts := loadAccounts(envOf(map[string]string{
		"FOOTMAN_CONFIG_URL":                    "webcal://calendar.example.com/kate.ics",
		"FOOTMAN_CONFIG_ACCOUNT1_NAME":          "Personal",
		"FOOTMAN_CONFIG_ACCOUNT2_NAME":          "work",
		"FOOTMAN_CONFIG_ACCOUNT2_URL":           "https://caldav.fastmail.com/",
		"FOOTMAN_CONFIG_ACCOUNT2_USER":          "kate@example.com",
		"FOOTMAN_CONFIG_ACCOUNT2_USER_PASSWORD": "app-pass",
		"FOOTMAN_CONFIG_ACCOUNT3_NAME":          "holidays",
		"FOOTMAN_CONFIG_ACCOUNT3_URL":           "https://calendar.example.com/holidays.ics",
		"FOOTMAN_CONFIG_ACCOUNT3_USER":          "None",
		"FOOTMAN_CONFIG_ACCOUNT3_USER_PASSWORD": "-",
	}))
	if len(accts) != 3 {
		t.Fatalf("accounts = %+v", accts)
	}
	for i, w := range []struct{ name, kind string }{{"Personal", kindICS}, {"work", kindCalDAV}, {"holidays", kindICS}} {
		a := accts[i]
		if a.Name != w.name || a.Kind != w.kind || a.Err != nil {
			t.Errorf("account %d = %+v", i+1, a)
		}
	}
	if accts[2].Username != "" || accts[2].Password != "" {
		t.Errorf("none was kept: %+v", accts[2])
	}
}

func TestOneAccountIsMain(t *testing.T) {
	accts := loadAccounts(envOf(map[string]string{"FOOTMAN_CONFIG_URL": "https://calendar.example.com/kate.ics"}))
	if len(accts) != 1 || accts[0].Name != "main" || accts[0].Err != nil || accts[0].Kind != kindICS {
		t.Fatalf("accounts = %+v", accts)
	}
}

func TestBadAccountsSayWhy(t *testing.T) {
	accts := loadAccounts(envOf(map[string]string{
		"FOOTMAN_CONFIG_URL":                    "http://calendar.example.com/kate.ics",
		"FOOTMAN_CONFIG_ACCOUNT2_URL":           "https://a.example.com/x.ics",
		"FOOTMAN_CONFIG_ACCOUNT3_NAME":          "Main",
		"FOOTMAN_CONFIG_ACCOUNT3_URL":           "https://b.example.com/x.ics",
		"FOOTMAN_CONFIG_ACCOUNT4_NAME":          "work",
		"FOOTMAN_CONFIG_ACCOUNT4_URL":           "https://kate:secret@c.example.com/dav/",
		"FOOTMAN_CONFIG_ACCOUNT4_USER":          "kate",
		"FOOTMAN_CONFIG_ACCOUNT4_USER_PASSWORD": "secret",
	}))
	if len(accts) != 4 {
		t.Fatalf("accounts = %+v", accts)
	}
	for i, want := range []string{"not encrypted", "has settings but no name", "already used", "user name or password in it"} {
		if accts[i].Err == nil || !strings.Contains(accts[i].Err.Error(), want) {
			t.Errorf("account %d: err = %v, want %q", i+1, accts[i].Err, want)
		}
	}
	// No error text repeats a password.
	for _, a := range accts {
		if a.Err != nil && strings.Contains(a.Err.Error(), "secret") {
			t.Errorf("secret in %v", a.Err)
		}
	}
	missing := loadAccounts(envOf(map[string]string{
		"FOOTMAN_CONFIG_URL":           "https://caldav.example.com/",
		"FOOTMAN_CONFIG_ACCOUNT1_USER": "kate",
	}))
	if missing[0].Err == nil || !strings.Contains(missing[0].Err.Error(), "no password") {
		t.Errorf("CalDAV with no password: %v", missing[0].Err)
	}
}

func TestReminderSetting(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "off": 0, "10m": 10 * time.Minute, "15": 15 * time.Minute, "1h": time.Hour} {
		st, err := loadSettings(envOf(map[string]string{"FOOTMAN_CONFIG_REMINDERS": in}))
		if err != nil || st.Reminders != want {
			t.Errorf("%q = %s, %v", in, st.Reminders, err)
		}
	}
	for _, bad := range []string{"soon", "10s", "48h"} {
		if _, err := loadSettings(envOf(map[string]string{"FOOTMAN_CONFIG_REMINDERS": bad})); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
