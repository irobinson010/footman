package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuiltinTable(t *testing.T) {
	for _, tc := range []struct {
		addr, imap, smtp, provider string
		imapPort, smtpPort         int
		smtpSec                    Security
		local                      bool
	}{
		{"a@gmail.com", "imap.gmail.com", "smtp.gmail.com", "Gmail", 993, 465, secTLS, false},
		{"a@GoogleMail.com", "imap.gmail.com", "smtp.gmail.com", "Gmail", 993, 465, secTLS, false},
		{"a@outlook.com", "outlook.office365.com", "smtp-mail.outlook.com", "Outlook", 993, 587, secStartTLS, false},
		{"a@hotmail.com", "outlook.office365.com", "smtp-mail.outlook.com", "Outlook", 993, 587, secStartTLS, false},
		{"a@live.com", "outlook.office365.com", "smtp-mail.outlook.com", "Outlook", 993, 587, secStartTLS, false},
		{"a@icloud.com", "imap.mail.me.com", "smtp.mail.me.com", "iCloud", 993, 587, secStartTLS, true},
		{"a@me.com", "imap.mail.me.com", "smtp.mail.me.com", "iCloud", 993, 587, secStartTLS, true},
		{"a@yahoo.com", "imap.mail.yahoo.com", "smtp.mail.yahoo.com", "Yahoo", 993, 465, secTLS, false},
		{"a@fastmail.com", "imap.fastmail.com", "smtp.fastmail.com", "Fastmail", 993, 465, secTLS, false},
	} {
		d := &detector{} // no network at all
		s, err := d.servers(context.Background(), Config{Address: tc.addr})
		if err != nil {
			t.Errorf("%s: %v", tc.addr, err)
			continue
		}
		if s.IMAP.Host != tc.imap || s.IMAP.Port != tc.imapPort || s.IMAP.Security != secTLS ||
			s.SMTP.Host != tc.smtp || s.SMTP.Port != tc.smtpPort || s.SMTP.Security != tc.smtpSec ||
			s.Provider != tc.provider || s.PreferLocalPart != tc.local {
			t.Errorf("%s: got %+v", tc.addr, s)
		}
	}
}

const ispdbXML = `<?xml version="1.0"?>
<clientConfig version="1.1">
  <emailProvider id="example.org">
    <incomingServer type="imap">
      <hostname>imap.%EMAILDOMAIN%</hostname><port>143</port><socketType>STARTTLS</socketType>
      <username>%EMAILLOCALPART%</username><authentication>password-cleartext</authentication>
    </incomingServer>
    <incomingServer type="imap">
      <hostname>secure.example.org</hostname><port>993</port><socketType>SSL</socketType>
      <username>%EMAILLOCALPART%</username><authentication>password-cleartext</authentication>
    </incomingServer>
    <incomingServer type="pop3">
      <hostname>pop.example.org</hostname><port>995</port><socketType>SSL</socketType>
    </incomingServer>
    <outgoingServer type="smtp">
      <hostname>smtp.example.org</hostname><port>25</port><socketType>plain</socketType>
      <username>%EMAILLOCALPART%</username><authentication>password-cleartext</authentication>
    </outgoingServer>
    <outgoingServer type="smtp">
      <hostname>smtp.example.org</hostname><port>587</port><socketType>STARTTLS</socketType>
      <username>%EMAILLOCALPART%</username><authentication>password-encrypted</authentication>
    </outgoingServer>
  </emailProvider>
</clientConfig>`

// ispdb serves config files for the detector under test.
func ispdb(t *testing.T, files map[string]string) *detector {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if body, ok := files[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return &detector{
		HTTP:     srv.Client(),
		ISPDBURL: srv.URL + "/v1.1/%s",
		DomainURLs: []string{
			srv.URL + "/own/%s/config-v1.1.xml?emailaddress=%a",
		},
	}
}

func TestISPDBParsing(t *testing.T) {
	d := ispdb(t, map[string]string{"/v1.1/example.org": ispdbXML})
	s, err := d.servers(context.Background(), Config{Address: "sam@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	// SSL beats STARTTLS, plain text is never chosen, POP is ignored, and the
	// %EMAILDOMAIN% in a host name is filled in.
	if s.IMAP != (Endpoint{"secure.example.org", 993, secTLS}) {
		t.Errorf("imap = %+v", s.IMAP)
	}
	if s.SMTP != (Endpoint{"smtp.example.org", 587, secStartTLS}) {
		t.Errorf("smtp = %+v", s.SMTP)
	}
	if !s.PreferLocalPart || !strings.Contains(s.Source, "Thunderbird") {
		t.Errorf("servers = %+v", s)
	}
	if got := s.logins(Config{Address: "sam@example.org"}); len(got) != 2 || got[0] != "sam" || got[1] != "sam@example.org" {
		t.Errorf("logins = %v", got)
	}
	if got := s.logins(Config{Address: "sam@example.org", Username: "samuel"}); len(got) != 1 || got[0] != "samuel" {
		t.Errorf("an explicit username must be the only one tried: %v", got)
	}
}

func TestISPDBSkipsOAuthOnlyServers(t *testing.T) {
	oauth := strings.ReplaceAll(ispdbXML, "password-cleartext", "OAuth2")
	oauth = strings.ReplaceAll(oauth, "password-encrypted", "OAuth2")
	d := ispdb(t, map[string]string{"/v1.1/example.org": oauth})
	if _, err := d.servers(context.Background(), Config{Address: "sam@example.org"}); !errors.Is(err, errUnknownServers) {
		t.Errorf("an OAuth-only provider was accepted: %v", err)
	}
}

func TestDetectFallsBackToTheDomainsOwnFile(t *testing.T) {
	d := ispdb(t, map[string]string{"/own/self.example.net/config-v1.1.xml": ispdbXML})
	s, err := d.servers(context.Background(), Config{Address: "sam@self.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Source, "self.example.net") {
		t.Errorf("source = %q", s.Source)
	}
}

func TestDetectFallsBackToMX(t *testing.T) {
	d := &detector{HTTP: http.DefaultClient, LookupMX: func(_ context.Context, domain string) ([]string, error) {
		if domain == "work.example.com" {
			return []string{"aspmx.l.google.com", "alt1.aspmx.l.google.com"}, nil
		}
		return []string{"mail.unknown.example"}, nil
	}}
	s, err := d.servers(context.Background(), Config{Address: "sam@work.example.com"})
	if err != nil || s.IMAP.Host != "imap.gmail.com" || s.Provider != "Gmail" {
		t.Errorf("Google-hosted domain: %+v, %v", s, err)
	}
	_, err = d.servers(context.Background(), Config{Address: "sam@other.example.com"})
	if !errors.Is(err, errUnknownServers) {
		t.Errorf("unknown domain: %v", err)
	}
}

func TestSettingsTheOwnerGaveWin(t *testing.T) {
	d := &detector{}
	s, err := d.servers(context.Background(), Config{Address: "sam@gmail.com", IMAPHost: "mail.example.com", SMTPHost: "mail.example.com", SMTPPort: 465})
	if err != nil {
		t.Fatal(err)
	}
	if s.IMAP != (Endpoint{"mail.example.com", 993, secTLS}) || s.SMTP != (Endpoint{"mail.example.com", 465, secTLS}) || s.Source != "your settings" {
		t.Errorf("%+v", s)
	}
	// Ports pick the protection: 143 and 587 upgrade, others are encrypted.
	s, _ = d.servers(context.Background(), Config{Address: "sam@gmail.com", IMAPHost: "m", IMAPPort: 143, SMTPHost: "m", SMTPPort: 587})
	if s.IMAP.Security != secStartTLS || s.SMTP.Security != secStartTLS {
		t.Errorf("%+v", s)
	}
	// One host set by hand on an address nothing knows: ask for the other.
	_, err = d.servers(context.Background(), Config{Address: "sam@nowhere.example", IMAPHost: "m.example"})
	if !errors.Is(err, errUnknownServers) || !strings.Contains(err.Error(), "smtp_host") {
		t.Errorf("%v", err)
	}
	// Only a port changed: the detected host stays.
	s, _ = d.servers(context.Background(), Config{Address: "sam@gmail.com", SMTPPort: 587})
	if s.SMTP != (Endpoint{"smtp.gmail.com", 587, secStartTLS}) {
		t.Errorf("%+v", s.SMTP)
	}
}

func TestPlaintextIsOnlyForThisMachine(t *testing.T) {
	d := &detector{}
	s, _ := d.servers(context.Background(), Config{Address: "a@example.com", IMAPHost: "127.0.0.1", IMAPPort: 1143, SMTPHost: "mail.example.com", InsecureLoopback: true})
	if s.IMAP.Security != secPlain {
		t.Errorf("loopback with the test switch: %+v", s.IMAP)
	}
	if s.SMTP.Security == secPlain {
		t.Errorf("a remote host must never be plain text: %+v", s.SMTP)
	}
	s, _ = d.servers(context.Background(), Config{Address: "a@example.com", IMAPHost: "127.0.0.1", IMAPPort: 1143, SMTPHost: "127.0.0.1"})
	if s.IMAP.Security == secPlain {
		t.Errorf("plain text without the switch: %+v", s.IMAP)
	}
}

func TestAutoconfigMustBeHTTPS(t *testing.T) {
	d := &detector{HTTP: http.DefaultClient}
	if _, err := d.fetchAutoconfig(context.Background(), "http://example.com/config.xml", Config{}); err == nil {
		t.Error("an http:// settings address was fetched")
	}
}

func TestConfigFromEnvironment(t *testing.T) {
	t.Setenv("FOOTMAN_CONFIG_ADDRESS", " sam@example.com ")
	t.Setenv("FOOTMAN_CONFIG_PASSWORD", "abcd efgh ijkl mnop")
	t.Setenv("FOOTMAN_CONFIG_IMAP_HOST", "imap.example.com")
	t.Setenv("FOOTMAN_CONFIG_IMAP_PORT", "143")
	t.Setenv("FOOTMAN_CONFIG_DISPLAY_NAME", "Sam Lee")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	build := registerFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	c, err := build()
	if err != nil || c.Address != "sam@example.com" || c.IMAPHost != "imap.example.com" || c.IMAPPort != 143 || c.DisplayName != "Sam Lee" {
		t.Errorf("%+v, %v", c, err)
	}
	if got := normalizePassword(c.Password); got != "abcdefghijklmnop" {
		t.Errorf("Google's spaces were not removed: %q", got)
	}
	if got := normalizePassword("correct horse battery"); got != "correct horse battery" {
		t.Errorf("a passphrase was changed: %q", got)
	}
	// Flags win over the environment, for development.
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	build = registerFlags(fs)
	_ = fs.Parse([]string{"--address", "kate@example.org", "--smtp-port", "465"})
	if c, _ = build(); c.Address != "kate@example.org" || c.SMTPPort != 465 {
		t.Errorf("%+v", c)
	}
	if configEnv("imap.host-x") != "FOOTMAN_CONFIG_IMAP_HOST_X" {
		t.Errorf("env name = %s", configEnv("imap.host-x"))
	}
	t.Setenv("FOOTMAN_CONFIG_SMTP_PORT", "banana")
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	build = registerFlags(fs)
	_ = fs.Parse(nil)
	if _, err := build(); err == nil || !strings.Contains(err.Error(), "port") {
		t.Errorf("a bad port gave %v", err)
	}
}

func TestConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		c    Config
		want string
	}{
		{Config{}, "no email address"},
		{Config{Address: "not an address", Password: "x"}, "does not look like an email address"},
		{Config{Address: "sam@example.com"}, "no password"},
		{Config{Address: "sam@example.com", Password: "x"}, ""},
	} {
		err := tc.c.check()
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v", tc.c, err)
		}
	}
}
