package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Security is how a connection is protected.
type Security string

const (
	secTLS      Security = "tls"      // encrypted from the first byte (IMAP 993, SMTP 465)
	secStartTLS Security = "starttls" // starts plain, then upgrades (IMAP 143, SMTP 587)
	secPlain    Security = "plain"    // never used except to this machine, in tests
)

// Endpoint is one server to connect to.
type Endpoint struct {
	Host     string
	Port     int
	Security Security
}

func (e Endpoint) addr() string { return net.JoinHostPort(e.Host, fmt.Sprint(e.Port)) }

// Servers is where to read and send, and how to log in.
type Servers struct {
	IMAP, SMTP Endpoint
	// PreferLocalPart: the login name is the part before the @ (iCloud).
	// The full address is tried second, and the other way round.
	PreferLocalPart bool
	// Provider names a known service ("Gmail"), for help text.
	Provider string
	// Source says where the settings came from, for the setup report.
	Source string
}

// builtin is the table of providers whose settings never change. It is
// checked first, so common addresses need no network lookup.
type builtin struct {
	name       string
	domains    []string
	imap, smtp Endpoint
	local      bool
}

var providers = []builtin{
	{name: "Gmail", domains: []string{"gmail.com", "googlemail.com"},
		imap: Endpoint{"imap.gmail.com", 993, secTLS}, smtp: Endpoint{"smtp.gmail.com", 465, secTLS}},
	{name: "Outlook", domains: []string{"outlook.com", "hotmail.com", "live.com", "msn.com", "outlook.com.au", "outlook.fr", "outlook.de", "outlook.es", "outlook.it",
		"hotmail.co.uk", "hotmail.fr", "hotmail.de", "hotmail.it", "hotmail.es", "hotmail.ca", "hotmail.com.au", "live.co.uk", "live.fr", "live.de", "live.ca", "live.com.au"},
		imap: Endpoint{"outlook.office365.com", 993, secTLS}, smtp: Endpoint{"smtp-mail.outlook.com", 587, secStartTLS}},
	{name: "iCloud", domains: []string{"icloud.com", "me.com", "mac.com"},
		imap: Endpoint{"imap.mail.me.com", 993, secTLS}, smtp: Endpoint{"smtp.mail.me.com", 587, secStartTLS}, local: true},
	{name: "Yahoo", domains: []string{"yahoo.com", "ymail.com", "rocketmail.com", "yahoo.co.uk", "yahoo.ca", "yahoo.com.au", "yahoo.fr", "yahoo.de", "yahoo.it", "yahoo.es", "yahoo.in"},
		imap: Endpoint{"imap.mail.yahoo.com", 993, secTLS}, smtp: Endpoint{"smtp.mail.yahoo.com", 465, secTLS}},
	{name: "AOL", domains: []string{"aol.com"},
		imap: Endpoint{"imap.aol.com", 993, secTLS}, smtp: Endpoint{"smtp.aol.com", 465, secTLS}},
	{name: "Fastmail", domains: []string{"fastmail.com", "fastmail.fm", "fastmail.net", "fastmail.org"},
		imap: Endpoint{"imap.fastmail.com", 993, secTLS}, smtp: Endpoint{"smtp.fastmail.com", 465, secTLS}},
	{name: "Zoho", domains: []string{"zoho.com", "zohomail.com"},
		imap: Endpoint{"imap.zoho.com", 993, secTLS}, smtp: Endpoint{"smtp.zoho.com", 465, secTLS}},
}

func provider(name string) (builtin, bool) {
	for _, p := range providers {
		if p.name == name {
			return p, true
		}
	}
	return builtin{}, false
}

func (b builtin) servers(source string) Servers {
	return Servers{IMAP: b.imap, SMTP: b.smtp, PreferLocalPart: b.local, Provider: b.name, Source: source}
}

// builtinFor looks the domain up in the table.
func builtinFor(domain string) (Servers, bool) {
	domain = strings.ToLower(domain)
	for _, p := range providers {
		for _, d := range p.domains {
			if d == domain {
				return p.servers("the built-in list"), true
			}
		}
	}
	return Servers{}, false
}

// mxProviders maps a mail exchanger's domain to a provider, so a custom
// domain hosted by Google or Microsoft works without a lookup list.
var mxProviders = []struct{ suffix, provider string }{
	{"google.com", "Gmail"}, {"googlemail.com", "Gmail"},
	{"protection.outlook.com", "Outlook"}, {"outlook.com", "Outlook"},
	{"messagingengine.com", "Fastmail"},
	{"icloud.com", "iCloud"}, {"yahoodns.net", "Yahoo"}, {"zoho.com", "Zoho"}, {"zoho.eu", "Zoho"},
}

// detector finds servers for an address. Its fields are replaceable so the
// tests never touch the network.
type detector struct {
	HTTP *http.Client
	// ISPDBURL is Mozilla's database, with %s for the domain.
	ISPDBURL string
	// DomainURLs are the domain's own autoconfig files, with %s for the
	// domain and %a for the address.
	DomainURLs []string
	LookupMX   func(ctx context.Context, domain string) ([]string, error)
}

func defaultDetector() *detector {
	return &detector{
		HTTP:     &http.Client{Timeout: 8 * time.Second},
		ISPDBURL: "https://autoconfig.thunderbird.net/v1.1/%s",
		DomainURLs: []string{
			"https://autoconfig.%s/mail/config-v1.1.xml?emailaddress=%a",
			"https://%s/.well-known/autoconfig/mail/config-v1.1.xml?emailaddress=%a",
		},
		LookupMX: func(ctx context.Context, domain string) ([]string, error) {
			mx, err := net.DefaultResolver.LookupMX(ctx, domain)
			var out []string
			for _, m := range mx {
				out = append(out, strings.TrimSuffix(strings.ToLower(m.Host), "."))
			}
			return out, err
		},
	}
}

// errUnknownServers is returned when nothing could find the settings. The
// text is what the owner is told.
var errUnknownServers = errors.New("could not work out the mail servers for this address automatically")

// servers decides where to connect. Hosts the owner set win; the rest come
// from the built-in table, Mozilla's database, the domain's own
// configuration and its MX records, in that order.
func (d *detector) servers(ctx context.Context, cfg Config) (Servers, error) {
	var s Servers
	if cfg.IMAPHost == "" || cfg.SMTPHost == "" {
		var err error
		if s, err = d.lookup(ctx, cfg); err != nil {
			switch {
			case cfg.IMAPHost != "":
				return Servers{}, fmt.Errorf("%w: set smtp_host (the outgoing server) as well", errUnknownServers)
			case cfg.SMTPHost != "":
				return Servers{}, fmt.Errorf("%w: set imap_host (the incoming server) as well", errUnknownServers)
			}
			return Servers{}, err
		}
	}
	if cfg.IMAPHost != "" {
		s.IMAP = withDefaults(Endpoint{Host: cfg.IMAPHost, Port: cfg.IMAPPort}, 993)
		s.Source = "your settings"
	} else if cfg.IMAPPort != 0 {
		s.IMAP = withDefaults(Endpoint{Host: s.IMAP.Host, Port: cfg.IMAPPort}, 993)
	}
	if cfg.SMTPHost != "" {
		s.SMTP = withDefaults(Endpoint{Host: cfg.SMTPHost, Port: cfg.SMTPPort}, 587)
		s.Source = "your settings"
	} else if cfg.SMTPPort != 0 {
		s.SMTP = withDefaults(Endpoint{Host: s.SMTP.Host, Port: cfg.SMTPPort}, 587)
	}
	s.IMAP = loopbackPlain(s.IMAP, cfg)
	s.SMTP = loopbackPlain(s.SMTP, cfg)
	return s, nil
}

// withDefaults fills in the port and the protection that usually goes with it.
func withDefaults(e Endpoint, defPort int) Endpoint {
	if e.Port == 0 {
		e.Port = defPort
	}
	switch e.Port {
	case 993, 465:
		e.Security = secTLS
	case 143, 587, 25, 2525:
		e.Security = secStartTLS
	default:
		e.Security = secTLS
	}
	return e
}

func loopbackPlain(e Endpoint, cfg Config) Endpoint {
	if cfg.InsecureLoopback && isLoopback(e.Host) {
		e.Security = secPlain
	}
	return e
}

func (d *detector) lookup(ctx context.Context, cfg Config) (Servers, error) {
	domain := cfg.domain()
	if s, ok := builtinFor(domain); ok {
		return s, nil
	}
	var urls []string
	if d.ISPDBURL != "" {
		urls = append(urls, fmt.Sprintf(d.ISPDBURL, url.PathEscape(domain)))
	}
	for _, t := range d.DomainURLs {
		urls = append(urls, strings.NewReplacer("%s", domain, "%a", url.QueryEscape(cfg.Address)).Replace(t))
	}
	for i, u := range urls {
		s, err := d.fetchAutoconfig(ctx, u, cfg)
		if err == nil {
			if i == 0 {
				s.Source = "Mozilla's Thunderbird settings list"
			} else {
				s.Source = "the settings published by " + domain
			}
			return s, nil
		}
		_ = err // not published here; try the next place
	}
	if d.LookupMX != nil {
		if hosts, _ := d.LookupMX(ctx, domain); len(hosts) > 0 {
			for _, h := range hosts {
				for _, m := range mxProviders {
					if h == m.suffix || strings.HasSuffix(h, "."+m.suffix) {
						if p, ok := provider(m.provider); ok {
							return p.servers("the mail provider that hosts " + domain), nil
						}
					}
				}
			}
		}
	}
	return Servers{}, fmt.Errorf("%w: nothing is published for %s", errUnknownServers, domain)
}

// clientConfig is the part of Mozilla's autoconfig XML that matters here.
type clientConfig struct {
	Provider struct {
		Incoming []acServer `xml:"incomingServer"`
		Outgoing []acServer `xml:"outgoingServer"`
	} `xml:"emailProvider"`
}

type acServer struct {
	Type     string   `xml:"type,attr"`
	Hostname string   `xml:"hostname"`
	Port     int      `xml:"port"`
	Socket   string   `xml:"socketType"`
	Username string   `xml:"username"`
	Auth     []string `xml:"authentication"`
}

func (d *detector) fetchAutoconfig(ctx context.Context, u string, cfg Config) (Servers, error) {
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://127.0.0.1") {
		return Servers{}, fmt.Errorf("refusing a non-HTTPS settings address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Servers{}, err
	}
	resp, err := d.HTTP.Do(req)
	if err != nil {
		return Servers{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Servers{}, fmt.Errorf("settings address answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return Servers{}, err
	}
	return parseAutoconfig(body, cfg)
}

// parseAutoconfig reads Mozilla's config-v1.1.xml and picks the best IMAP
// and SMTP server that use a password (not only OAuth).
func parseAutoconfig(data []byte, cfg Config) (Servers, error) {
	var cc clientConfig
	if err := xml.Unmarshal(data, &cc); err != nil {
		return Servers{}, fmt.Errorf("settings file not understood: %w", err)
	}
	imap, ok1 := pickServer(cc.Provider.Incoming, "imap", cfg)
	smtp, ok2 := pickServer(cc.Provider.Outgoing, "smtp", cfg)
	if !ok1 || !ok2 {
		return Servers{}, errors.New("the settings file has no usable IMAP and SMTP server")
	}
	s := Servers{IMAP: imap.ep, SMTP: smtp.ep}
	// A login name that is only the part before the @ is worth trying first.
	s.PreferLocalPart = imap.local && smtp.local
	return s, nil
}

type picked struct {
	ep    Endpoint
	local bool
}

func pickServer(list []acServer, kind string, cfg Config) (picked, bool) {
	best, bestScore := picked{}, 0
	for _, s := range list {
		if !strings.EqualFold(s.Type, kind) {
			continue
		}
		host := strings.NewReplacer("%EMAILDOMAIN%", cfg.domain(), "%EMAILADDRESS%", cfg.Address, "%EMAILLOCALPART%", cfg.localPart()).Replace(strings.TrimSpace(s.Hostname))
		if host == "" || s.Port < 1 || s.Port > 65535 || strings.ContainsAny(host, " /@") {
			continue
		}
		var sec Security
		switch strings.ToUpper(strings.TrimSpace(s.Socket)) {
		case "SSL":
			sec = secTLS
		case "STARTTLS":
			sec = secStartTLS
		default:
			continue // never plain text
		}
		if !passwordLogin(s.Auth) {
			continue
		}
		score := 1
		if sec == secTLS {
			score = 2
		}
		if score > bestScore {
			best = picked{ep: Endpoint{Host: host, Port: s.Port, Security: sec}, local: strings.TrimSpace(s.Username) == "%EMAILLOCALPART%"}
			bestScore = score
		}
	}
	return best, bestScore > 0
}

// passwordLogin reports whether a server accepts a plain password. A server
// that lists no method is assumed to.
func passwordLogin(auths []string) bool {
	if len(auths) == 0 {
		return true
	}
	for _, a := range auths {
		switch strings.ToLower(strings.TrimSpace(a)) {
		case "password-cleartext", "plain", "password-encrypted", "secure", "":
			return true
		}
	}
	return false
}

// logins are the login names to try, in order.
func (s Servers) logins(cfg Config) []string {
	if cfg.Username != "" {
		return []string{cfg.Username}
	}
	a, l := cfg.Address, cfg.localPart()
	if s.PreferLocalPart && a != l {
		return []string{l, a}
	}
	if a == l {
		return []string{a}
	}
	return []string{a, l}
}
