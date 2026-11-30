package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"syscall"
)

// Kinds of connection trouble, each with its own advice.
const (
	kindNetwork = "network" // cannot find or reach the server
	kindTLS     = "tls"     // the secure connection failed
	kindAuth    = "auth"    // the server said no to the login
)

// connError is a failure to open a connection or sign in. Its text is
// written for the owner (and the AI that relays it), without technical noise.
type connError struct {
	Kind string
	Host string
	Err  error
}

func (e *connError) Unwrap() error { return e.Err }

func (e *connError) Error() string {
	switch e.Kind {
	case kindAuth:
		return fmt.Sprintf("%s did not accept the email address and password. The password may have been changed or switched off; the owner needs to set up the email plugin again (for Gmail, with a new app password)", e.Host)
	case kindTLS:
		return fmt.Sprintf("could not make a secure connection to %s: %s", e.Host, tlsReason(e.Err))
	}
	return fmt.Sprintf("could not reach %s: %s", e.Host, networkReason(e.Err))
}

func networkReason(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return "that name does not exist"
	case errors.As(err, &dns):
		return "the name could not be looked up (is the internet connection working?)"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the server refused the connection (wrong port, or the service is off)"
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
	return "the server did not complete the secure handshake (wrong port?)"
}

// userError is any failure as one sentence for the AI to relay.
func userError(err error) string {
	var ce *connError
	if errors.As(err, &ce) {
		return ce.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "the mail server did not answer in time"
	}
	return err.Error()
}

// authFailed reports whether an SMTP or IMAP error is the server refusing
// the login (as opposed to a network problem).
func authFailed(err error) bool {
	var ce *connError
	return errors.As(err, &ce) && ce.Kind == kindAuth
}
