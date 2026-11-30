package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strings"
	"sync"
	"time"

	gomail "github.com/emersion/go-message/mail"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

// serverSource resolves where to connect, once, for both IMAP and SMTP.
type serverSource struct {
	cfg Config
	det *detector

	mu  sync.Mutex
	srv *Servers
}

func (s *serverSource) get(ctx context.Context) (Servers, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return *s.srv, nil
	}
	v, err := s.det.servers(ctx, s.cfg)
	if err != nil {
		return Servers{}, err
	}
	s.srv = &v
	return v, nil
}

// sender sends one finished message.
type sender interface {
	Send(ctx context.Context, from string, to []string, msg []byte) error
}

// smtpSender sends through the owner's outgoing server, one connection per
// message (sending is rare, and a held-open connection only times out).
type smtpSender struct {
	cfg  Config
	src  *serverSource
	tls  *tls.Config
	logf func(string, ...any)
}

func (s *smtpSender) Send(ctx context.Context, from string, to []string, msg []byte) error {
	return s.withClient(ctx, func(c *smtp.Client, ep Endpoint) error {
		if err := c.SendMail(from, to, bytes.NewReader(msg)); err != nil {
			var se *smtp.SMTPError
			if errors.As(err, &se) {
				return fmt.Errorf("the mail server refused the message: %d %s", se.Code, clean(se.Message, 200))
			}
			return &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
		}
		return nil
	})
}

// check connects and signs in without sending anything.
func (s *smtpSender) check(ctx context.Context) error {
	return s.withClient(ctx, func(*smtp.Client, Endpoint) error { return nil })
}

// withClient connects, signs in (trying each login name the provider might
// use) and runs fn.
func (s *smtpSender) withClient(ctx context.Context, fn func(*smtp.Client, Endpoint) error) error {
	srv, err := s.src.get(ctx)
	if err != nil {
		return err
	}
	var lastErr error
	for _, user := range srv.logins(s.cfg) {
		lastErr = s.once(ctx, srv.SMTP, user, fn)
		if !authFailed(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

func (s *smtpSender) once(ctx context.Context, ep Endpoint, user string, fn func(*smtp.Client, Endpoint) error) error {
	tc := &tls.Config{ServerName: ep.Host, MinVersion: tls.VersionTLS12}
	if s.tls != nil {
		tc = s.tls.Clone()
		tc.ServerName = ep.Host
	}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", ep.addr())
	if err != nil {
		return &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
	}
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var c *smtp.Client
	switch ep.Security {
	case secTLS:
		t := tls.Client(conn, tc)
		if err := t.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return &connError{Kind: kindTLS, Host: ep.Host, Err: err}
		}
		c = smtp.NewClient(t)
	case secStartTLS:
		c, err = smtp.NewClientStartTLS(conn, tc)
		if err != nil {
			_ = conn.Close()
			return &connError{Kind: kindTLS, Host: ep.Host, Err: err}
		}
	default:
		c = smtp.NewClient(conn)
	}
	defer func() { _ = c.Close() }()
	if err := c.Hello("localhost"); err != nil {
		return &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
	}
	var auth sasl.Client
	switch {
	case c.SupportsAuth(sasl.Plain):
		auth = sasl.NewPlainClient("", user, s.cfg.Password)
	case c.SupportsAuth(sasl.Login):
		auth = sasl.NewLoginClient(user, s.cfg.Password)
	default:
		return fmt.Errorf("%s does not offer sign-in with a password on this connection", ep.Host)
	}
	if err := c.Auth(auth); err != nil {
		var se *smtp.SMTPError
		if errors.As(err, &se) {
			return &connError{Kind: kindAuth, Host: ep.Host, Err: err}
		}
		return &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
	}
	if err := fn(c, ep); err != nil {
		return err
	}
	_ = c.Quit()
	return nil
}

// outgoing is a message to send, before it is written out.
type outgoing struct {
	From       mail.Address
	To         []*mail.Address
	Cc         []*mail.Address
	Subject    string
	Body       string
	InReplyTo  string
	References []string
	Date       time.Time
}

// build writes the message as RFC 5322 text, and returns it with the
// Message-ID it was given.
func (o outgoing) build() ([]byte, string, error) {
	var h gomail.Header
	h.SetDate(o.Date)
	h.SetAddressList("From", []*mail.Address{&o.From})
	h.SetAddressList("To", o.To)
	if len(o.Cc) > 0 {
		h.SetAddressList("Cc", o.Cc)
	}
	h.SetSubject(o.Subject)
	domain := "localhost"
	if i := strings.LastIndex(o.From.Address, "@"); i >= 0 {
		domain = o.From.Address[i+1:]
	}
	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	id := hex.EncodeToString(rnd[:]) + "@" + domain
	h.Set("Message-ID", "<"+id+">")
	if o.InReplyTo != "" {
		h.Set("In-Reply-To", "<"+o.InReplyTo+">")
		var refs []string
		for _, r := range o.References {
			refs = append(refs, "<"+r+">")
		}
		h.Set("References", strings.Join(refs, " "))
	}
	h.Set("X-Mailer", "Footman")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	var buf bytes.Buffer
	w, err := gomail.CreateSingleInlineWriter(&buf, h)
	if err != nil {
		return nil, "", err
	}
	if _, err := w.Write([]byte(strings.ReplaceAll(o.Body, "\r\n", "\n"))); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), id, nil
}
