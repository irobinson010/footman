package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

// The tests talk to an in-process IMAP server (go-imap's in-memory server)
// and an in-process SMTP server, on 127.0.0.1. No network, no real account.

const (
	testUser = "me@example.com"
	testPass = "app-password"
)

// fakeIMAP is an in-memory mailbox for testUser.
type fakeIMAP struct {
	Host string
	Port int
	user *imapmemserver.User
	// login and pass are the account the server accepts.
	login, pass string

	mu    sync.Mutex
	conns []net.Conn
}

func startIMAP(t *testing.T, tlsCfg *tls.Config) *fakeIMAP {
	t.Helper()
	return startIMAPFor(t, tlsCfg, testUser, testPass)
}

// startIMAPFor is startIMAP for another account, so a test can run two.
func startIMAPFor(t *testing.T, tlsCfg *tls.Config, login, pass string) *fakeIMAP {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser(login, pass)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(user.Create("INBOX", nil))
	must(user.Create("Sent", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrSent}}))
	must(user.Create("Trash", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrTrash}}))
	must(user.Create("Receipts", nil))
	mem.AddUser(user)

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	f := &fakeIMAP{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, user: user, login: login, pass: pass}
	var l net.Listener = &trackListener{Listener: ln, f: f}
	if tlsCfg != nil {
		l = tls.NewListener(l, tlsCfg)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return f
}

// trackListener remembers connections so a test can cut them.
type trackListener struct {
	net.Listener
	f *fakeIMAP
}

func (l *trackListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.f.mu.Lock()
		l.f.conns = append(l.f.conns, c)
		l.f.mu.Unlock()
	}
	return c, err
}

// dropConnections closes every client connection, as a server restart or a
// NAT timeout would.
func (f *fakeIMAP) dropConnections() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		_ = c.Close()
	}
	f.conns = nil
}

// add puts a raw message in a folder and returns its UID.
func (f *fakeIMAP) add(t *testing.T, folder, raw string, flags ...imap.Flag) imap.UID {
	t.Helper()
	return f.addAt(t, testNow, folder, raw, flags...)
}

// addAt is add with the time the server received the message.
func (f *fakeIMAP) addAt(t *testing.T, at time.Time, folder, raw string, flags ...imap.Flag) imap.UID {
	t.Helper()
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\n", "\r\n")
	data, err := f.user.Append(folder, bytes.NewReader([]byte(raw)), &imap.AppendOptions{Flags: flags, Time: at})
	if err != nil {
		t.Fatal(err)
	}
	return data.UID
}

// flags returns the flags of a message.
func (f *fakeIMAP) flags(t *testing.T, folder string, uid imap.UID) []imap.Flag {
	t.Helper()
	c := f.dial(t)
	defer func() { _ = c.Close() }()
	if _, err := c.Select(folder, nil).Wait(); err != nil {
		t.Fatal(err)
	}
	bufs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, Flags: true}).Collect()
	if err != nil || len(bufs) != 1 {
		t.Fatalf("fetch flags: %v %d", err, len(bufs))
	}
	return bufs[0].Flags
}

// sentMsg is what the fake SMTP server received.
type sentMsg struct {
	From string
	To   []string
	Data string
}

// fakeSMTP records every message and requires testUser/testPass.
type fakeSMTP struct {
	Host string
	Port int

	mu        sync.Mutex
	msgs      []sentMsg
	rejectTo  string
	authTries int
	onlyLocal bool // accept the part before the @ as the login name
	login     string
	pass      string
}

func startSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	return startSMTPFor(t, testUser, testPass)
}

// startSMTPFor is startSMTP for another account.
func startSMTPFor(t *testing.T, login, pass string) *fakeSMTP {
	t.Helper()
	f := &fakeSMTP{Host: "127.0.0.1", login: login, pass: pass}
	srv := smtp.NewServer(smtp.BackendFunc(func(*smtp.Conn) (smtp.Session, error) { return &smtpSession{f: f}, nil }))
	srv.Domain = "localhost"
	srv.AllowInsecureAuth = true
	srv.ReadTimeout, srv.WriteTimeout = 10*time.Second, 10*time.Second
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.Port = ln.Addr().(*net.TCPAddr).Port
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return f
}

func (f *fakeSMTP) sent() []sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMsg(nil), f.msgs...)
}

type smtpSession struct {
	f      *fakeSMTP
	authed bool
	from   string
	to     []string
}

func (s *smtpSession) AuthMechanisms() []string { return []string{sasl.Plain} }
func (s *smtpSession) Auth(string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, user, pass string) error {
		s.f.mu.Lock()
		s.f.authTries++
		s.f.mu.Unlock()
		if (user == s.f.login || (s.f.onlyLocal && user == "me")) && pass == s.f.pass {
			s.authed = true
			return nil
		}
		return smtp.ErrAuthFailed
	}), nil
}
func (s *smtpSession) Mail(from string, _ *smtp.MailOptions) error {
	if !s.authed {
		return smtp.ErrAuthRequired
	}
	s.from = from
	return nil
}
func (s *smtpSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.f.mu.Lock()
	reject := s.f.rejectTo
	s.f.mu.Unlock()
	if reject != "" && strings.EqualFold(to, reject) {
		return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "no such user"}
	}
	s.to = append(s.to, to)
	return nil
}
func (s *smtpSession) Data(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.f.mu.Lock()
	s.f.msgs = append(s.f.msgs, sentMsg{From: s.from, To: s.to, Data: string(b)})
	s.f.mu.Unlock()
	return nil
}
func (s *smtpSession) Reset()        { s.from, s.to = "", nil }
func (s *smtpSession) Logout() error { return nil }

// rig is an app wired to the fake servers, with a fixed clock.
type rig struct {
	app  *app
	imap *fakeIMAP
	smtp *fakeSMTP
	cfg  Config
	logs *syncBuf
	now  time.Time
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// testNow is the fixed "now" of the tests: a Wednesday.
var testNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

func newRig(t *testing.T) *rig {
	t.Helper()
	im, sm := startIMAP(t, nil), startSMTP(t)
	cfg := Config{
		Address: testUser, Password: testPass, DisplayName: "Sam Lee",
		IMAPHost: im.Host, IMAPPort: im.Port, SMTPHost: sm.Host, SMTPPort: sm.Port,
		InsecureLoopback: true,
	}
	logs := &syncBuf{}
	logf := func(f string, a ...any) { _, _ = fmt.Fprintf(logs, f+"\n", a...) }
	det := &detector{}
	src := &serverSource{cfg: cfg, det: det}
	mb := newMailbox(cfg, src, logf)
	t.Cleanup(mb.close)
	acct := &account{name: mainAccountName, slug: mainAccountName, cfg: cfg, mb: mb, send: &smtpSender{cfg: cfg, src: src, logf: logf}}
	a := &app{accounts: []*account{acct}, now: func() time.Time { return testNow }, logf: logf}
	return &rig{app: a, imap: im, smtp: sm, cfg: cfg, logs: logs, now: testNow}
}

// run calls a tool the way the host does.
func (r *rig) run(t *testing.T, tool, args string) toolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return r.app.call(ctx, tool, []byte(args))
}

// rawMsg builds a raw message for the fake mailbox.
func rawMsg(from, to, subject, date, body string, extra ...string) string {
	h := "From: " + from + "\nTo: " + to + "\nSubject: " + subject + "\nDate: " + date + "\n"
	for _, e := range extra {
		h += e + "\n"
	}
	if !strings.Contains(h, "Content-Type") {
		h += "Content-Type: text/plain; charset=utf-8\n"
	}
	return h + "\n" + body + "\n"
}

// dial gives a logged-in client to the fake server, for checks that bypass
// the app.
func (f *fakeIMAP) dial(t *testing.T) *imapclient.Client {
	t.Helper()
	c, err := imapclient.DialInsecure(net.JoinHostPort(f.Host, fmt.Sprint(f.Port)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login(f.login, f.pass).Wait(); err != nil {
		t.Fatal(err)
	}
	return c
}
