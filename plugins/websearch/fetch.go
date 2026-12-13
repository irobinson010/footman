package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	defaultPageChars = 3000
	maxPageChars     = 10000
	maxPageBytes     = 2 << 20 // what is read of a page, after decompression
	maxRedirects     = 5
	fetchTimeout     = 20 * time.Second
	dialTimeout      = 10 * time.Second
)

// errBlocked is a page address the plugin will not connect to.
var errBlocked = errors.New("blocked address")

// blockedPrefixes are address ranges that are not the public internet and
// that netip's own tests (loopback, private, link-local, multicast,
// unspecified) do not cover. The ones that embed an IPv4 address (NAT64,
// 6to4, Teredo) are blocked whole, because the address inside could be a
// private one.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // carrier-grade NAT, often a VPN
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, and the broadcast address
		"::/96",           // IPv4-compatible (deprecated)
		"64:ff9b::/96",    // NAT64
		"64:ff9b:1::/48",  // local NAT64
		"100::/64",        // discard
		"2001::/32",       // Teredo
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4
		"fec0::/10",       // site-local (deprecated)
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// publicAddr reports whether a is on the public internet: not this
// computer, the local network, a VPN's shared range or anything reserved.
// An IPv4 address written as IPv6 is judged as IPv4.
func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func parseIP(s string) netip.Addr {
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

// fetcher reads one public web page as text. It is the plugin's guard
// against being used to reach what only this computer can reach (SSRF):
//   - only http and https, with no user name or password in the address;
//   - every connection is checked at the moment it is made, after the name
//     has been looked up, so a name that resolves to 127.0.0.1 or
//     192.168.1.1, or changes its answer between two look-ups, is refused;
//   - redirects are followed at most maxRedirects times and each new address
//     goes through the same checks;
//   - no proxy, no cookies, a fixed time limit, and only text pages, read
//     up to maxPageBytes.
type fetcher struct {
	client *http.Client
	allow  func(netip.AddrPort) bool
}

// newFetcher builds a fetcher. allow decides which addresses it may connect
// to; nil means publicAddr. Only the tests pass their own.
func newFetcher(allow func(netip.AddrPort) bool) *fetcher {
	if allow == nil {
		allow = func(ap netip.AddrPort) bool { return publicAddr(ap.Addr()) }
	}
	d := &net.Dialer{
		Timeout: dialTimeout,
		// Control runs for every address the dialer tries, after DNS, just
		// before it connects. This is the check that matters.
		Control: func(network, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allow(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())) {
				return errBlocked
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                  nil, // a proxy would make the address check meaningless
		DialContext:            d.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    dialTimeout,
		ResponseHeaderTimeout:  fetchTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           4,
		IdleConnTimeout:        30 * time.Second,
	}
	f := &fetcher{allow: allow}
	f.client = &http.Client{
		Transport: tr,
		Timeout:   fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("the page redirected more than %d times", maxRedirects)
			}
			return f.checkURL(req.URL)
		},
	}
	return f
}

// checkURL refuses what is never fetched, before any connection: other
// schemes, a password in the address, and a host that is plainly this
// computer or a private address. Names are checked again, with the address
// they resolve to, when the connection is made.
func (f *fetcher) checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http and https pages can be read, not %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("addresses with a user name or password are not read")
	}
	if u.Hostname() == "" {
		return errors.New("the address has no host")
	}
	if ip := parseIP(u.Hostname()); ip.IsValid() {
		port := map[string]uint16{"http": 80, "https": 443}[u.Scheme]
		if p, err := strconv.ParseUint(u.Port(), 10, 16); err == nil {
			port = uint16(p)
		}
		if !f.allow(netip.AddrPortFrom(ip, port)) {
			return errBlocked
		}
	}
	if strings.EqualFold(u.Hostname(), "localhost") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".localhost") {
		return errBlocked
	}
	return nil
}

// Page is a fetched page as text.
type Page struct {
	URL       string // after redirects
	Domain    string
	Title     string
	Text      string
	Truncated bool // the page was longer than maxPageBytes
}

// fetch reads raw (an http or https address) and returns its text.
func (f *fetcher) fetch(ctx context.Context, raw string) (*Page, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("that is not a web address")
	}
	if err := f.checkURL(u); err != nil {
		return nil, explainFetch(err)
	}
	u.Fragment = ""
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("that is not a web address")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, explainFetch(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the page answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	ct := resp.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ct)
	if mt == "" {
		mt = "text/html" // most servers that leave it out send HTML
	}
	if mt != "text/html" && mt != "application/xhtml+xml" && mt != "text/plain" {
		return nil, fmt.Errorf("it is not a text page (it is %s), so it was not read", mt)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
	if err != nil {
		return nil, explainFetch(err)
	}
	p := &Page{URL: resp.Request.URL.String(), Domain: domainOf(resp.Request.URL)}
	if len(data) > maxPageBytes {
		data, p.Truncated = data[:maxPageBytes], true
	}
	r, err := charset.NewReader(strings.NewReader(string(data)), ct)
	if err != nil {
		r = strings.NewReader(string(data))
	}
	if mt == "text/plain" {
		b, _ := io.ReadAll(r)
		p.Text = plainText(string(b))
	} else {
		p.Title, p.Text = htmlText(r)
	}
	return p, nil
}

// explainFetch turns a fetch failure into words for the AI to pass on.
func explainFetch(err error) error {
	if errors.Is(err, errBlocked) {
		return errors.New("that address is on this computer or a private network, and pages there are never read")
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err // already in words: checkURL's refusals
	}
	if errors.As(err, &ue) && !errors.Is(err, context.DeadlineExceeded) && !ue.Timeout() {
		var dns *net.DNSError
		var op *net.OpError
		if !errors.As(err, &dns) && !errors.As(err, &op) && !strings.Contains(err.Error(), "certificate") {
			return errors.New(strings.TrimPrefix(ue.Err.Error(), "net/http: "))
		}
	}
	return errors.New("the page could not be read: " + netReason(err))
}

// skipTags are elements whose content is never page text.
var skipTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true, "math": true,
	"iframe": true, "object": true, "canvas": true, "select": true, "button": true,
	"nav": true, "footer": true, "head": true, "form": true,
}

// blockTags start a new line.
var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "tr": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "section": true, "article": true, "header": true, "main": true,
	"blockquote": true, "pre": true, "table": true, "ul": true, "ol": true, "dl": true, "dt": true,
	"dd": true, "hr": true, "aside": true, "figure": true, "figcaption": true, "td": true, "th": true,
}

// voidTags never have an end tag, so they cannot hide what follows them.
var voidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "link": true, "meta": true, "param": true, "source": true, "track": true, "wbr": true,
}

// hiddenStyleRe matches inline styles that keep an element off the screen.
var hiddenStyleRe = regexp.MustCompile(`(?i)display\s*:\s*none|visibility\s*:\s*hidden`)

// hiddenElement reports whether the tag at z is marked as not shown: a
// hidden attribute, aria-hidden="true" or an inline style that hides it.
// Text a reader never sees is where a page puts instructions meant only for
// an AI, so it is left out.
func hiddenElement(z *html.Tokenizer) bool {
	for {
		k, v, more := z.TagAttr()
		switch strings.ToLower(string(k)) {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(string(v)), "true") {
				return true
			}
		case "style":
			if hiddenStyleRe.Match(v) {
				return true
			}
		}
		if !more {
			return false
		}
	}
}

// htmlText returns a page's title and its readable text: one paragraph per
// line, no markup, no scripts, styles, menus or forms, and nothing marked
// hidden. Links keep their text, never their address.
func htmlText(r io.Reader) (title, text string) {
	z := html.NewTokenizer(r)
	var b strings.Builder
	skip := 0
	inTitle := false
	hideTag, hideDepth := "", 0 // the hidden element being skipped, and how deep in it
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return cleanText(title), plainText(b.String())
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			if tag == "title" {
				inTitle = true
			}
			if tt == html.StartTagToken && !voidTags[tag] {
				switch {
				case hideDepth > 0 && tag == hideTag:
					hideDepth++
				case hideDepth == 0 && hasAttr && hiddenElement(z):
					hideTag, hideDepth = tag, 1
				}
			}
			if skipTags[tag] && tt == html.StartTagToken {
				skip++
			}
			if blockTags[tag] {
				b.WriteByte('\n')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if tag == "title" {
				inTitle = false
			}
			if hideDepth > 0 && tag == hideTag {
				hideDepth--
			}
			if skipTags[tag] && skip > 0 {
				skip--
			}
			if blockTags[tag] {
				b.WriteByte('\n')
			}
		case html.TextToken:
			if inTitle && title == "" {
				title = string(z.Text())
			}
			if skip == 0 && hideDepth == 0 {
				b.Write(z.Text())
				b.WriteByte(' ')
			}
		}
	}
}

// plainText cleans every line (as cleanText does) and drops empty ones and
// lines repeated one after another.
func plainText(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = cleanText(line)
		if line == "" || (len(out) > 0 && out[len(out)-1] == line) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
