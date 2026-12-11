package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/plugins"
)

// "What's my public IP" and "what's my local IP" (ADR-0076): fast-path rules
// with no AI and no shell. The public address is one HTTPS GET to
// net.public_ip_url whose answer must be a bare IP address; the local one
// comes from the network interfaces. Saying "copy" or "clipboard" also puts
// the address on the clipboard.

// Defaults for NetConfig's zero values.
const (
	DefaultPublicIPURL = "https://ifconfig.me/ip"
	// PublicIPTimeout bounds the whole request.
	PublicIPTimeout = 5 * time.Second
	// maxIPAnswer is the most of the service's answer that is read.
	maxIPAnswer = 256
)

// NetConfig is the settings of the IP address commands (config net.*).
type NetConfig struct {
	// PublicIPURL is net.public_ip_url (default DefaultPublicIPURL).
	PublicIPURL string
	// Client makes the request. Nil means a client with PublicIPTimeout.
	Client *http.Client
	// LocalAddrs lists this computer's interface addresses. Nil means
	// net.InterfaceAddrs.
	LocalAddrs func() ([]net.Addr, error)
}

// SetNet changes the IP address settings while running.
func (p *Pipeline) SetNet(c NetConfig) {
	p.mu.Lock()
	p.cfg.Net = c
	p.mu.Unlock()
}

func (p *Pipeline) netCfg() NetConfig {
	p.mu.Lock()
	c := p.cfg.Net
	p.mu.Unlock()
	if c.PublicIPURL == "" {
		c.PublicIPURL = DefaultPublicIPURL
	}
	if c.Client == nil {
		c.Client = &http.Client{Timeout: PublicIPTimeout}
	}
	// Never follow a redirect: it could lead to plain http or another
	// host. A redirect is a non-200 answer, so a failure.
	client := *c.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.Client = &client
	if c.LocalAddrs == nil {
		c.LocalAddrs = net.InterfaceAddrs
	}
	return c
}

type ipKind int

const (
	ipPublic ipKind = iota + 1
	ipLocal
)

// ipPhrases are, per language, the leads that start an IP question, the
// words dropped from it, the nouns that name each kind of address, and the
// words that ask for a copy. A question is: leads, then (after the dropped
// words) exactly one noun.
var ipPhrases = map[string]struct {
	leads [][]string
	drop  []string
	nouns map[ipKind][][]string
	copy  []string
}{
	"en": {
		leads: [][]string{{"what", "is"}, {"whats"}, {"tell", "me"}, {"get", "me"}, {"get"}, {"give", "me"}, {"show", "me"},
			{"find", "out"}, {"find"}, {"check"}, {"look", "up"}, {"say"}, {"read", "out"}, {"copy"}, {"put"}},
		drop: []string{"please", "can", "you", "could", "would", "the", "my", "address", "addresses", "current", "this", "computers",
			"computer", "machines", "machine", "and", "it", "to", "in", "into", "on", "onto", "clipboard", "copy", "for", "me", "that",
			"paste", "put"},
		nouns: map[ipKind][][]string{
			ipPublic: {{"public", "ip"}, {"external", "ip"}, {"internet", "ip"}, {"wan", "ip"}, {"outside", "ip"}, {"ip"}},
			ipLocal:  {{"local", "ip"}, {"lan", "ip"}, {"internal", "ip"}, {"private", "ip"}, {"network", "ip"}},
		},
		copy: []string{"copy", "clipboard"},
	},
}

// parseIPQuestion recognizes "what's my public IP", "what is my local IP
// address", "get me my public IP and put it in my clipboard" and close
// variants, in any language that has phrases. copy is true when the owner
// asked for it on the clipboard.
func parseIPQuestion(text string) (kind ipKind, copy, ok bool) {
	for _, lang := range slices.Sorted(maps.Keys(ipPhrases)) {
		if kind, copy, ok = parseIPIn(lang, text); ok {
			return kind, copy, true
		}
	}
	return 0, false, false
}

func parseIPIn(lang, text string) (kind ipKind, copy, ok bool) {
	ph := ipPhrases[lang]
	w := dictation.NormWords(noApostrophes.Replace(text))
	// Speech-to-text writes "IP" as "I.P." or as two letters.
	for i, x := range w {
		if x == "i.p" || x == "i.p." {
			w[i] = "ip"
		}
	}
	for i := 0; i+1 < len(w); i++ {
		if w[i] == "i" && w[i+1] == "p" {
			w = slices.Replace(w, i, i+2, "ip")
		}
	}
	if !slices.Contains(w, "ip") {
		return 0, false, false
	}
	copy = slices.ContainsFunc(w, func(x string) bool { return slices.Contains(ph.copy, x) })
	saidMy := slices.Contains(w, "my")
	w = dropWords(w, "please", "can", "could", "would", "will", "you")
	for again := true; again; {
		again = false
		for _, lead := range ph.leads {
			if dictation.HasPrefixWords(w, lead) && len(w) > len(lead) {
				w, again = w[len(lead):], true
			}
		}
	}
	w = dropWords(w, ph.drop...)
	for _, k := range []ipKind{ipPublic, ipLocal} {
		for _, noun := range ph.nouns[k] {
			if !slices.Equal(w, noun) {
				continue
			}
			if len(noun) == 1 && !saidMy {
				// "what is IP" asks what an IP address is; "what's my IP"
				// asks for this one.
				return 0, false, false
			}
			return k, copy, true
		}
	}
	return 0, false, false
}

// IPRule answers "what's my public IP" and "what's my local IP" without the
// AI. It is Read; the variant that also copies the address is IPCopyRule.
func IPRule() FastRule { return ipRule("ip_address", plugins.Read, false) }

// IPCopyRule answers "what's my public IP and copy it": it puts the address
// on the clipboard too, so it is Act.
func IPCopyRule() FastRule { return ipRule("ip_address_copy", plugins.Act, true) }

func ipRule(name string, perm plugins.Permission, wantCopy bool) FastRule {
	return FastRule{Name: name, Permission: perm, Match: func(text string) (FastAction, bool) {
		kind, copy, ok := parseIPQuestion(text)
		if !ok || copy != wantCopy {
			return nil, false
		}
		return func(ctx context.Context, p *Pipeline) (string, error) { return p.answerIP(ctx, kind, copy) }, true
	}}
}

// answerIP finds the address and says it, copying it when asked.
func (p *Pipeline) answerIP(ctx context.Context, kind ipKind, copy bool) (string, error) {
	var (
		addrs []string
		what  = "public IP address"
	)
	switch kind {
	case ipPublic:
		ip, err := p.PublicIP(ctx)
		if err != nil {
			return fmt.Sprintf("I couldn't get your public IP address: %v.", err), nil
		}
		addrs = []string{ip}
	case ipLocal:
		what = "local IP address"
		list, err := p.LocalIPs()
		if err != nil {
			return fmt.Sprintf("I couldn't read your network addresses: %v.", err), nil
		}
		if len(list) == 0 {
			return "This computer has no local IP address right now. It may not be connected to a network.", nil
		}
		addrs = list
	}
	reply := fmt.Sprintf("Your %s is %s.", what, addrs[0])
	if len(addrs) > 1 {
		reply = fmt.Sprintf("Your %ses are %s and %s.", what, strings.Join(addrs[:len(addrs)-1], ", "), addrs[len(addrs)-1])
	}
	if !copy {
		return reply, nil
	}
	clip := p.d.Platform.Clipboard()
	if clip == nil {
		return reply + " I couldn't copy it: there is no clipboard I can use.", nil
	}
	if err := clip.WriteText(ctx, addrs[0]); err != nil {
		return reply + " I couldn't copy it to the clipboard.", fmt.Errorf("copy ip: %w", err)
	}
	if len(addrs) > 1 {
		return reply + " I've put the first one on your clipboard.", nil
	}
	return reply + " It's on your clipboard.", nil
}

// ErrNotAnIP is returned when the public IP service answers with something
// other than a bare IP address.
var ErrNotAnIP = errors.New("the service answered with something that isn't an IP address")

// PublicIP asks net.public_ip_url for this computer's public address: one
// GET, PublicIPTimeout at most, no redirects, and the answer must be a bare
// IPv4 or IPv6 address (surrounding white space aside).
func (p *Pipeline) PublicIP(ctx context.Context) (string, error) {
	c := p.netCfg()
	ctx, cancel := context.WithTimeout(ctx, PublicIPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.PublicIPURL, nil)
	if err != nil {
		return "", fmt.Errorf("net.public_ip_url is not a usable address")
	}
	req.Header.Set("Accept", "text/plain")
	resp, err := c.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("the service did not answer in time")
		}
		return "", errors.New("the service could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// The status code only: the server's own status text is not
		// spoken.
		return "", fmt.Errorf("the service answered with an error (code %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIPAnswer+1))
	if err != nil {
		return "", errors.New("the service's answer was cut off")
	}
	if len(body) > maxIPAnswer {
		return "", ErrNotAnIP
	}
	s := strings.TrimSpace(string(body))
	ip := net.ParseIP(s)
	if ip == nil || strings.ContainsAny(s, " \t\r\n%") {
		return "", ErrNotAnIP
	}
	return ip.String(), nil
}

// LocalIPs lists this computer's own addresses on its networks: IPv4 first,
// then global IPv6, leaving out loopback and link-local addresses.
func (p *Pipeline) LocalIPs() ([]string, error) {
	addrs, err := p.netCfg().LocalAddrs()
	if err != nil {
		return nil, err
	}
	var v4, v6 []string
	for _, a := range addrs {
		var ip net.IP
		switch t := a.(type) {
		case *net.IPNet:
			ip = t.IP
		case *net.IPAddr:
			ip = t.IP
		default:
			continue
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		if ip.To4() != nil {
			v4 = append(v4, ip.String())
		} else if ip.IsGlobalUnicast() {
			v6 = append(v6, ip.String())
		}
	}
	return append(v4, v6...), nil
}
