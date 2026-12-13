package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	// maxBody is the most read from one answer. A calendar feed with ten
	// years of history is a few megabytes.
	maxBody = 32 << 20
	// callTimeout is the most one tool call spends; the host gives 60 s.
	callTimeout = 45 * time.Second
	userAgent   = "Footman-calendar/" + version
)

// Kinds of failure, each with its own advice.
const (
	failNetwork  = "network"   // cannot find or reach the server
	failTLS      = "tls"       // the secure connection failed
	failAuth     = "auth"      // the server refused the user name or password
	failNotFound = "not-found" // no calendar at that address
	failServer   = "server"    // any other answer
	failFormat   = "format"    // the answer is not a calendar
	failTooBig   = "too-big"
)

// fetchError is a failure to get a calendar, worded for the owner (and the
// AI that relays it). It never contains the address, which may be secret.
type fetchError struct {
	Kind   string
	Host   string
	Status int
	Err    error
	// Feed is set for a calendar feed address, which has no password: a
	// refusal means the address itself no longer works.
	Feed bool
}

func (e *fetchError) Unwrap() error { return e.Err }

func (e *fetchError) Error() string {
	switch e.Kind {
	case failAuth:
		if e.Feed {
			return fmt.Sprintf("%s refused the calendar address (it may have been reset); the owner needs to copy the address again into the calendar plugin's settings", e.Host)
		}
		return fmt.Sprintf("%s did not accept the user name and password (the app password may have been removed); the owner needs to set up the calendar plugin again", e.Host)
	case failNotFound:
		return fmt.Sprintf("%s has no calendar at that address (it may have been reset or deleted)", e.Host)
	case failTLS:
		return fmt.Sprintf("could not make a secure connection to %s: %s", e.Host, tlsReason(e.Err))
	case failNetwork:
		return fmt.Sprintf("could not reach %s: %s", e.Host, networkReason(e.Err))
	case failFormat:
		return fmt.Sprintf("what %s sent is not a calendar: %v", e.Host, e.Err)
	case failTooBig:
		return fmt.Sprintf("the calendar from %s is too big to read (more than 32 MB)", e.Host)
	}
	if e.Status != 0 {
		return fmt.Sprintf("%s answered with an error (%d %s)", e.Host, e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("%s answered with an error", e.Host)
}

func networkReason(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return "that name does not exist"
	case errors.As(err, &dns):
		return "the name could not be looked up (is the internet connection working?)"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the server refused the connection"
	case errors.Is(err, context.DeadlineExceeded):
		return "it took too long to answer"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "it took too long to answer"
	}
	return "the connection failed"
}

func tlsReason(err error) string {
	var (
		unknown  x509.UnknownAuthorityError
		hostname x509.HostnameError
		invalid  x509.CertificateInvalidError
		verify   *tls.CertificateVerificationError
	)
	switch {
	case errors.As(err, &unknown):
		return "the server's certificate is not signed by anyone this computer trusts"
	case errors.As(err, &hostname):
		return "the server's certificate is for a different name"
	case errors.As(err, &invalid), errors.As(err, &verify):
		return "the server's certificate is not valid (expired, or not yet valid)"
	}
	return "the secure handshake failed"
}

// userError is any failure as one sentence for the AI to relay.
func userError(err error) string {
	var fe *fetchError
	if errors.As(err, &fe) {
		return fe.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "the calendar server did not answer in time"
	}
	return err.Error()
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// newHTTPClient is the client every fetch uses: encrypted only (plain
// http is allowed only to this machine), never downgraded by a redirect,
// and at most five redirects. Go itself drops the Authorization header on
// a redirect to another host.
func newHTTPClient(tlsCfg *tls.Config) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.Proxy = http.ProxyFromEnvironment
	return &http.Client{
		Transport: tr,
		Timeout:   callTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			plainLocal := req.URL.Scheme == "http" && isLoopback(req.URL.Hostname())
			if req.URL.Scheme != "https" && !plainLocal {
				return errors.New("the server redirected to an address that is not encrypted")
			}
			return nil
		},
	}
}

// classify turns a transport error into a fetchError.
func classify(host string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		// Not err itself: a *url.Error carries the whole address, which
		// may be the calendar's only secret.
		return context.Canceled
	}
	var (
		recErr  tls.RecordHeaderError
		certErr *tls.CertificateVerificationError
		unknown x509.UnknownAuthorityError
		hn      x509.HostnameError
		inv     x509.CertificateInvalidError
	)
	if errors.As(err, &recErr) || errors.As(err, &certErr) || errors.As(err, &unknown) || errors.As(err, &hn) || errors.As(err, &inv) {
		return &fetchError{Kind: failTLS, Host: host, Err: err}
	}
	return &fetchError{Kind: failNetwork, Host: host, Err: err}
}

// statusError is the fetchError for a non-success answer.
func statusError(host string, code int) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &fetchError{Kind: failAuth, Host: host, Status: code}
	case http.StatusNotFound, http.StatusGone:
		return &fetchError{Kind: failNotFound, Host: host, Status: code}
	}
	return &fetchError{Kind: failServer, Host: host, Status: code}
}

// readBody reads at most maxBody bytes.
func readBody(host string, r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil {
		return nil, classify(host, err)
	}
	if len(b) > maxBody {
		return nil, &fetchError{Kind: failTooBig, Host: host}
	}
	return b, nil
}

// hostOf is the host name shown in messages: the server, never the path
// (an ICS address carries its secret in the path).
func hostOf(u *url.URL) string { return u.Hostname() }
