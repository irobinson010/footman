package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins/host"
)

// extRig is an approved plugin "mail" with the footman fixture behind it.
func extRig(t *testing.T, manifestExtra string, edit func(*host.Config)) (*rig, *host.Host) {
	t.Helper()
	r := newRig(t)
	r.installedWith("mail", mailTools+manifestExtra)
	h := approvedHost(r, edit)
	r.load(h)
	return r, h
}

func result(t *testing.T, h *host.Host, name, args string) string {
	t.Helper()
	res, err := run(t, h, "mail__"+name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Text
}

func TestExtensionsAreAnnouncedOnlyWhenTheCoreOffersThem(t *testing.T) {
	_, h := extRig(t, "", nil)
	if got := result(t, h, "extensions", `{}`); got != "" {
		t.Errorf("a core with no hooks announced %q", got)
	}
	// Each extension answers -32601 when not offered, including footman/job.
	for _, tool := range []struct{ name, args string }{
		{"ask", `{"question":"ok?"}`}, {"tell", `{"text":"hi"}`}, {"job", `{}`}, {"subscribe", `{"events":["wake"]}`},
	} {
		if got := result(t, h, tool.name, tool.args); !strings.HasPrefix(got, "error -32601") {
			t.Errorf("%s with no hook = %q, want error -32601", tool.name, got)
		}
	}

	_, h = extRig(t, "", func(c *host.Config) {
		c.Confirm = func(context.Context, host.ConfirmRequest) (bool, error) { return true, nil }
		c.Announce = func(host.Notice) {}
		c.Events = &fakeEvents{}
	})
	// events.subscribe needs the permission in the manifest as well.
	if got := result(t, h, "extensions", `{}`); got != "footman/confirm,footman/notify" {
		t.Errorf("announced %q, want confirm and notify (no events permission, no job)", got)
	}

	_, h = extRig(t, "[permissions]\nevents = true\n", func(c *host.Config) {
		c.Confirm = func(context.Context, host.ConfirmRequest) (bool, error) { return true, nil }
		c.Announce = func(host.Notice) {}
		c.Events = &fakeEvents{}
	})
	if got := result(t, h, "extensions", `{}`); got != "footman/confirm,footman/notify,footman/events.subscribe" {
		t.Errorf("announced %q", got)
	}
	// footman/job is deliberately not offered (ADR-0058).
	if got := result(t, h, "job", `{}`); !strings.HasPrefix(got, "error -32601") {
		t.Errorf("footman/job = %q, want -32601", got)
	}
}

// footman/confirm goes through the confirmation broker mid-task: a click
// answers it, a spoken yes does too unless the plugin called it destructive.
func TestConfirmGoesThroughTheBroker(t *testing.T) {
	broker := &permissions.Broker{Timeout: 10 * time.Second}
	t.Cleanup(broker.Close)
	_, h := extRig(t, "", func(c *host.Config) { c.Confirm = permissions.PluginConfirm(broker) })

	ask := func(args, how string, allow bool) (string, error) {
		done := make(chan string, 1)
		go func() { done <- result(t, h, "ask", args) }()
		var p permissions.Pending
		deadline := time.Now().Add(5 * time.Second)
		for p.ID == "" && time.Now().Before(deadline) {
			if ps := broker.Pending(); len(ps) > 0 {
				p = ps[0]
			}
			time.Sleep(5 * time.Millisecond)
		}
		if p.ID == "" {
			t.Fatal("no confirmation was asked")
		}
		if !strings.Contains(p.Title, "Mail") || !strings.Contains(p.Detail, "Mail plugin asks") {
			t.Errorf("the question is not attributed to the plugin: %+v", p)
		}
		err := broker.Answer(p.ID, allow, how)
		if err != nil {
			// A refused answer leaves it pending: click it away.
			if aerr := broker.Answer(p.ID, allow, permissions.HowClick); aerr != nil {
				t.Fatal(aerr)
			}
		}
		return <-done, err
	}

	got, err := ask(`{"question":"Link this account?"}`, permissions.HowClick, true)
	if err != nil || got != `{"allowed":true}` {
		t.Errorf("clicked yes: %q, %v", got, err)
	}
	got, err = ask(`{"question":"Link this account?"}`, permissions.HowVoice, false)
	if err != nil || got != `{"allowed":false}` {
		t.Errorf("spoken no: %q, %v", got, err)
	}
	// Destructive: a spoken yes does not count.
	got, err = ask(`{"question":"Delete everything?","destructive":true}`, permissions.HowVoice, true)
	if !errors.Is(err, permissions.ErrClickOnly) {
		t.Errorf("voice answer to a destructive confirmation: %v, want ErrClickOnly", err)
	}
	if got != `{"allowed":true}` { // the click that followed
		t.Errorf("after the click: %q", got)
	}
}

func TestConfirmIsAClickOnlyRequestWhenDestructiveAndNeverAsksTwoAtOnce(t *testing.T) {
	var mu sync.Mutex
	var reqs []host.ConfirmRequest
	release := make(chan struct{})
	_, h := extRig(t, "", func(c *host.Config) {
		c.Confirm = func(_ context.Context, r host.ConfirmRequest) (bool, error) {
			mu.Lock()
			reqs = append(reqs, r)
			mu.Unlock()
			<-release
			return false, nil
		}
	})
	first := make(chan string, 1)
	go func() { first <- result(t, h, "ask", `{"question":"Wipe\u0007 it?","destructive":true}`) }()
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(reqs) == 1 })
	if got := result(t, h, "ask", `{"question":"another?"}`); !strings.Contains(got, "already waiting") {
		t.Errorf("a second question while one waits = %q", got)
	}
	close(release)
	if got := <-first; got != `{"allowed":false}` {
		t.Errorf("first answer = %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if r := reqs[0]; r.Plugin != "mail" || r.Name != "Mail" || !r.ClickOnly || r.Question != "Wipe it?" {
		t.Errorf("request = %+v (control characters must be stripped)", r)
	}
}

func TestConfirmIsRateLimited(t *testing.T) {
	_, h := extRig(t, "", func(c *host.Config) {
		c.Confirm = func(context.Context, host.ConfirmRequest) (bool, error) { return true, nil }
	})
	var limited bool
	for range 8 {
		if strings.Contains(result(t, h, "ask", `{"question":"ok?"}`), "too many") {
			limited = true
		}
	}
	if !limited {
		t.Error("eight confirmations in a row were all asked")
	}
}

func TestNotifyShowsAndRateLimitsSpeech(t *testing.T) {
	var mu sync.Mutex
	var got []host.Notice
	now := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	_, h := extRig(t, "", func(c *host.Config) {
		c.Announce = func(n host.Notice) { mu.Lock(); got = append(got, n); mu.Unlock() }
		c.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	if r := result(t, h, "tell", `{"text":"New Signal message from Kate.","title":"Signal","speak":true}`); r != `{"shown":true,"spoken":true}` {
		t.Errorf("first spoken notice = %s", r)
	}
	// A second spoken line right after is shown, not spoken.
	if r := result(t, h, "tell", `{"text":"New Signal message from Noah.","speak":true}`); r != `{"shown":true,"spoken":false}` {
		t.Errorf("second spoken notice = %s", r)
	}
	advance(31 * time.Second)
	if r := result(t, h, "tell", `{"text":"New Signal message from Sam Lee.","speak":true}`); r != `{"shown":true,"spoken":true}` {
		t.Errorf("spoken notice after the wait = %s", r)
	}
	// Sent as a notification (no id) it arrives too.
	result(t, h, "tell_note", `{"text":"quiet one"}`)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 4 })
	mu.Lock()
	if n := got[0]; n.Plugin != "mail" || n.Name != "Mail" || n.Title != "Signal" || !n.Speak || n.Text != "New Signal message from Kate." {
		t.Errorf("notice = %+v", n)
	}
	if got[1].Speak || got[3].Speak {
		t.Errorf("notices = %+v", got)
	}
	mu.Unlock()

	// Past six a minute, notices are dropped.
	var dropped bool
	for range 8 {
		if strings.Contains(result(t, h, "tell", `{"text":"spam"}`), "too many") {
			dropped = true
		}
	}
	if !dropped {
		t.Error("a plugin sent fourteen notices in a minute")
	}
	advance(2 * time.Minute)
	if r := result(t, h, "tell", `{"text":"ok again"}`); !strings.Contains(r, `"shown":true`) {
		t.Errorf("after the minute = %s", r)
	}
	if r := result(t, h, "tell", `{"text":"   "}`); !strings.HasPrefix(r, "error -32602") {
		t.Errorf("empty text = %s", r)
	}
}

func TestNotifyCleansUpText(t *testing.T) {
	var mu sync.Mutex
	var got []host.Notice
	_, h := extRig(t, "", func(c *host.Config) {
		c.Announce = func(n host.Notice) { mu.Lock(); got = append(got, n); mu.Unlock() }
	})
	result(t, h, "tell", `{"text":"line one\n\u001b[31mline two\u0000   `+strings.Repeat("x", 400)+`"}`)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if strings.ContainsAny(got[0].Text, "\n\x1b\x00") || !strings.HasPrefix(got[0].Text, "line one [31mline two x") || len([]rune(got[0].Text)) > 245 {
		t.Errorf("text = %q", got[0].Text)
	}
}

// fakeEvents is an EventSource that tests drive by hand.
type fakeEvents struct {
	mu        sync.Mutex
	subs      map[string]func(json.RawMessage)
	cancelled []string
}

func (f *fakeEvents) Names() []string { return []string{"wake", "inbox.changed"} }

func (f *fakeEvents) Subscribe(name string, send func(json.RawMessage)) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subs == nil {
		f.subs = map[string]func(json.RawMessage){}
	}
	f.subs[name] = send
	return func() { f.mu.Lock(); f.cancelled = append(f.cancelled, name); f.mu.Unlock() }
}

func (f *fakeEvents) emit(name, data string) {
	f.mu.Lock()
	send := f.subs[name]
	f.mu.Unlock()
	if send != nil {
		send(json.RawMessage(data))
	}
}

func TestEventsNeedThePermission(t *testing.T) {
	src := &fakeEvents{}
	_, h := extRig(t, "", func(c *host.Config) { c.Events = src })
	if got := result(t, h, "subscribe", `{"events":["wake"]}`); !strings.HasPrefix(got, "error -32001") {
		t.Errorf("without the permission = %q", got)
	}
	if len(src.subs) != 0 {
		t.Error("a subscription was made without the events permission")
	}
}

func TestEventsAreDeliveredAndEndWithTheProcess(t *testing.T) {
	src := &fakeEvents{}
	_, h := extRig(t, "[permissions]\nevents = true\n", func(c *host.Config) { c.Events = src })

	if got := result(t, h, "subscribe", `{"events":["clipboard"]}`); !strings.HasPrefix(got, "error -32602") || !strings.Contains(got, "inbox.changed, wake") {
		t.Errorf("unknown event = %q", got)
	}
	if got := result(t, h, "subscribe", `{}`); !strings.HasPrefix(got, "error -32602") {
		t.Errorf("no events = %q", got)
	}
	if got := result(t, h, "subscribe", `{"events":["wake","inbox.changed"]}`); got != `{"subscribed":["wake","inbox.changed"]}` {
		t.Fatalf("subscribe = %q", got)
	}
	src.emit("wake", `{"at":"2026-01-02T09:00:00Z"}`)
	src.emit("inbox.changed", `{"source":"Signal","total":3,"unread":2}`)
	waitFor(t, func() bool { return strings.Contains(result(t, h, "events", `{}`), "inbox.changed") })
	got := result(t, h, "events", `{}`)
	if !strings.Contains(got, `"event":"wake"`) || !strings.Contains(got, `"unread":2`) {
		t.Errorf("events received = %q", got)
	}

	// The subscription ends when the process does.
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { src.mu.Lock(); defer src.mu.Unlock(); return len(src.cancelled) == 2 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
