package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// feed runs a script of (seconds, state) through one session's track, one
// look per second, and returns the alerts with the second they came at.
func feed(t *testing.T, cfg alertConfig, script map[int]State, until int) []string {
	t.Helper()
	w := newWatcher(nil, cfg)
	w.primed = true
	tr := &track{label: "demo"}
	base := time.Unix(1_000_000, 0)
	state := StateUnknown
	since := base
	var out []string
	for s := 0; s <= until; s++ {
		now := base.Add(time.Duration(s) * time.Second)
		if st, ok := script[s]; ok && st != state {
			state, since = st, now
		}
		if a, ok := w.step(tr, state, since, now); ok {
			out = append(out, strings.Join([]string{a.phrase(), "@", strconv.Itoa(s)}, " "))
		}
	}
	return out
}

func TestFinishedAfterALongTurn(t *testing.T) {
	got := feed(t, defaultAlerts(), map[int]State{0: StateIdle, 5: StateWorking, 125: StateIdle}, 200)
	// Two minutes of work, then idle for the settle time (10 s).
	if len(got) != 1 || got[0] != "demo finished, after 2 minutes @ 135" {
		t.Errorf("alerts = %q", got)
	}
}

func TestShortTurnIsNotAnnounced(t *testing.T) {
	got := feed(t, defaultAlerts(), map[int]State{0: StateIdle, 5: StateWorking, 40: StateIdle}, 100)
	if len(got) != 0 {
		t.Errorf("alerts = %q", got)
	}
}

// TestFlappingIsOneTurn: busy and idle every few seconds is one turn, told
// once, when it really stops.
func TestFlappingIsOneTurn(t *testing.T) {
	script := map[int]State{0: StateIdle, 2: StateWorking}
	for s := 30; s < 150; s += 6 {
		script[s] = StateIdle
		script[s+3] = StateWorking
	}
	script[150] = StateIdle
	got := feed(t, defaultAlerts(), script, 300)
	if len(got) != 1 || got[0] != "demo finished, after 2 minutes @ 160" {
		t.Errorf("alerts = %q", got)
	}
}

func TestWaitingIsAnnouncedOnceAfterItSettles(t *testing.T) {
	// A question answered at once (2 s) is not told; one left waiting is,
	// once. The 10 s of work after the owner answered is too short to be
	// told as finished: the time spent waiting on them does not count.
	got := feed(t, defaultAlerts(), map[int]State{
		0: StateWorking, 10: StateWaiting, 12: StateWorking,
		80: StateWaiting, 120: StateWorking, 130: StateIdle,
	}, 200)
	want := []string{"demo is waiting for you @ 84"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("alerts = %q, want %q", got, want)
	}
}

// TestFinishedCountsFromTheAnswer: after a long wait, a turn is told as
// finished only for the work done since the owner answered.
func TestFinishedCountsFromTheAnswer(t *testing.T) {
	got := feed(t, defaultAlerts(), map[int]State{
		0: StateWorking, 10: StateWaiting, 400: StateWorking, 530: StateIdle,
	}, 700)
	want := []string{"demo is waiting for you @ 14", "demo finished, after 2 minutes @ 540"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("alerts = %q, want %q", got, want)
	}
}

// TestBlinkDoesNotRepeatTheWaitingAlert: a session file that fails to parse
// for one look (being rewritten) keeps the session's alert history, so a
// wait already told is not told again.
func TestBlinkDoesNotRepeatTheWaitingAlert(t *testing.T) {
	dir := copyFixture(t)
	w := newWatcher(testStore(dir), defaultAlerts())
	w.look(testNow)
	editSession(t, dir, 1003, func(m map[string]any) { m["status"] = "waiting_for_input" })
	w.look(testNow.Add(90 * time.Second))
	if a := w.look(testNow.Add(100 * time.Second)); len(a) != 1 {
		t.Fatalf("waiting alert = %+v", a)
	}
	p := filepath.Join(dir, "sessions", "1003.json")
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, good[:len(good)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	w.look(testNow.Add(103 * time.Second))
	if err := os.WriteFile(p, good, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, s := range []time.Duration{106, 110, 200} {
		if a := w.look(testNow.Add(s * time.Second)); len(a) != 0 {
			t.Errorf("look at +%ds = %+v, want nothing", s, a)
		}
	}
}

func TestCooldownHoldsBackAQuickSecondAlert(t *testing.T) {
	got := feed(t, defaultAlerts(), map[int]State{
		0: StateWorking, 70: StateIdle, // finished @ 80
		85: StateWaiting, // waiting settles at 89, but the cooldown runs to 140
	}, 200)
	want := []string{"demo finished, after a minute @ 80", "demo is waiting for you @ 140"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("alerts = %q, want %q", got, want)
	}
}

func TestAlertSettings(t *testing.T) {
	script := map[int]State{0: StateWorking, 70: StateWaiting, 80: StateWorking, 150: StateIdle}
	for v, n := range map[string]int{"on": 2, "waiting": 1, "finished": 1, "off": 0} {
		cfg, ok := parseAlerts(v)
		if !ok {
			t.Fatalf("parseAlerts(%q) failed", v)
		}
		if got := feed(t, cfg, script, 300); len(got) != n {
			t.Errorf("alerts=%s: %q, want %d", v, got, n)
		}
	}
	if _, ok := parseAlerts("loud"); ok {
		t.Error("an unknown value was accepted")
	}
}

func TestShellAndUnknownStatesSayNothing(t *testing.T) {
	got := feed(t, defaultAlerts(), map[int]State{0: StateWorking, 100: StateShell, 200: StateUnknown}, 300)
	if len(got) != 0 {
		t.Errorf("alerts = %q", got)
	}
}

func TestLookPrimesThenAnnounces(t *testing.T) {
	dir := copyFixture(t)
	w := newWatcher(testStore(dir), defaultAlerts())
	// The first look only records: Kate report already waits, and nothing
	// is said about what was there before Footman looked.
	if a := w.look(testNow); len(a) != 0 {
		t.Fatalf("first look = %+v", a)
	}
	// footman (busy since T+4m) finishes at T+6m; Kate report is still
	// waiting but was there before.
	editSession(t, dir, 1001, func(m map[string]any) {
		m["status"] = "idle"
		m["statusUpdatedAt"] = fixtureT.Add(6 * time.Minute).UnixMilli()
	})
	if a := w.look(testNow.Add(65 * time.Second)); len(a) != 0 {
		t.Fatalf("before the settle time = %+v", a)
	}
	a := w.look(testNow.Add(80 * time.Second))
	if text := alertText(a); text != "Claude session footman finished, after 2 minutes." {
		t.Errorf("alert = %q", text)
	}
	// A session that starts waiting later is told.
	editSession(t, dir, 1003, func(m map[string]any) { m["status"] = "waiting_for_input" })
	w.look(testNow.Add(90 * time.Second))
	a = w.look(testNow.Add(100 * time.Second))
	if text := alertText(a); text != "Claude session Fix the login page is waiting for you." {
		t.Errorf("alert = %q", text)
	}
}

func TestAlertTextJoinsSeveral(t *testing.T) {
	got := alertText([]alert{{Label: "footman", Run: 3 * time.Minute}, {Label: "demo", Waiting: true}})
	if got != "Claude sessions: footman finished, after 3 minutes; demo is waiting for you." {
		t.Errorf("text = %q", got)
	}
}
