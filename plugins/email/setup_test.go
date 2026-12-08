package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func setupCfg(r *rig) Config {
	c := r.cfg
	c.DisplayName = ""
	return c
}

func runSetupTest(t *testing.T, cfg Config, det *detector, tc *tls.Config) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runSetup(context.Background(), []Account{{Name: mainAccountName, Slug: mainAccountName, Config: cfg}}, det, tc, &out)
	return out.String(), err
}

func TestSetupSucceeds(t *testing.T) {
	r := newRig(t)
	seed(t, r)
	out, err := runSetupTest(t, setupCfg(r), &detector{}, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Mail servers (from your settings)", "reading:  127.0.0.1:", "OK (3 unread emails in the inbox)", "nothing will be sent", "All set"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, testPass) || strings.Contains(out, "FAILED") {
		t.Errorf("output:\n%s", out)
	}
	if n := len(r.smtp.sent()); n != 0 {
		t.Errorf("setup sent %d messages", n)
	}
}

func TestSetupReportsAMissingAddressOrPassword(t *testing.T) {
	out, err := runSetupTest(t, Config{}, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, "no email address is set") {
		t.Errorf("%v\n%s", err, out)
	}
	out, err = runSetupTest(t, Config{Address: "sam@gmail.com"}, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, "app password") {
		t.Errorf("%v\n%s", err, out)
	}
	out, _ = runSetupTest(t, Config{Address: "sam at gmail", Password: "x"}, &detector{}, nil)
	if !strings.Contains(out, "does not look like an email address") {
		t.Errorf("%s", out)
	}
}

func TestSetupWrongPassword(t *testing.T) {
	r := newRig(t)
	cfg := setupCfg(r)
	cfg.Password = "wrong"
	out, err := runSetupTest(t, cfg, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) {
		t.Fatalf("err = %v", err)
	}
	// Both the reading and the sending sign-in fail, each with advice.
	if n := strings.Count(out, "FAILED"); n != 2 {
		t.Errorf("%d failures reported:\n%s", n, out)
	}
	for _, want := range []string{"refused the sign-in for me@example.com", "app password", "not ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "wrong") && strings.Contains(out, "password: wrong") {
		t.Errorf("the password was printed:\n%s", out)
	}
}

func TestSetupSendingFailsButReadingWorks(t *testing.T) {
	r := newRig(t)
	cfg := setupCfg(r)
	cfg.SMTPPort = 1
	out, err := runSetupTest(t, cfg, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "OK (") || !strings.Contains(out, "Could not reach 127.0.0.1: the server refused the connection") {
		t.Errorf("%s", out)
	}
}

func TestSetupUnknownServers(t *testing.T) {
	out, err := runSetupTest(t, Config{Address: "sam@nowhere.example", Password: "x"}, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"could not work out the mail servers", "imap_host and smtp_host", "IMAP"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestSetupSpacedGoogleAppPassword(t *testing.T) {
	r := newRig(t)
	cfg := setupCfg(r)
	cfg.Password = "abcd efgh ijkl mnop"
	// The server does not know this password, but the spaces must be gone
	// before it is tried, which shows in the attempt not erroring on spaces.
	if got := normalizePassword(cfg.Password); got != "abcdefghijklmnop" {
		t.Errorf("%q", got)
	}
}

func TestAuthHelpIsSpecificToTheProvider(t *testing.T) {
	cfg := Config{Address: "sam@example.com"}
	for provider, want := range map[string]string{
		"Gmail":    "apppasswords",
		"Outlook":  "turning off password sign-in",
		"iCloud":   "App-Specific Passwords",
		"Yahoo":    "Generate app password",
		"Fastmail": "Integrations",
		"":         "set username",
	} {
		help := strings.Join(authHelp(provider, cfg), "\n")
		if !strings.Contains(help, want) {
			t.Errorf("%q: missing %q in:\n%s", provider, want, help)
		}
	}
	if !strings.Contains(strings.Join(authHelp("Gmail", cfg), "\n"), "2-Step Verification") {
		t.Error("Gmail help does not mention 2-Step Verification")
	}
}

// A server with a certificate nobody vouches for gives a plain explanation,
// and works once its certificate is trusted.
func TestSetupCertificateProblem(t *testing.T) {
	ts := httptest.NewTLSServer(nil)
	t.Cleanup(ts.Close)
	im := startIMAP(t, &tls.Config{Certificates: ts.TLS.Certificates})
	sm := startSMTP(t)
	cfg := Config{Address: testUser, Password: testPass, IMAPHost: "127.0.0.1", IMAPPort: im.Port, SMTPHost: "127.0.0.1", SMTPPort: sm.Port, InsecureLoopback: false}

	// The ports are not 993 or 143, so the plugin treats IMAP as encrypted
	// from the first byte, which is what this server does.
	out, err := runSetupTest(t, cfg, &detector{}, nil)
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, "secure connection to 127.0.0.1") || !strings.Contains(out, "not signed by anyone this computer trusts") {
		t.Errorf("%v\n%s", err, out)
	}

	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	cfg.SMTPPort = 0 // the SMTP side is not under test here
	out, _ = runSetupTest(t, cfg, &detector{}, &tls.Config{RootCAs: pool})
	if !strings.Contains(out, "2. Signing in to read your mail...\n   OK") {
		t.Errorf("a trusted certificate was refused:\n%s", out)
	}
}

func TestExplainNetworkErrors(t *testing.T) {
	var out bytes.Buffer
	explain(&out, &connError{Kind: kindNetwork, Host: "imap.example.invalid", Err: errors.New("x")}, Servers{}, Config{}, "reading")
	if !strings.Contains(out.String(), "Could not reach imap.example.invalid") || !strings.Contains(out.String(), "firewall") {
		t.Errorf("%s", out.String())
	}
	out.Reset()
	explain(&out, errors.New("something odd"), Servers{}, Config{}, "reading")
	if !strings.Contains(out.String(), "something odd") {
		t.Errorf("%s", out.String())
	}
}
