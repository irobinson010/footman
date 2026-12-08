package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"github.com/irobinson010/footman/internal/permissions"
)

// Two accounts, each with its own in-memory IMAP server and SMTP server:
// "personal" (the main account, me@example.com) and "work"
// (sam.lee@work.example.com). No network and no real account (ADR-0074).

const (
	workUser = "sam.lee@work.example.com"
	workPass = "work-app-password"
)

type multiRig struct {
	app      *app
	personal *fakeIMAP
	work     *fakeIMAP
	smtpP    *fakeSMTP
	smtpW    *fakeSMTP
	accts    []Account
}

func newMultiRig(t *testing.T) *multiRig {
	t.Helper()
	r := &multiRig{
		personal: startIMAP(t, nil), smtpP: startSMTP(t),
		work: startIMAPFor(t, nil, workUser, workPass), smtpW: startSMTPFor(t, workUser, workPass),
	}
	r.accts = []Account{
		{Name: "personal", Slug: "personal", Config: Config{
			Address: testUser, Password: testPass, DisplayName: "Sam Lee",
			IMAPHost: r.personal.Host, IMAPPort: r.personal.Port, SMTPHost: r.smtpP.Host, SMTPPort: r.smtpP.Port, InsecureLoopback: true}},
		{Name: "work", Slug: "work", Config: Config{
			Address: workUser, Password: workPass, DisplayName: "Sam Lee (work)",
			IMAPHost: r.work.Host, IMAPPort: r.work.Port, SMTPHost: r.smtpW.Host, SMTPPort: r.smtpW.Port, InsecureLoopback: true}},
	}
	logs := &syncBuf{}
	logf := func(f string, a ...any) { _, _ = fmt.Fprintf(logs, f+"\n", a...) }
	r.app = &app{now: func() time.Time { return testNow }, logf: logf}
	for _, a := range r.accts {
		c := newAccount(a, &detector{}, logf)
		t.Cleanup(c.mb.close)
		r.app.accounts = append(r.app.accounts, c)
	}
	return r
}

func (r *multiRig) run(t *testing.T, tool, args string) toolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return r.app.call(ctx, tool, []byte(args))
}

// seedBoth: Kate writes to the personal account and the owner has written to
// her there; Noah is known only to the work account (he is in its sent
// folder), and a work message from Kate arrives in the work inbox.
func (r *multiRig) seedBoth(t *testing.T) {
	t.Helper()
	r.personal.add(t, "INBOX", rawMsg("Kate Park <kate@example.com>", testUser, "Dinner Friday", dToday, "Friday at 7?", "Message-ID: <p1@example.com>"))
	r.personal.add(t, "INBOX", rawMsg("Kate Park <kate@example.com>", testUser, "Photos", dYesterday, "Here they are.", "Message-ID: <p2@example.com>"))
	r.personal.add(t, "Sent", rawMsg(testUser, "Kate Park <kate@example.com>", "Re: lunch", dYesterday, "yes"), imap.FlagSeen)
	r.work.add(t, "INBOX", rawMsg("Kate Park <kate.park@partner.example.org>", workUser, "Budget review", dToday, "Can we move the budget review to Monday?", "Message-ID: <w1@partner.example.org>"))
	r.work.add(t, "Sent", rawMsg(workUser, "Noah Smith <noah@work.example.com>", "Report", dYesterday, "done"), imap.FlagSeen)
	r.work.add(t, "Sent", rawMsg(workUser, "Kate Park <kate.park@partner.example.org>", "Hello", dYesterday, "hi"), imap.FlagSeen)
}

func TestSingleAccountConfigIsUnchanged(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	first := Config{Address: "sam@example.com", Password: "pw"}
	accts := loadAccounts(first, getenv)
	if len(accts) != 1 || accts[0].Name != "main" || accts[0].Address != "sam@example.com" || accts[0].Err != nil {
		t.Fatalf("one address and one password: %+v", accts)
	}

	// The tools of a one-account install read as they always did.
	r := newRig(t)
	seed(t, r)
	res := r.run(t, "check_mail", `{}`)
	if res.Err || !strings.Contains(res.Text, "3 unread emails in the inbox.") || strings.Contains(res.Text, "~") || strings.Contains(res.Text, "Account:") {
		t.Errorf("check_mail:\n%s", res.Text)
	}
	if strings.Contains(r.app.accountNote(), "accounts") {
		t.Errorf("the tool descriptions mention accounts: %q", r.app.accountNote())
	}
	read := r.run(t, "read_message", `{"id":"latest","from":"Noah"}`)
	if read.Err || strings.Contains(read.Text, "Account:") || !strings.Contains(read.Text, "Email id=INBOX:") {
		t.Errorf("read_message:\n%s", read.Text)
	}
	// A reply with no account argument still goes out, with the old wording.
	rep := r.run(t, "reply", `{"text":"thanks","contact":"Noah"}`)
	if rep.Err || !strings.HasPrefix(rep.Text, "Replied to Noah Smith") {
		t.Errorf("reply: %+v", rep)
	}
	send := r.run(t, "send_message", `{"contact":"Kate","text":"hello"}`)
	if send.Err || !strings.HasPrefix(send.Text, "Sent to Kate Park") {
		t.Errorf("send_message: %+v", send)
	}
	// Naming the one account is accepted; naming a different one is a question.
	if res := r.run(t, "check_mail", `{"account":"main"}`); res.Err {
		t.Errorf("account main: %s", res.Text)
	}
	if res := r.run(t, "check_mail", `{"account":"work"}`); !res.Err || !strings.Contains(res.Text, "no email account called") {
		t.Errorf("unknown account: %+v", res)
	}
}

func TestLoadAccountsFromTheEnvironment(t *testing.T) {
	env := map[string]string{
		"FOOTMAN_CONFIG_ACCOUNT1_NAME":      "Personal",
		"FOOTMAN_CONFIG_ACCOUNT2_NAME":      "Work",
		"FOOTMAN_CONFIG_ACCOUNT2_ADDRESS":   "sam.lee@work.example.com",
		"FOOTMAN_CONFIG_ACCOUNT2_PASSWORD":  "abcd efgh ijkl mnop",
		"FOOTMAN_CONFIG_ACCOUNT2_IMAP_PORT": "993",
		// A name with no address, and a name used twice: unusable, not fatal.
		"FOOTMAN_CONFIG_ACCOUNT3_NAME":     "Holiday",
		"FOOTMAN_CONFIG_ACCOUNT4_NAME":     "work",
		"FOOTMAN_CONFIG_ACCOUNT4_ADDRESS":  "noah@example.net",
		"FOOTMAN_CONFIG_ACCOUNT4_PASSWORD": "pw",
	}
	accts := loadAccounts(Config{Address: "sam@example.com", Password: "pw"}, func(k string) string { return env[k] })
	if len(accts) != 4 {
		t.Fatalf("%d accounts", len(accts))
	}
	if accts[0].Name != "Personal" || accts[0].Slug != "personal" {
		t.Errorf("main = %+v", accts[0])
	}
	w := accts[1]
	if w.Err != nil || w.Slug != "work" || w.Password != "abcdefghijklmnop" || w.IMAPPort != 993 {
		t.Errorf("work = %+v", w)
	}
	if accts[2].Err == nil || !strings.Contains(accts[2].Err.Error(), "Holiday") {
		t.Errorf("holiday = %v", accts[2].Err)
	}
	if accts[3].Err == nil || !strings.Contains(accts[3].Err.Error(), "already used") {
		t.Errorf("duplicate name = %v", accts[3].Err)
	}
	if accts[3].Slug == accts[1].Slug {
		t.Error("two accounts share an id prefix")
	}
}

func TestCheckMailEveryAccountSaysCountsOnlyWhenSeveralHaveMail(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	res := r.run(t, "check_mail", `{}`)
	if res.Err {
		t.Fatal(res.Text)
	}
	for _, want := range []string{"Unread email in 2 inboxes: personal 2, work 1.", "2 unread emails in the personal inbox", "1 unread email in the work inbox", "id=personal~INBOX:", "id=work~INBOX:", "Budget review"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("missing %q in:\n%s", want, res.Text)
		}
	}

	// Only the work account has mail: no per-account counts, but the
	// account is named, because there is more than one inbox.
	r2 := newMultiRig(t)
	r2.work.add(t, "INBOX", rawMsg("Kate Park <kate.park@partner.example.org>", workUser, "Budget review", dToday, "Monday?"))
	res = r2.run(t, "check_mail", `{}`)
	if res.Err || strings.Contains(res.Text, "inboxes:") || !strings.Contains(res.Text, "1 unread email in the work inbox") {
		t.Errorf("one account with mail:\n%s", res.Text)
	}
	// Nothing anywhere.
	r3 := newMultiRig(t)
	if res := r3.run(t, "check_mail", `{}`); res.Err || !strings.Contains(res.Text, "No unread email in any inbox") {
		t.Errorf("nothing new: %+v", res)
	}
}

func TestOneAccountFailingDoesNotHideTheOthersMail(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	r.app.accounts[1].cfg.Password = "wrong"
	r.app.accounts[1].mb = newMailbox(r.app.accounts[1].cfg, &serverSource{cfg: r.app.accounts[1].cfg, det: &detector{}}, nil)
	t.Cleanup(r.app.accounts[1].mb.close)
	res := r.run(t, "check_mail", `{}`)
	if res.Err || !strings.Contains(res.Text, "2 unread emails in the personal inbox") || !strings.Contains(res.Text, "Could not check the work account") {
		t.Errorf("%+v", res)
	}
}

func TestAccountIsSelectedByName(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)

	for _, said := range []string{"work", "Work", "my work email", "wrk"} {
		res := r.run(t, "list_messages", fmt.Sprintf(`{"account":%q}`, said))
		if res.Err || !strings.Contains(res.Text, "Budget review") || strings.Contains(res.Text, "Dinner Friday") {
			t.Errorf("account %q:\n%s", said, res.Text)
		}
	}
	// "read my personal emails from Kate" finds the personal Kate only.
	res := r.run(t, "list_messages", `{"account":"personal","from":"Kate"}`)
	if res.Err || !strings.Contains(res.Text, "Dinner Friday") || !strings.Contains(res.Text, "Photos") || strings.Contains(res.Text, "Budget review") {
		t.Errorf("personal from Kate:\n%s", res.Text)
	}
	// "main" is another way to say the first account, whatever it is called.
	if res := r.run(t, "list_messages", `{"account":"main"}`); res.Err || !strings.Contains(res.Text, "Dinner Friday") {
		t.Errorf("account main:\n%s", res.Text)
	}
	// Without an account every inbox is searched, each under its own name.
	res = r.run(t, "list_messages", `{"from":"Kate"}`)
	for _, want := range []string{"in the personal account", "in the work account", "Dinner Friday", "Budget review"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("missing %q in:\n%s", want, res.Text)
		}
	}
	// The newest message across accounts is the work one, and it is read
	// from work with the account's name shown.
	read := r.run(t, "read_message", `{"id":"latest","from":"Kate","account":"work"}`)
	if read.Err || !strings.Contains(read.Text, "Account: work") || !strings.Contains(read.Text, "budget review to Monday") {
		t.Errorf("latest from Kate at work:\n%s", read.Text)
	}
	// An id says which account it is in, and the other account refuses it.
	id := regexpID(t, r.run(t, "list_messages", `{"account":"work"}`).Text)
	if !strings.HasPrefix(id, "work~INBOX:") {
		t.Fatalf("id = %q", id)
	}
	if res := r.run(t, "read_message", fmt.Sprintf(`{"id":%q}`, id)); res.Err || !strings.Contains(res.Text, "Account: work") {
		t.Errorf("read by id:\n%s", res.Text)
	}
	if res := r.run(t, "read_message", fmt.Sprintf(`{"id":%q,"account":"personal"}`, id)); !res.Err || !strings.Contains(res.Text, "in the work account") {
		t.Errorf("an id with the wrong account: %+v", res)
	}
}

func regexpID(t *testing.T, text string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "id=")
	if !ok {
		t.Fatalf("no id in:\n%s", text)
	}
	id, _, _ := strings.Cut(rest, " ")
	return id
}

func TestUnknownOrAmbiguousAccountNameIsAQuestionNotAGuess(t *testing.T) {
	mk := func(names ...string) *app {
		a := &app{now: time.Now, logf: func(string, ...any) {}}
		for _, n := range names {
			a.accounts = append(a.accounts, &account{name: n, slug: accountSlug(n), cfg: Config{Address: accountSlug(n) + "@example.com"}})
		}
		return a
	}
	a := mk("personal", "Work Gmail", "Work Fastmail")
	for _, said := range []string{"holiday", "school"} {
		_, err := a.pickAccount(said, false)
		if err == nil || !strings.Contains(err.Error(), "no email account called") || !strings.Contains(err.Error(), "Work Gmail") || !strings.Contains(err.Error(), "Ask the user") {
			t.Errorf("%q: %v", said, err)
		}
	}
	_, err := a.pickAccount("work", false)
	if err == nil || !strings.Contains(err.Error(), "more than one email account fits") || !strings.Contains(err.Error(), "Work Fastmail") {
		t.Errorf("work: %v", err)
	}
	if c, err := a.pickAccount("work gmail email", false); err != nil || c.name != "Work Gmail" {
		t.Errorf("work gmail: %v %v", c, err)
	}
	if c, err := a.pickAccount("", false); err != nil || c != a.accounts[0] {
		t.Errorf("no name is the main account: %v %v", c, err)
	}
	if c, err := a.pickAccount("work@example.com", false); err == nil {
		t.Errorf("an address that is nobody's: %v", c)
	}
	if c, err := a.pickAccount("work-gmail@example.com", false); err != nil || c.name != "Work Gmail" {
		t.Errorf("an account's address: %v %v", c, err)
	}
	// A near miss reads, but is not sent from without asking.
	if c, err := a.pickAccount("persnal", false); err != nil || c.name != "personal" {
		t.Errorf("reading a mis-heard name: %v %v", c, err)
	}
	if _, err := a.pickAccount("persnal", true); err == nil || !strings.Contains(err.Error(), "closest is \"personal\"") {
		t.Errorf("sending from a mis-heard name: %v", err)
	}
	// And through the tools, an unknown name is a question, nothing is sent.
	r := newMultiRig(t)
	r.seedBoth(t)
	res := r.run(t, "send_message", `{"account":"holiday","contact":"Kate","text":"hi"}`)
	if !res.Err || !strings.Contains(res.Text, "Ask the user") || len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Errorf("%+v", res)
	}
}

func TestReplyAlwaysGoesFromTheAccountTheMessageArrivedIn(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	read := r.run(t, "read_message", `{"id":"latest","from":"Kate","account":"work"}`)
	if read.Err {
		t.Fatal(read.Text)
	}
	// The AI names the wrong account: refused, nothing sent.
	res := r.run(t, "reply", `{"text":"Monday works","contact":"Kate","account":"personal"}`)
	if !res.Err || !strings.Contains(res.Text, "arrived in the work account") || len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Errorf("wrong account: %+v", res)
	}
	// No account at all: refused with the right one named, so the spoken
	// question can say it.
	res = r.run(t, "reply", `{"text":"Monday works","contact":"Kate"}`)
	if !res.Err || !strings.Contains(res.Text, `account set to "work"`) || len(r.smtpW.sent()) != 0 {
		t.Errorf("no account: %+v", res)
	}
	res = r.run(t, "reply", `{"text":"Monday works","contact":"Kate","account":"work"}`)
	if res.Err || !strings.Contains(res.Text, "Replied from the work account to Kate Park") {
		t.Fatalf("%+v", res)
	}
	if len(r.smtpP.sent()) != 0 {
		t.Error("the reply went out through the personal account")
	}
	sent := r.smtpW.sent()
	if len(sent) != 1 || sent[0].From != workUser || len(sent[0].To) != 1 || sent[0].To[0] != "kate.park@partner.example.org" {
		t.Fatalf("sent = %+v", sent)
	}
	for _, want := range []string{"Re: Budget review", "In-Reply-To: <w1@partner.example.org>", "Monday works", "Sam Lee (work)"} {
		if !strings.Contains(sent[0].Data, want) {
			t.Errorf("missing %q in:\n%s", want, sent[0].Data)
		}
	}
	// A reply by id works the same: the id carries the account.
	listed := r.run(t, "list_messages", `{"account":"personal","from":"Kate"}`)
	id := regexpID(t, listed.Text)
	res = r.run(t, "reply", fmt.Sprintf(`{"id":%q,"text":"7 is fine","account":"personal"}`, id))
	if res.Err || !strings.Contains(res.Text, "Replied from the personal account") || len(r.smtpP.sent()) != 1 || r.smtpP.sent()[0].From != testUser {
		t.Errorf("reply by id: %+v", res)
	}
}

func TestNewMessageNeedsAnAccountAndTheQuestionNamesIt(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	// More than one account: the call must say which sends.
	res := r.run(t, "send_message", `{"contact":"Kate","text":"hello"}`)
	if !res.Err || !strings.Contains(res.Text, `account set to "personal"`) || len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Errorf("no account: %+v", res)
	}
	// The spoken question names the account.
	const args = `{"account":"work","contact":"Noah","text":"The report is done."}`
	if q := permissions.Question("email__send_message", json.RawMessage(args)); q != "Send from work to Noah: The report is done.?" {
		t.Errorf("question = %q", q)
	}
	if q := permissions.Question("email__reply", json.RawMessage(`{"account":"work","text":"ok"}`)); q != "Send this reply from work: ok?" {
		t.Errorf("reply question = %q", q)
	}
	res = r.run(t, "send_message", args)
	if res.Err || !strings.Contains(res.Text, "Sent from the work account to Noah Smith") {
		t.Fatalf("%+v", res)
	}
	if s := r.smtpW.sent(); len(s) != 1 || s[0].From != workUser || s[0].To[0] != "noah@work.example.com" {
		t.Errorf("work sent %+v", s)
	}
	if len(r.smtpP.sent()) != 0 {
		t.Error("sent from the wrong account")
	}
}

func TestANameKnownOnlyInAnotherAccountIsNotSentFromTheWrongOne(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	// Noah is a correspondent of the work account only. "Email Noah" from
	// the personal account must come back as a question.
	res := r.run(t, "send_message", `{"account":"personal","contact":"Noah","text":"The report is done."}`)
	if !res.Err || !strings.Contains(res.Text, "work account does write to them") || !strings.Contains(res.Text, "Ask the user") {
		t.Errorf("%+v", res)
	}
	if len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Error("something was sent")
	}
	// A name nobody knows is the ordinary not-found question.
	res = r.run(t, "send_message", `{"account":"personal","contact":"Zed","text":"hi"}`)
	if !res.Err || strings.Contains(res.Text, "does write to them") || !strings.Contains(res.Text, "No recent correspondent") {
		t.Errorf("%+v", res)
	}
	// Kate has two addresses: each account knows its own. From personal she
	// is kate@example.com, from work kate.park@partner.example.org.
	for acct, want := range map[string]string{"personal": "kate@example.com", "work": "kate.park@partner.example.org"} {
		res := r.run(t, "send_message", fmt.Sprintf(`{"account":%q,"contact":"Kate","text":"hi"}`, acct))
		if res.Err || !strings.Contains(res.Text, want) {
			t.Errorf("%s: %+v", acct, res)
		}
	}
	// An address the owner gives is used as given, from the named account.
	res = r.run(t, "send_message", `{"account":"work","contact":"noah@work.example.com","text":"hi"}`)
	if res.Err {
		t.Errorf("%+v", res)
	}
}

func TestEachAccountConnectsOnlyWhenAsked(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	r.work.mu.Lock()
	r.work.conns = nil
	r.work.mu.Unlock()
	if res := r.run(t, "check_mail", `{"account":"personal"}`); res.Err {
		t.Fatal(res.Text)
	}
	r.work.mu.Lock()
	n := len(r.work.conns)
	r.work.mu.Unlock()
	if n != 0 {
		t.Errorf("the work account opened %d connections for a question about personal", n)
	}
	for i := 0; i < 3; i++ {
		r.run(t, "check_mail", `{}`)
	}
	r.work.mu.Lock()
	n = len(r.work.conns)
	r.work.mu.Unlock()
	if n != 1 {
		t.Errorf("the work account used %d connections, want one", n)
	}
}

func TestToolDescriptionsNameTheAccountsOnlyWhenThereAreSeveral(t *testing.T) {
	r := newMultiRig(t)
	note := r.app.accountNote()
	if !strings.Contains(note, "personal, work") || !strings.Contains(note, "personal is the main one") {
		t.Errorf("note = %q", note)
	}
	var out bytes.Buffer
	s := &server{app: r.app, out: &out}
	tools := s.listTools()
	if len(tools) != 5 {
		t.Fatalf("%d tools", len(tools))
	}
	for _, tl := range tools {
		if !strings.Contains(tl["description"].(string), "personal, work") {
			t.Errorf("%v: %q", tl["name"], tl["description"])
		}
		props := tl["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if _, ok := props["account"]; !ok {
			t.Errorf("%v has no account argument", tl["name"])
		}
	}
}

func TestSetupTestsEveryAccountAndReportsEachInPlainWords(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	var out bytes.Buffer
	err := runSetup(context.Background(), r.accts, &detector{}, nil, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{`=== Account "personal" (me@example.com) ===`, `=== Account "work" (sam.lee@work.example.com) ===`, "OK (2 unread emails in the inbox)", "OK (1 unread email in the inbox)", "personal: ready for reading and sending", "work: ready for reading and sending", "All set"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), testPass) || strings.Contains(out.String(), workPass) || strings.Contains(out.String(), "FAILED") {
		t.Errorf("output:\n%s", out.String())
	}
	if len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Error("setup sent a message")
	}
}

func TestSetupOneFailingAccountDoesNotHideTheOthers(t *testing.T) {
	r := newMultiRig(t)
	r.seedBoth(t)
	accts := append([]Account(nil), r.accts...)
	accts[1].Password = "wrong"
	accts = append(accts, Account{Name: "holiday", Slug: "holiday", Err: errors.New("holiday has no address")})
	var out bytes.Buffer
	err := runSetup(context.Background(), accts, &detector{}, nil, &out)
	if !errors.Is(err, errSetupFailed) {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{
		"OK (2 unread emails in the inbox)", // personal read fine
		`refused the sign-in for sam.lee@work.example.com`,
		"The email plugin is not ready for the work account",
		"Problem: holiday has no address",
		"personal: ready for reading and sending",
		"work: NOT ready",
		"holiday: NOT ready",
		"The accounts that are ready work already",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "wrong") && strings.Contains(s, "password: wrong") {
		t.Errorf("the password was printed:\n%s", s)
	}
	if n := strings.Count(s, "FAILED"); n != 2 { // work's read and send
		t.Errorf("%d FAILED lines:\n%s", n, s)
	}
	if len(r.smtpP.sent())+len(r.smtpW.sent()) != 0 {
		t.Error("setup sent a message")
	}
}
