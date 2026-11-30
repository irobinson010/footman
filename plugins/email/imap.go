package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
)

const dialTimeout = 15 * time.Second

// summary is one message as a list shows it.
type summary struct {
	ID        string
	UID       imap.UID
	Folder    string
	Validity  uint32
	From      *mail.Address
	To        []*mail.Address
	Subject   string
	Date      time.Time
	Unread    bool
	MessageID string
}

// query is what list_messages asks for.
type query struct {
	From       []string // any of these (names or addresses, matched inside the From header)
	Subject    string
	UnreadOnly bool
	Since      time.Time
}

// mailbox is the one IMAP connection, opened on first use, reused, and
// opened again if it drops.
type mailbox struct {
	cfg  Config
	src  *serverSource
	logf func(format string, a ...any)
	tls  *tls.Config // nil means the system's trusted roots

	mu      sync.Mutex
	c       *imapclient.Client
	login   string // the login name that worked
	folders []folder
}

type folder struct {
	Name  string
	Attrs []imap.MailboxAttr
}

func newMailbox(cfg Config, src *serverSource, logf func(string, ...any)) *mailbox {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &mailbox{cfg: cfg, src: src, logf: logf}
}

// close drops the connection.
func (m *mailbox) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop()
}

func (m *mailbox) drop() {
	if m.c != nil {
		_ = m.c.Close()
		m.c = nil
	}
}

// do runs fn on a live connection. If the connection turns out to be dead,
// it connects again and runs fn once more; fn must be safe to repeat.
func (m *mailbox) do(ctx context.Context, fn func(c *imapclient.Client) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if m.c != nil {
			select {
			case <-m.c.Closed():
				m.c = nil
			default:
			}
		}
		if m.c == nil {
			c, cerr := m.connect(ctx)
			if cerr != nil {
				return cerr
			}
			m.c = c
		}
		c := m.c
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		err = fn(c)
		stop()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			m.drop()
			return fmt.Errorf("the mail server did not answer in time: %w", ctx.Err())
		}
		if !connectionLost(err, c) {
			return err
		}
		m.logf("connection lost, reconnecting")
		m.drop()
	}
	return err
}

// connectionLost: the error means the connection is gone, not that the
// server refused the command.
func connectionLost(err error, c *imapclient.Client) bool {
	select {
	case <-c.Closed():
		return true
	default:
	}
	var ne net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne) || errors.Is(err, net.ErrClosed)
}

func (m *mailbox) wordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{CharsetReader: charset.Reader}
}

// connect opens and logs in.
func (m *mailbox) connect(ctx context.Context) (*imapclient.Client, error) {
	s, err := m.src.get(ctx)
	if err != nil {
		return nil, err
	}
	ep := s.IMAP
	opts := &imapclient.Options{WordDecoder: m.wordDecoder(), TLSConfig: m.tlsConfig(ep.Host)}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", ep.addr())
	if err != nil {
		return nil, &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second)) // the greeting and, below, the login
	var c *imapclient.Client
	switch ep.Security {
	case secTLS:
		tc := tls.Client(conn, opts.TLSConfig)
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, &connError{Kind: kindTLS, Host: ep.Host, Err: err}
		}
		c = imapclient.New(tc, opts)
	case secStartTLS:
		c, err = imapclient.NewStartTLS(conn, opts)
		if err != nil {
			_ = conn.Close()
			return nil, &connError{Kind: kindTLS, Host: ep.Host, Err: err}
		}
	default:
		c = imapclient.New(conn, opts)
	}
	if err := c.WaitGreeting(); err != nil {
		_ = c.Close()
		return nil, &connError{Kind: kindNetwork, Host: ep.Host, Err: err}
	}
	var lastErr error
	for _, user := range s.logins(m.cfg) {
		if lastErr = c.Login(user, m.cfg.Password).Wait(); lastErr == nil {
			m.login = user
			break
		}
		var ie *imap.Error
		if !errors.As(lastErr, &ie) {
			break // not a refusal; trying another name will not help
		}
	}
	if lastErr != nil {
		_ = c.Close()
		return nil, &connError{Kind: kindAuth, Host: ep.Host, Err: lastErr}
	}
	_ = conn.SetDeadline(time.Time{})
	m.logf("connected to %s", ep.Host)
	return c, nil
}

func (m *mailbox) tlsConfig(host string) *tls.Config {
	if m.tls != nil {
		c := m.tls.Clone()
		c.ServerName = host
		return c
	}
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

// ids look like INBOX:1700000000:42: the folder, its UIDVALIDITY (so an id
// from before the server renumbered the folder is refused, not wrong), and
// the message's UID.
func makeID(folder string, validity uint32, uid imap.UID) string {
	return folder + ":" + strconv.FormatUint(uint64(validity), 10) + ":" + strconv.FormatUint(uint64(uid), 10)
}

func parseID(id string) (folder string, validity uint32, uid imap.UID, err error) {
	id = strings.TrimSpace(id)
	parts := strings.Split(id, ":")
	if len(parts) < 3 {
		return "", 0, 0, fmt.Errorf("%q is not a message id; use an id from list_messages or check_mail", id)
	}
	u, e1 := strconv.ParseUint(parts[len(parts)-1], 10, 32)
	v, e2 := strconv.ParseUint(parts[len(parts)-2], 10, 32)
	f := strings.Join(parts[:len(parts)-2], ":")
	if e1 != nil || e2 != nil || f == "" || u == 0 {
		return "", 0, 0, fmt.Errorf("%q is not a message id; use an id from list_messages or check_mail", id)
	}
	return f, uint32(v), imap.UID(u), nil
}

// errStaleID: the folder was renumbered since the id was given out.
var errStaleID = errors.New("that message id is out of date (the mailbox was reorganised); list the messages again to get a fresh id")

func (m *mailbox) selectFolder(c *imapclient.Client, name string, readOnly bool) (*imap.SelectData, error) {
	sd, err := c.Select(name, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err != nil {
		var ie *imap.Error
		if errors.As(err, &ie) {
			return nil, fmt.Errorf("there is no folder called %q (%s)", name, ie.Text)
		}
		return nil, err
	}
	return sd, nil
}

// unread counts the unread messages in a folder.
func (m *mailbox) unread(ctx context.Context, name string) (n uint32, err error) {
	err = m.do(ctx, func(c *imapclient.Client) error {
		sd, e := c.Status(name, &imap.StatusOptions{NumUnseen: true}).Wait()
		if e != nil {
			return e
		}
		if sd.NumUnseen != nil {
			n = *sd.NumUnseen
		}
		return nil
	})
	return n, err
}

// criteria builds an IMAP search from a query.
func (q query) criteria() *imap.SearchCriteria {
	cr := &imap.SearchCriteria{}
	if q.UnreadOnly {
		cr.NotFlag = []imap.Flag{imap.FlagSeen}
	}
	if !q.Since.IsZero() {
		cr.Since = q.Since
	}
	if s := strings.TrimSpace(q.Subject); s != "" {
		cr.Header = append(cr.Header, imap.SearchCriteriaHeaderField{Key: "Subject", Value: s})
	}
	var from []imap.SearchCriteria
	for _, f := range q.From {
		if f = strings.TrimSpace(f); f != "" {
			from = append(from, imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: f}}})
		}
	}
	switch len(from) {
	case 0:
	case 1:
		cr.Header = append(cr.Header, from[0].Header...)
	default:
		// ((a OR b) OR c) ...
		acc := from[0]
		for _, f := range from[1:] {
			acc = imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{acc, f}}}
		}
		cr.Or = acc.Or
	}
	return cr
}

// search lists up to limit of the newest messages that match, newest first,
// and how many matched in all.
func (m *mailbox) search(ctx context.Context, folderName string, q query, limit int) (out []summary, total int, err error) {
	err = m.do(ctx, func(c *imapclient.Client) error {
		out, total = nil, 0
		sd, e := m.selectFolder(c, folderName, true)
		if e != nil {
			return e
		}
		res, e := c.UIDSearch(q.criteria(), nil).Wait()
		if e != nil {
			return e
		}
		uids := res.AllUIDs()
		total = len(uids)
		sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
		if len(uids) > limit {
			uids = uids[:limit]
		}
		if len(uids) == 0 {
			return nil
		}
		out, e = m.fetchSummaries(c, folderName, sd.UIDValidity, uids)
		return e
	})
	return out, total, err
}

// recent lists the newest n messages of a folder, newest first. It asks for
// the last n sequence numbers rather than searching, so a mailbox with
// 100,000 messages costs no more than one with 100.
func (m *mailbox) recent(ctx context.Context, folderName string, n int) (out []summary, err error) {
	err = m.do(ctx, func(c *imapclient.Client) error {
		out = nil
		sd, e := m.selectFolder(c, folderName, true)
		if e != nil {
			return e
		}
		if sd.NumMessages == 0 {
			return nil
		}
		start := uint32(1)
		if sd.NumMessages > uint32(n) {
			start = sd.NumMessages - uint32(n) + 1
		}
		set := imap.SeqSet{{Start: start, Stop: sd.NumMessages}}
		bufs, e := c.Fetch(set, &imap.FetchOptions{UID: true, Flags: true, Envelope: true}).Collect()
		if e != nil {
			return e
		}
		for _, b := range bufs {
			out = append(out, summarize(b, folderName, sd.UIDValidity))
		}
		sort.Slice(out, func(i, j int) bool { return out[i].UID > out[j].UID })
		return nil
	})
	return out, err
}

func (m *mailbox) fetchSummaries(c *imapclient.Client, folderName string, validity uint32, uids []imap.UID) ([]summary, error) {
	bufs, err := c.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{UID: true, Flags: true, Envelope: true}).Collect()
	if err != nil {
		return nil, err
	}
	var out []summary
	for _, b := range bufs {
		out = append(out, summarize(b, folderName, validity))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID > out[j].UID })
	return out, nil
}

func summarize(b *imapclient.FetchMessageBuffer, folderName string, validity uint32) summary {
	s := summary{ID: makeID(folderName, validity, b.UID), UID: b.UID, Folder: folderName, Validity: validity, Unread: true}
	for _, f := range b.Flags {
		if f == imap.FlagSeen {
			s.Unread = false
		}
	}
	if e := b.Envelope; e != nil {
		s.Subject, s.Date, s.MessageID = e.Subject, e.Date, strings.Trim(e.MessageID, "<>")
		if len(e.From) > 0 {
			s.From = toMail(e.From[0])
		}
		for _, a := range e.To {
			if x := toMail(a); x != nil {
				s.To = append(s.To, x)
			}
		}
		if s.Date.IsZero() {
			s.Date = b.InternalDate
		}
	}
	return s
}

func toMail(a imap.Address) *mail.Address {
	ad := a.Addr()
	if ad == "" {
		return nil
	}
	return &mail.Address{Name: a.Name, Address: ad}
}

// fetched is one whole message.
type fetched struct {
	summary
	Raw []byte
}

// fetch reads one message (at most maxFetchSize bytes of it) without
// changing its flags, and marks it read only when markSeen is true.
func (m *mailbox) fetch(ctx context.Context, id string, markSeen bool) (f fetched, err error) {
	folderName, validity, uid, err := parseID(id)
	if err != nil {
		return f, err
	}
	err = m.do(ctx, func(c *imapclient.Client) error {
		sd, e := m.selectFolder(c, folderName, !markSeen)
		if e != nil {
			return e
		}
		if sd.UIDValidity != validity {
			return errStaleID
		}
		sec := &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: maxFetchSize}}
		bufs, e := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, Flags: true, Envelope: true, BodySection: []*imap.FetchItemBodySection{sec}}).Collect()
		if e != nil {
			return e
		}
		if len(bufs) == 0 {
			return fmt.Errorf("that message is no longer in %s (it may have been moved or deleted); list the messages again", folderName)
		}
		f.summary = summarize(bufs[0], folderName, validity)
		if len(bufs[0].BodySection) > 0 {
			f.Raw = bufs[0].BodySection[0].Bytes
		}
		if markSeen && f.Unread {
			if e := c.Store(imap.UIDSetNum(uid), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close(); e != nil {
				return e
			}
			f.Unread = false
		}
		return nil
	})
	return f, err
}

// markAnswered sets the Answered flag after a reply went out. A failure is
// not worth telling the owner about.
func (m *mailbox) markAnswered(ctx context.Context, id string) {
	folderName, validity, uid, err := parseID(id)
	if err != nil {
		return
	}
	_ = m.do(ctx, func(c *imapclient.Client) error {
		sd, e := m.selectFolder(c, folderName, false)
		if e != nil || sd.UIDValidity != validity {
			return e
		}
		return c.Store(imap.UIDSetNum(uid), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagAnswered}}, nil).Close()
	})
}

// folderFor turns what the AI or the owner said ("sent", "spam", "Receipts")
// into a folder name the server has.
func (m *mailbox) folderFor(ctx context.Context, said string) (string, error) {
	said = strings.TrimSpace(said)
	if said == "" || strings.EqualFold(said, "inbox") {
		return "INBOX", nil
	}
	if err := m.loadFolders(ctx); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	role := map[string]struct {
		attr  imap.MailboxAttr
		names []string
	}{
		"sent":     {imap.MailboxAttrSent, []string{"Sent", "Sent Items", "Sent Mail", "Sent Messages", "INBOX.Sent"}},
		"drafts":   {imap.MailboxAttrDrafts, []string{"Drafts", "INBOX.Drafts"}},
		"trash":    {imap.MailboxAttrTrash, []string{"Trash", "Deleted Items", "Deleted Messages", "Bin", "INBOX.Trash"}},
		"spam":     {imap.MailboxAttrJunk, []string{"Spam", "Junk", "Junk Email", "Junk E-mail", "INBOX.Junk"}},
		"archive":  {imap.MailboxAttrArchive, []string{"Archive", "Archives", "INBOX.Archive"}},
		"all mail": {imap.MailboxAttrAll, []string{"All Mail"}},
	}
	alias := map[string]string{"sent mail": "sent", "sent items": "sent", "draft": "drafts", "bin": "trash", "deleted": "trash", "junk": "spam"}
	key := strings.ToLower(said)
	if a, ok := alias[key]; ok {
		key = a
	}
	if r, ok := role[key]; ok {
		for _, f := range m.folders {
			if slices.Contains(f.Attrs, r.attr) {
				return f.Name, nil
			}
		}
		for _, want := range r.names {
			for _, f := range m.folders {
				if strings.EqualFold(f.Name, want) {
					return f.Name, nil
				}
			}
		}
	}
	for _, f := range m.folders {
		if strings.EqualFold(f.Name, said) || strings.EqualFold(lastSegment(f.Name), said) {
			return f.Name, nil
		}
	}
	names := make([]string, 0, len(m.folders))
	for _, f := range m.folders {
		names = append(names, f.Name)
	}
	return "", fmt.Errorf("there is no folder called %q. The folders are: %s", said, strings.Join(names, ", "))
}

func lastSegment(name string) string {
	if i := strings.LastIndexAny(name, "/."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// sentFolder is the folder of sent mail, or "" when the server has none.
func (m *mailbox) sentFolder(ctx context.Context) string {
	name, err := m.folderFor(ctx, "sent")
	if err != nil {
		return ""
	}
	return name
}

func (m *mailbox) loadFolders(ctx context.Context) error {
	m.mu.Lock()
	have := m.folders != nil
	m.mu.Unlock()
	if have {
		return nil
	}
	var list []folder
	err := m.do(ctx, func(c *imapclient.Client) error {
		list = nil
		// Asking for the special-use flags needs LIST-EXTENDED; without it
		// servers that know the flags usually send them anyway.
		var opts *imap.ListOptions
		if caps := c.Caps(); caps.Has(imap.CapIMAP4rev2) || (caps.Has(imap.CapListExtended) && caps.Has(imap.CapSpecialUse)) {
			opts = &imap.ListOptions{ReturnSpecialUse: true}
		}
		data, e := c.List("", "*", opts).Collect()
		if e != nil {
			return e
		}
		for _, d := range data {
			noselect := false
			for _, a := range d.Attrs {
				if a == imap.MailboxAttrNoSelect {
					noselect = true
				}
			}
			if !noselect {
				list = append(list, folder{Name: d.Mailbox, Attrs: d.Attrs})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.folders = list
	m.mu.Unlock()
	return nil
}
