// Package llmnet is the HTTP plumbing shared by the providers that talk to
// a model server over plain HTTP (ADR-0082): the ai.mode guard that keeps
// offline and local-first requests on this computer and the local network,
// retries that are safe for a POST, the API key cache, and errors that never
// carry the key.
package llmnet

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Modes of ai.mode.
const (
	// ModeCloud lets requests go anywhere.
	ModeCloud = "cloud"
	// ModeLocalFirst keeps requests local; asking the cloud on purpose is a
	// later step (design §18), so for now it is as strict as offline.
	ModeLocalFirst = "local-first"
	// ModeOffline keeps requests on this computer and the local network.
	ModeOffline = "offline"
)

// LocalOnly says whether mode keeps AI requests on this computer and the
// local network. An unknown mode is treated as the strictest.
func LocalOnly(mode string) bool {
	return mode != ModeCloud && mode != ""
}

// IsLocalAddr says whether a is on this computer or the local network:
// loopback, the unspecified address (which reaches this computer), RFC 1918
// and unique-local IPv6 private ranges, and link-local. Carrier-grade NAT
// (100.64.0.0/10, used by VPNs) is not local: such a peer may be anywhere.
func IsLocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() || a.IsLinkLocalUnicast()
}

// HostIsLocal says, without a DNS lookup, whether host (a URL host, with or
// without a port) is certainly this computer or the local network:
// "localhost", a name under ".localhost", or a literal local address. A name
// that needs a lookup is not certain, so it is false.
func HostIsLocal(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && IsLocalAddr(a)
}

// URLIsLocal is HostIsLocal for a base URL; a URL that does not parse is not
// local.
func URLIsLocal(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && HostIsLocal(u.Host)
}

// NotLocalError is the refusal of a connection to an address that is not
// local while ai.mode keeps requests local.
type NotLocalError struct {
	// Mode is the ai.mode in force.
	Mode string
	// Addr is the address the connection would have reached.
	Addr string
}

func (e *NotLocalError) Error() string {
	return fmt.Sprintf("ai.mode is %s, and %s is not on this computer or the local network (set ai.mode = \"cloud\" to allow it)", e.Mode, e.Addr)
}

// localOnlyControl refuses, at connect time, an address that is not local.
// It runs after the name lookup and before anything is sent, so a name that
// resolves to a public address, or answers differently the second time, is
// refused too.
func localOnlyControl(mode string) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !IsLocalAddr(ap.Addr()) {
			return &NotLocalError{Mode: mode, Addr: address}
		}
		return nil
	}
}

const (
	dialTimeout     = 10 * time.Second
	tlsTimeout      = 10 * time.Second
	idleConnTimeout = 90 * time.Second
)

// Client sends a provider's requests through an HTTP client chosen per
// request by ai.mode: in cloud mode one with the proxy from the environment;
// in a local-only mode one whose dialer refuses any address that is not
// local, and which uses no proxy (a proxy would make the check see the proxy,
// not the server). Each mode keeps its own connections, so one made in cloud
// mode is never reused after a switch to offline. It is safe for concurrent
// use.
type Client struct {
	mode func() string

	mu      sync.Mutex
	clients map[string]*http.Client
}

// NewClient builds a Client. mode returns the current ai.mode; nil means
// cloud.
func NewClient(mode func() string) *Client {
	return &Client{mode: mode, clients: map[string]*http.Client{}}
}

// Mode is the current ai.mode.
func (c *Client) Mode() string {
	if c.mode == nil {
		return ModeCloud
	}
	return c.mode()
}

// client is the HTTP client for mode, built on first use.
func (c *Client) client(mode string) *http.Client {
	if !LocalOnly(mode) {
		mode = ModeCloud
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if hc := c.clients[mode]; hc != nil {
		return hc
	}
	var hc *http.Client
	if mode == ModeCloud {
		hc = &http.Client{Transport: transport(http.ProxyFromEnvironment, nil), CheckRedirect: noRedirects}
	} else {
		hc = &http.Client{Transport: transport(nil, localOnlyControl(mode)), CheckRedirect: noRedirects}
	}
	c.clients[mode] = hc
	return hc
}

// noRedirects makes a redirect an error reply instead of following it. The
// model APIs do not redirect; following one would send the request body (and
// for the same host, even from https to http, the key) somewhere the owner
// did not configure.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func transport(proxy func(*http.Request) (*url.URL, error), control func(string, string, syscall.RawConn) error) *http.Transport {
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second, Control: control}
	return &http.Transport{
		Proxy:                 proxy,
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		IdleConnTimeout:       idleConnTimeout,
		TLSHandshakeTimeout:   tlsTimeout,
		ExpectContinueTimeout: time.Second,
	}
}

// Do sends req through the client for the current mode. A refusal by the
// mode guard is returned as a *NotLocalError.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.client(c.Mode()).Do(req)
	if err != nil {
		var nl *NotLocalError
		if errors.As(err, &nl) {
			// Name the host as configured, not only the address it
			// resolved to.
			if host := req.URL.Hostname(); host != "" && !strings.HasPrefix(nl.Addr, host) {
				nl = &NotLocalError{Mode: nl.Mode, Addr: host + " (" + nl.Addr + ")"}
			}
			return nil, nl
		}
	}
	return resp, err
}

// StatusError is a reply with an error status. Its message comes from the
// server's error body, cut short, with the API key removed; for 401 and 403
// the body is not used at all, since a server may echo part of the key.
type StatusError struct {
	// Status is the HTTP status code.
	Status int
	// Message is the server's explanation, possibly empty.
	Message string
}

func (e *StatusError) Error() string {
	if e.Status >= 300 && e.Status < 400 {
		return fmt.Sprintf("HTTP %d: the server redirects elsewhere, which is not followed (set the provider's url to the final address)", e.Status)
	}
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// Auth says whether the server refused the credentials.
func (e *StatusError) Auth() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

// maxErrorBody is how much of an error reply is read.
const maxErrorBody = 64 << 10

// maxErrorMessage caps the message kept from an error reply.
const maxErrorMessage = 300

// ReadError turns an error reply into a StatusError and closes its body.
// message extracts the explanation from the body (nil uses the body as
// text). key, if not empty, is removed from the message.
func ReadError(resp *http.Response, key string, message func([]byte) string) *StatusError {
	defer func() { _ = resp.Body.Close() }()
	e := &StatusError{Status: resp.StatusCode}
	if e.Auth() || (e.Status >= 300 && e.Status < 400) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return e
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	msg := ""
	if message != nil {
		msg = message(b)
	}
	if msg == "" {
		msg = string(b)
	}
	e.Message = Clean(msg, key)
	return e
}

// Clean makes a server's message safe to show and log: one line, control
// and invisible formatting characters removed, the key (if any) replaced,
// cut to a few hundred characters.
func Clean(msg, key string) string {
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "[key]")
	}
	var b strings.Builder
	space := false
	for _, r := range msg {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == ' ':
			space = true
			continue
		case r < 0x20 || r == 0x7f || isFormat(r):
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) > maxErrorMessage {
		cut := maxErrorMessage
		for cut > 0 && !isRuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + "…"
	}
	return out
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// isFormat reports the invisible formatting characters (zero-width and
// bidirectional controls) that can hide or reverse text.
func isFormat(r rune) bool {
	switch {
	case r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x2069, r == 0xfeff, r == 0xad:
		return true
	}
	return false
}

// Retry policy: a request is sent again only when the server said it did
// not take it (429, 502, 503, 504) or no connection was made, never after any
// of the reply was read, so a reply is never generated (and billed) twice.
const (
	// MaxRetries is how often a request is sent again.
	MaxRetries = 2
	// maxRetryWait caps the wait before a retry, whatever Retry-After says.
	maxRetryWait  = 4 * time.Second
	baseRetryWait = 400 * time.Millisecond
)

// Retryable says whether a reply with status may be sent again.
func Retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// dialFailed says whether err is a failure to connect, before anything was
// sent. A refused connection is not retried: the server is not running, and
// waiting will not start it.
func dialFailed(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	return !errors.Is(err, syscall.ECONNREFUSED)
}

// Send sends the request made by build, once and then again (up to
// MaxRetries more times) while the reply says the server did not take it.
// build is called for each attempt, as a body can be read only once. It
// returns a 2xx reply, or the error reply as a *StatusError read with
// message and key (see ReadError), or the transport error.
func (c *Client) Send(ctx context.Context, build func(context.Context) (*http.Request, error), key string, message func([]byte) string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := build(ctx)
		if err != nil {
			return nil, err
		}
		resp, err := c.Do(req)
		if err != nil {
			var nl *NotLocalError
			if errors.As(err, &nl) || ctx.Err() != nil || attempt >= MaxRetries || !dialFailed(err) {
				return nil, err
			}
			if werr := wait(ctx, backoff(attempt, "")); werr != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		if attempt < MaxRetries && Retryable(resp.StatusCode) {
			after := resp.Header.Get("Retry-After")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
			_ = resp.Body.Close()
			if werr := wait(ctx, backoff(attempt, after)); werr != nil {
				return nil, werr
			}
			continue
		}
		return nil, ReadError(resp, key, message)
	}
}

func backoff(attempt int, retryAfter string) time.Duration {
	d := baseRetryWait * time.Duration(math.Pow(2, float64(attempt)))
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s >= 0 {
		d = time.Duration(s) * time.Second
	}
	return min(d, maxRetryWait)
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// keyTTL is how long a resolved API key is kept in memory; resolving it is a
// keyring round trip, too slow before every spoken request.
const keyTTL = 5 * time.Minute

// Key resolves an API key through Resolve and keeps it for a few minutes. A
// failure is never kept, so a key stored later is found. The zero Key (no
// Resolve) has no key. It is safe for concurrent use.
type Key struct {
	// Resolve returns the key, normally from the keychain; nil means the
	// server needs none.
	Resolve func(ctx context.Context) (string, error)

	mu  sync.Mutex
	key string
	at  time.Time
}

// Get returns the key, or "" when there is no Resolve.
func (k *Key) Get(ctx context.Context) (string, error) {
	if k.Resolve == nil {
		return "", nil
	}
	k.mu.Lock()
	if k.key != "" && time.Since(k.at) < keyTTL {
		key := k.key
		k.mu.Unlock()
		return key, nil
	}
	k.mu.Unlock()
	key, err := k.Resolve(ctx)
	if err != nil {
		return "", err
	}
	key = strings.TrimSpace(key)
	k.mu.Lock()
	k.key, k.at = key, time.Now()
	k.mu.Unlock()
	return key, nil
}

// Drop forgets the kept key, after the server refused it.
func (k *Key) Drop() {
	k.mu.Lock()
	k.key, k.at = "", time.Time{}
	k.mu.Unlock()
}

// MaxLine caps one line of a streamed reply (an SSE data line or an NDJSON
// object), so a broken server cannot make the reader hold unbounded memory.
const MaxLine = 1 << 20

// ErrLineTooLong is returned by Lines.Next for a line over MaxLine.
var ErrLineTooLong = errors.New("streamed line too long")

// Lines reads a streamed body line by line, without the line ending.
type Lines struct {
	r   *bufio.Reader
	buf []byte
}

// NewLines reads lines from r.
func NewLines(r io.Reader) *Lines {
	return &Lines{r: bufio.NewReaderSize(r, 32<<10)}
}

// Next returns the next line. It returns io.EOF at the end; a last line
// without a line ending is returned first.
func (l *Lines) Next() ([]byte, error) {
	l.buf = l.buf[:0]
	for {
		part, err := l.r.ReadSlice('\n')
		l.buf = append(l.buf, part...)
		if len(l.buf) > MaxLine {
			return nil, ErrLineTooLong
		}
		switch {
		case err == nil:
			return bytes.TrimRight(l.buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(l.buf) > 0:
			return bytes.TrimRight(l.buf, "\r\n"), nil
		default:
			return nil, err
		}
	}
}

// Reasoning modes (config ai.providers.<name>.reasoning) say how a reply's
// inline reasoning is found.
const (
	// ReasoningAuto strips reasoning that starts the reply with <think>.
	// Text before any tag is spoken at once, so a reply whose opening
	// <think> came from the chat template is not caught.
	ReasoningAuto = "auto"
	// ReasoningStrip is for models whose chat template supplies the
	// opening <think>: everything up to the first </think> is reasoning.
	// Nothing is spoken until it arrives, and a reply that never closes
	// it is all reasoning.
	ReasoningStrip = "strip"
	// ReasoningNone passes the reply through as it is.
	ReasoningNone = "none"
)

// ThinkFilter removes the reasoning that some local models (DeepSeek-R1,
// Qwen3 and the like, served without a reasoning parser) write at the start
// of their reply between <think> and </think>, so it is never spoken. Feed
// it the text as it streams and Flush it at the end. The zero value is ready
// and works as ReasoningAuto; NewThinkFilter makes one for another mode.
type ThinkFilter struct {
	buf     string
	inThink bool
	passing bool // visible text has started; the rest is passed through
}

// NewThinkFilter returns a filter for a reasoning mode (ReasoningAuto,
// ReasoningStrip or ReasoningNone). Empty or unknown means ReasoningAuto.
func NewThinkFilter(mode string) ThinkFilter {
	switch mode {
	case ReasoningStrip:
		return ThinkFilter{inThink: true}
	case ReasoningNone:
		return ThinkFilter{passing: true}
	}
	return ThinkFilter{}
}

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// Feed takes the next piece of text and returns what may be shown.
func (f *ThinkFilter) Feed(text string) string {
	if f.passing {
		return text
	}
	f.buf += text
	for {
		if f.inThink {
			i := strings.Index(f.buf, thinkClose)
			if i < 0 {
				// Keep only what could be the start of the closing tag.
				if n := len(thinkClose) - 1; len(f.buf) > n {
					f.buf = f.buf[len(f.buf)-n:]
				}
				return ""
			}
			f.buf, f.inThink = f.buf[i+len(thinkClose):], false
			continue
		}
		f.buf = strings.TrimLeft(f.buf, " \t\r\n")
		switch {
		case f.buf == "":
			return ""
		case strings.HasPrefix(f.buf, thinkOpen):
			f.buf, f.inThink = f.buf[len(thinkOpen):], true
		case strings.HasPrefix(thinkOpen, f.buf):
			return "" // perhaps the start of the tag: wait for more
		default:
			out := f.buf
			f.buf, f.passing = "", true
			return out
		}
	}
}

// Flush returns what is held back at the end of the reply: text that only
// looked like the start of a tag. Unfinished reasoning is dropped.
func (f *ThinkFilter) Flush() string {
	if f.inThink || f.passing {
		f.buf = ""
		return ""
	}
	out := f.buf
	f.buf = ""
	return out
}
