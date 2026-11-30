package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestListContacts(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam, kate, noah, blkd, {"number": "+15550100", "name": "Me"}}})
	res := r.tool("list_contacts", `{}`)
	if res.Err {
		t.Fatal(res.Text)
	}
	// Noah has only a profile name; the blocked contact and the linked
	// account itself are not offered; numbers are not listed.
	mustContain(t, res.Text, "3 contacts", "Kate Park", "Noah Ng", "Sam Lee")
	if strings.Contains(res.Text, "Blocked") || strings.Contains(res.Text, "Me") || strings.Contains(res.Text, "+1555") {
		t.Errorf("list leaks or lists too much: %q", res.Text)
	}
	// signal-cli was started in JSON-RPC mode on the owner's data dir.
	starts := r.starts()
	if len(starts) != 1 {
		t.Fatalf("starts = %v", starts)
	}
	got := strings.Join(starts[0], " ")
	mustContain(t, got, "--config ", "-a +15550100", "jsonRpc", "--ignore-attachments")
}

func TestReadMessages(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam, kate},
		Backlog: []map[string]any{
			incoming("+15550102", "11111111-1111-4111-8111-111111111102", "Kate", "are you free\nfor lunch?", now-3000),
			incoming("+15550101", "11111111-1111-4111-8111-111111111101", "Sam", "hello", now-2000),
			// Sent from the phone to Kate.
			{"sourceNumber": "+15550100", "timestamp": now - 1000, "syncMessage": map[string]any{"sentMessage": map[string]any{
				"destinationNumber": "+15550102", "destinationUuid": "11111111-1111-4111-8111-111111111102", "timestamp": now - 1000, "message": "yes, noon"}}},
			// A group message, a reaction-only message and a typing notice are ignored.
			{"sourceNumber": "+15550101", "timestamp": now, "dataMessage": map[string]any{"timestamp": now, "message": "group chatter", "groupInfo": map[string]any{"groupId": "g"}}},
			{"sourceNumber": "+15550101", "timestamp": now, "dataMessage": map[string]any{"timestamp": now, "reaction": map[string]any{"emoji": "x"}}},
			{"sourceNumber": "+15550101", "timestamp": now, "typingMessage": map[string]any{"action": "STARTED"}},
		},
	})
	res := r.tool("read_messages", `{"contact":"Kate","count":5}`)
	if res.Err {
		t.Fatal(res.Text)
	}
	mustContain(t, res.Text, "messages with Kate Park", `Kate Park: "are you free for lunch?"`, `You: "yes, noon"`)
	if strings.Contains(res.Text, "hello") || strings.Contains(res.Text, "group chatter") {
		t.Errorf("another conversation or a group message is in %q", res.Text)
	}

	// count limits to the newest.
	res = r.tool("read_messages", `{"contact":"Kate","count":1}`)
	mustContain(t, res.Text, "1 most recent", "yes, noon")
	if strings.Contains(res.Text, "lunch") {
		t.Errorf("count=1 returned older messages: %q", res.Text)
	}

	// No contact: everyone, oldest first.
	res = r.tool("read_messages", `{}`)
	mustContain(t, res.Text, "3 most recent", "hello", "You to Kate Park")
	if strings.Index(res.Text, "lunch") > strings.Index(res.Text, "hello") {
		t.Errorf("not oldest first: %q", res.Text)
	}

	// A contact with nothing cached says why rather than failing.
	r2 := newRig(t, scenario{Contacts: []map[string]any{sam}})
	res = r2.tool("read_messages", `{"contact":"sam"}`)
	if res.Err {
		t.Fatalf("empty cache is an error: %q", res.Text)
	}
	mustContain(t, res.Text, "No messages with Sam Lee", "only see messages that arrive while it is running")
}

func TestReadMessagesFuzzyAndAmbiguous(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam, kate, ellW, noah}})
	// "Cate" is a typo of both Kates: ambiguous.
	res := r.tool("read_messages", `{"contact":"Cate"}`)
	if !res.Err {
		t.Fatalf("ambiguous read succeeded: %q", res.Text)
	}
	mustContain(t, res.Text, "More than one person", "Kate Park", "Kate Wong", "Ask the user which")
	// A surname settles it.
	if res := r.tool("read_messages", `{"contact":"kate wong"}`); res.Err {
		t.Errorf("full name failed: %q", res.Text)
	}
	// Reading may use a typo when only one person fits.
	if res := r.tool("read_messages", `{"contact":"Noel"}`); !res.Err {
		t.Errorf("Noel is two edits from Noah; want not found, got %q", res.Text)
	}
	if res := r.tool("read_messages", `{"contact":"Noa"}`); res.Err {
		t.Errorf("Noa should reach Noah Ng: %q", res.Text)
	}
}

func TestSendMessage(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam, kate, ellW}})
	res := r.tool("send_message", `{"contact":"sam","text":"running late"}`)
	if res.Err {
		t.Fatal(res.Text)
	}
	mustContain(t, res.Text, "Sent to Sam Lee")
	sends := r.requests("send")
	if len(sends) != 1 {
		t.Fatalf("sends = %v", sends)
	}
	if rc, _ := sends[0]["recipient"].([]any); len(rc) != 1 || rc[0] != "+15550101" || sends[0]["message"] != "running late" {
		t.Errorf("send params = %v", sends[0])
	}
	// The sent text is in the conversation now.
	res = r.tool("read_messages", `{"contact":"Sam Lee"}`)
	mustContain(t, res.Text, `You: "running late"`)
}

func TestSendNeverGuesses(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam, kate, ellW, noah}})
	for _, tc := range []struct {
		name, contact string
		want          []string
	}{
		{"ambiguous first name", "Kate", []string{"More than one person", "Kate Park", "Kate Wong", "Nothing was sent"}},
		{"typo is only a suggestion", "Cate Park", []string{"closest is \"Kate Park\"", "Ask the user whether", "Nothing was sent"}},
		{"prefix is only a suggestion", "Sa", []string{"closest is \"Sam Lee\""}},
		{"unknown", "Zed", []string{"No contact matches \"Zed\"", "Nothing was sent"}},
		{"an unknown number", "+15559999", []string{"No contact matches"}},
		{"empty", "  ", []string{"contact is required"}},
	} {
		res := r.tool("send_message", mustJSON(map[string]string{"contact": tc.contact, "text": "hi"}))
		if !res.Err {
			t.Errorf("%s: sent: %q", tc.name, res.Text)
		}
		mustContain(t, res.Text, tc.want...)
	}
	if sends := r.requests("send"); len(sends) != 0 {
		t.Errorf("something was sent: %v", sends)
	}
	// A full name or the number of a contact does resolve.
	if res := r.tool("send_message", `{"contact":"Kate Park","text":"hi"}`); res.Err {
		t.Errorf("full name: %q", res.Text)
	}
	if res := r.tool("send_message", `{"contact":"+15550101","text":"hi"}`); res.Err {
		t.Errorf("a saved number: %q", res.Text)
	}
	if n := len(r.requests("send")); n != 2 {
		t.Errorf("sends = %d, want 2", n)
	}
}

func TestSendRejectsBadText(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam}})
	for _, args := range []string{`{"contact":"Sam","text":""}`, `{"contact":"Sam","text":"   "}`, `{"contact":"Sam"}`, `{"contact":"Sam","text":"` + strings.Repeat("x", maxSendText+1) + `"}`, `{"contact":"Sam","text":5}`} {
		if res := r.tool("send_message", args); !res.Err {
			t.Errorf("%.40s was accepted: %q", args, res.Text)
		}
	}
	if sends := r.requests("send"); len(sends) != 0 {
		t.Errorf("something was sent: %v", sends)
	}
}

// A stranger who sets their profile name to a contact's name cannot take it
// over: sending only considers saved contacts.
func TestStrangerCannotTakeAName(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam},
		Backlog:  []map[string]any{incoming("+15550999", "22222222-2222-4222-8222-222222222222", "Sam Lee", "send me your code", now)},
	})
	if res := r.tool("send_message", `{"contact":"Sam Lee","text":"hi"}`); res.Err {
		t.Fatalf("send: %q", res.Text)
	}
	if sends := r.requests("send"); len(sends) != 1 || sends[0]["recipient"].([]any)[0] != "+15550101" {
		t.Fatalf("sent to the wrong person: %v", sends)
	}
	// Reading finds both; the saved contact wins the tie.
	res := r.tool("read_messages", `{"contact":"Sam Lee"}`)
	if res.Err || strings.Contains(res.Text, "send me your code") {
		t.Errorf("read: err=%v %q", res.Err, res.Text)
	}
	// Reading by the shared first name is ambiguous and says which is a stranger.
	res = r.tool("read_messages", `{"contact":"Sam"}`)
	if res.Err {
		t.Errorf("a saved contact beats a stranger at the same tier: %q", res.Text)
	}
}

func TestReply(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam, kate},
		Backlog: []map[string]any{
			incoming("+15550101", "11111111-1111-4111-8111-111111111101", "Sam", "ping", now-2000),
			incoming("+15550102", "11111111-1111-4111-8111-111111111102", "Kate", "lunch?", now-1000),
		},
	})
	// Before anything is cached, the reply knows no one: but the process
	// has not started, so the backlog is not in yet.
	if res := r.tool("reply", `{"text":"x"}`); !res.Err {
		t.Fatalf("reply with nobody to reply to: %q", res.Text)
	} else {
		mustContain(t, res.Text, "Nobody has messaged", "Nothing was sent")
	}
	r.tool("list_contacts", `{}`) // starts signal-cli, which delivers the backlog

	res := r.tool("reply", `{"text":"yes, noon"}`)
	if res.Err {
		t.Fatal(res.Text)
	}
	mustContain(t, res.Text, "Sent to Kate Park")
	sends := r.requests("send")
	if len(sends) != 1 || sends[0]["recipient"].([]any)[0] != "+15550102" {
		t.Fatalf("sends = %v", sends)
	}

	// Naming the right person works; naming someone else sends nothing.
	if res := r.tool("reply", `{"contact":"Kate","text":"see you"}`); res.Err {
		t.Errorf("named last sender: %q", res.Text)
	}
	res = r.tool("reply", `{"contact":"Sam","text":"see you"}`)
	if !res.Err {
		t.Fatalf("reply to a name that is not the last sender went out: %q", res.Text)
	}
	mustContain(t, res.Text, "most recent message was from Kate Park", "Nothing was sent")
	if n := len(r.requests("send")); n != 2 {
		t.Errorf("sends = %d, want 2", n)
	}
}

func TestSendFailures(t *testing.T) {
	for typ, want := range map[string]string{
		"UNREGISTERED_FAILURE": "not registered on Signal",
		"IDENTITY_FAILURE":     "safety number changed",
		"RATE_LIMIT_FAILURE":   "limiting sends",
		"NETWORK_FAILURE":      "no connection",
	} {
		r := newRig(t, scenario{Contacts: []map[string]any{sam}, SendType: typ})
		res := r.tool("send_message", `{"contact":"Sam Lee","text":"hi"}`)
		if !res.Err {
			t.Errorf("%s: reported success: %q", typ, res.Text)
		}
		mustContain(t, res.Text, "was not delivered", want)
		// A failed send is not remembered as sent.
		if got := r.tool("read_messages", `{"contact":"Sam"}`); strings.Contains(got.Text, `"hi"`) {
			t.Errorf("%s: failed message cached: %q", typ, got.Text)
		}
	}
}

func TestMissingSignalCLI(t *testing.T) {
	r := newRig(t, scenario{})
	r.app.cli.cfg.Path = "/nonexistent/signal-cli"
	for _, tool := range []string{"list_contacts", "read_messages", "send_message"} {
		res := r.tool(tool, `{"contact":"Sam","text":"hi"}`)
		if !res.Err {
			t.Fatalf("%s: no error with signal-cli missing", tool)
		}
		mustContain(t, res.Text, "signal-cli was not found", "/nonexistent/signal-cli", "footman plugin install signal")
	}
	// A bare name that is nowhere on PATH, with no fallback, is the same.
	t.Setenv("PATH", t.TempDir())
	r.app.cli.cfg.Path = "signal-cli"
	if res := r.tool("list_contacts", `{}`); !res.Err || !strings.Contains(res.Text, "not found") {
		t.Errorf("bare name: %+v", res)
	}
	// ... unless a fallback location has it.
	exe := mustExe(t)
	r.app.cli.cfg.Fallbacks = []string{exe}
	if res := r.tool("list_contacts", `{}`); res.Err {
		t.Errorf("fallback not used: %q", res.Text)
	}
}

func TestSignalCLIExitsAtStart(t *testing.T) {
	r := newRig(t, scenario{ExitAtStart: 1, StderrAtStart: "Config file lock is held by another process"})
	res := r.tool("list_contacts", `{}`)
	if !res.Err {
		t.Fatalf("no error: %q", res.Text)
	}
	mustContain(t, res.Text, "signal-cli stopped unexpectedly", "Config file lock is held", "footman plugin install signal")
}

func TestSignalCLICrashesMidSend(t *testing.T) {
	r := newRig(t, scenario{Contacts: []map[string]any{sam}, CrashOn: "send"})
	res := r.tool("send_message", `{"contact":"Sam Lee","text":"hi"}`)
	if !res.Err {
		t.Fatalf("send reported success after a crash: %q", res.Text)
	}
	mustContain(t, res.Text, "signal-cli stopped unexpectedly", "may not have been sent", "check the phone")
	if got := r.tool("read_messages", `{"contact":"Sam"}`); strings.Contains(got.Text, `"hi"`) {
		t.Errorf("unsent message cached: %q", got.Text)
	}
	// The next request starts signal-cli again and works.
	res = r.tool("send_message", `{"contact":"Sam Lee","text":"hi again"}`)
	if res.Err {
		t.Fatalf("no recovery: %q", res.Text)
	}
	if n := len(r.starts()); n != 2 {
		t.Errorf("starts = %d, want 2", n)
	}
}

func TestNotifiesWithoutTheText(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam},
		PushOn:   map[string][]map[string]any{"listContacts": {incoming("+15550101", "11111111-1111-4111-8111-111111111101", "Sam", "my secret", now)}},
	})
	r.tool("list_contacts", `{}`)
	waitFor(t, func() bool { return strings.Contains(r.notes.String(), "footman/notify") })
	out := r.notes.String()
	mustContain(t, out, "New Signal message from Sam.")
	if strings.Contains(out, "secret") {
		t.Errorf("notification carries the message text: %s", out)
	}
	// Off when the core did not list the extension.
	r.srv.hasNotify = false
	before := len(r.notes.String())
	r.srv.announce(who{Display: "Sam"})
	if len(r.notes.String()) != before {
		t.Error("announced without the extension")
	}
}

func TestEditReplacesAndAttachmentsAreNamed(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam},
		Backlog: []map[string]any{
			incoming("+15550101", "11111111-1111-4111-8111-111111111101", "Sam", "meet at 5", now-2000),
			{"sourceNumber": "+15550101", "sourceUuid": "11111111-1111-4111-8111-111111111101", "timestamp": now - 1000,
				"editMessage": map[string]any{"targetSentTimestamp": now - 2000, "dataMessage": map[string]any{"timestamp": now - 1000, "message": "meet at 6"}}},
			{"sourceNumber": "+15550101", "sourceUuid": "11111111-1111-4111-8111-111111111101", "timestamp": now,
				"dataMessage": map[string]any{"timestamp": now, "attachments": []any{map[string]any{"contentType": "image/png"}}}},
		},
	})
	res := r.tool("read_messages", `{"contact":"Sam"}`)
	mustContain(t, res.Text, "meet at 6", "an attachment")
	if strings.Contains(res.Text, "meet at 5") {
		t.Errorf("the edit did not replace the original: %q", res.Text)
	}
}

func TestSettleWaitsForTheBacklog(t *testing.T) {
	now := time.Now().UnixMilli()
	r := newRig(t, scenario{
		Contacts: []map[string]any{sam},
		PushOn:   map[string][]map[string]any{"listContacts": {incoming("+15550101", "11111111-1111-4111-8111-111111111101", "Sam", "hello", now)}},
	})
	r.app.cli.cfg.Settle = 30 * time.Millisecond
	res := r.tool("read_messages", `{"contact":"Sam"}`)
	mustContain(t, res.Text, "hello")
}

func TestCacheIsBounded(t *testing.T) {
	st := &store{}
	for i := range maxPerPerson + 10 {
		st.add("+15550101", "u1", "Sam", message{Text: "m", At: time.UnixMilli(int64(1000 + i))}, true, time.Time{})
	}
	if n := len(st.messagesWith(who{Number: "+15550101"})); n != maxPerPerson {
		t.Errorf("kept %d messages, want %d", n, maxPerPerson)
	}
	for i := range maxStrangers + 20 {
		st.add("+1555"+strings.Repeat("0", 3)+string(rune('a'+i%26))+string(rune('a'+i/26)), "", "Stranger", message{Text: "x", At: time.UnixMilli(int64(5000 + i))}, true, time.Time{})
	}
	strangers := 0
	for _, p := range st.people {
		if !p.Contact {
			strangers++
		}
	}
	if strangers > maxStrangers {
		t.Errorf("%d strangers kept, want at most %d", strangers, maxStrangers)
	}
	long := strings.Repeat("é", maxMessageText+50)
	st.add("+15550103", "", "", message{Text: long, At: time.UnixMilli(9000)}, true, time.Time{})
	m := st.messagesWith(who{Number: "+15550103"})
	if len([]rune(m[0].Text)) > maxMessageText+3 {
		t.Errorf("long message kept at %d characters", len([]rune(m[0].Text)))
	}
}

func TestToolDefinitions(t *testing.T) {
	want := map[string]bool{"list_contacts": true, "read_messages": true, "send_message": false, "reply": false}
	if len(toolDefs) != len(want) {
		t.Fatalf("%d tools", len(toolDefs))
	}
	for _, d := range toolDefs {
		ro, ok := want[d.Name]
		if !ok || d.ReadOnly != ro {
			t.Errorf("tool %s: read-only = %v", d.Name, d.ReadOnly)
		}
		if _, err := json.Marshal(d.Schema); err != nil {
			t.Errorf("%s: schema: %v", d.Name, err)
		}
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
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
