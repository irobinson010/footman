package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultCount   = 5
	maxCount       = 10
	maxQueryChars  = 400
	maxTitleChars  = 160
	maxSnipChars   = 400
	maxURLChars    = 2000
	maxSearchBytes = 2 << 20 // a search answer is a few tens of KB
	searchTimeout  = 15 * time.Second
	userAgent      = "Footman-websearch/" + version + " (+https://github.com/irobinson010/footman)"
)

// Result is one search result, cleaned: plain text, cut to length, with the
// site it came from.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Domain  string `json:"domain"`
	Snippet string `json:"snippet,omitempty"`
	Age     string `json:"age,omitempty"`
}

// searcher runs one search. count is already between 1 and maxCount.
type searcher interface {
	Name() string // for the owner: "SearXNG", "Brave Search"
	Search(ctx context.Context, query string, count int) ([]Result, error)
}

// newSearcher builds the searcher the settings ask for.
func newSearcher(c Config, client *http.Client) (searcher, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	b, _ := c.backend()
	safe, _ := c.safeSearch()
	if b == backendBrave {
		u, _ := c.braveURL()
		return &brave{endpoint: u, key: c.BraveKey, safe: safe, client: client}, nil
	}
	base, _ := searxngBase(c.SearXNGURL)
	return &searxng{base: base, safe: safe, client: client}, nil
}

// searchClient is the HTTP client for the search service. It goes straight
// to the service (no proxy from the environment), gives up after
// searchTimeout, and follows a redirect only on the same host: Go copies
// headers such as X-Subscription-Token to a redirect's new host, so a
// redirect elsewhere would hand the Brave key to it.
func searchClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.ResponseHeaderTimeout = searchTimeout
	return &http.Client{Transport: tr, Timeout: searchTimeout, CheckRedirect: sameHostRedirect}
}

// sameHostRedirect allows at most three redirects, all to the host first asked.
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 3 {
		return errors.New("the search service redirected too many times")
	}
	if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
		return http.ErrUseLastResponse // answered as an error status, never followed
	}
	return nil
}

// ---- SearXNG ----

// searxng searches through the owner's own SearXNG server, with its JSON
// output (search.formats in its settings.yml must list json).
type searxng struct {
	base   *url.URL
	safe   string
	client *http.Client
}

func (s *searxng) Name() string { return "SearXNG" }

func (s *searxng) Search(ctx context.Context, query string, count int) ([]Result, error) {
	u := *s.base
	u.Path += "/search"
	q := url.Values{"q": {query}, "format": {"json"}, "safesearch": {map[string]string{"off": "0", "moderate": "1", "strict": "2"}[s.safe]}}
	u.RawQuery = q.Encode()
	var body struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"publishedDate"`
		} `json:"results"`
	}
	if err := getJSON(ctx, s.client, &u, nil, "SearXNG", &body); err != nil {
		return nil, err
	}
	var out []Result
	for _, r := range body.Results {
		out = appendResult(out, r.Title, r.URL, r.Content, shortDate(r.PublishedDate))
		if len(out) == count {
			break
		}
	}
	return out, nil
}

// ---- Brave Search API ----

// brave searches through the Brave Search API with the owner's key.
type brave struct {
	endpoint *url.URL
	key      string
	safe     string
	client   *http.Client
}

func (b *brave) Name() string { return "Brave Search" }

func (b *brave) Search(ctx context.Context, query string, count int) ([]Result, error) {
	u := *b.endpoint
	u.RawQuery = url.Values{"q": {query}, "count": {strconv.Itoa(count)}, "safesearch": {b.safe}, "text_decorations": {"false"}}.Encode()
	var body struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	hdr := http.Header{"X-Subscription-Token": {b.key}}
	if err := getJSON(ctx, b.client, &u, hdr, "Brave Search", &body); err != nil {
		return nil, err
	}
	var out []Result
	for _, r := range body.Web.Results {
		out = appendResult(out, r.Title, r.URL, r.Description, r.Age)
		if len(out) == count {
			break
		}
	}
	return out, nil
}

// ---- shared ----

// serviceError is a search service's refusal or failure, with what to tell
// the owner.
type serviceError struct {
	Service string
	Status  int    // the HTTP status, or 0 when the service was not reached
	Msg     string // for the owner
	Err     error
}

func (e *serviceError) Error() string { return e.Msg }
func (e *serviceError) Unwrap() error { return e.Err }

// getJSON fetches u and decodes its JSON into v, turning every failure into a
// serviceError that says what went wrong in plain words.
func getJSON(ctx context.Context, client *http.Client, u *url.URL, hdr http.Header, service string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return &serviceError{Service: service, Msg: "the search address is not usable", Err: err}
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return &serviceError{Service: service, Msg: fmt.Sprintf("could not reach %s at %s: %s", service, u.Host, netReason(err)), Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return &serviceError{Service: service, Status: resp.StatusCode, Msg: statusReason(service, resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchBytes+1))
	if err != nil {
		return &serviceError{Service: service, Msg: fmt.Sprintf("%s stopped answering part way: %s", service, netReason(err)), Err: err}
	}
	if len(data) > maxSearchBytes {
		return &serviceError{Service: service, Msg: service + " sent an answer far bigger than a search result"}
	}
	if err := json.Unmarshal(data, v); err != nil {
		msg := service + " did not answer with search results"
		if service == "SearXNG" {
			msg = "the address answered, but not like a SearXNG server (check the address, and that its JSON output is on)"
		}
		return &serviceError{Service: service, Status: resp.StatusCode, Msg: msg, Err: err}
	}
	return nil
}

// statusReason says what an HTTP status from the search service means.
func statusReason(service string, code int) string {
	if service == "SearXNG" {
		switch code {
		case http.StatusForbidden:
			return "SearXNG refused to answer in JSON (403). Its JSON output is off: add json under search.formats in its settings.yml and restart it"
		case http.StatusTooManyRequests:
			return "SearXNG's limiter refused the search (429). Turn off server.limiter in its settings.yml, or allow this computer's address in its limiter.toml"
		case http.StatusNotFound:
			return "there is no SearXNG search at that address (404). Check the address you set"
		case http.StatusUnauthorized:
			return "SearXNG asked for a password (401). Put the user name and password in the address, as http://user:password@host"
		}
		return fmt.Sprintf("SearXNG answered with an error (%d %s)", code, http.StatusText(code))
	}
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("Brave Search refused the API key (%d). Check the key at https://api-dashboard.search.brave.com", code)
	case http.StatusUnprocessableEntity:
		return "Brave Search did not accept the request (422). The API key is probably wrong or not for the web search plan; check it at https://api-dashboard.search.brave.com"
	case http.StatusTooManyRequests:
		return "Brave Search says the key has made too many searches (429): either too fast, or the plan's monthly limit is used up"
	}
	return fmt.Sprintf("Brave Search answered with an error (%d %s)", code, http.StatusText(code))
}

// netReason says why a connection failed, in plain words.
func netReason(err error) string {
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "it did not answer in time"
	case errors.Is(err, context.Canceled):
		return "the search was cancelled"
	case errors.As(err, &dns):
		if dns.IsNotFound {
			return "that name does not exist"
		}
		return "the name could not be looked up (is this computer online?)"
	case errors.As(err, &op) && op.Op == "dial":
		return "the connection was refused or could not be made"
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Timeout() {
		return "it did not answer in time"
	}
	if strings.Contains(err.Error(), "certificate") || strings.Contains(err.Error(), "tls:") {
		return "its secure-connection certificate is not trusted by this computer"
	}
	return "the connection failed"
}

// appendResult cleans one result and adds it, unless it has no usable web
// address or repeats one already there.
func appendResult(out []Result, title, link, snippet, age string) []Result {
	link = strings.TrimSpace(link)
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(link) > maxURLChars {
		return out
	}
	u.User = nil // a result never carries a password
	for _, r := range out {
		if r.URL == u.String() {
			return out
		}
	}
	r := Result{
		Title:   cut(cleanText(title), maxTitleChars),
		URL:     u.String(),
		Domain:  domainOf(u),
		Snippet: cut(cleanText(snippet), maxSnipChars),
		Age:     cut(cleanText(age), 40),
	}
	if r.Title == "" {
		r.Title = r.Domain
	}
	return append(out, r)
}

// domainOf is the site's name to say aloud: the host, lowercase, without
// "www.". It stays in its ASCII form: an internationalised name is shown as
// its xn-- form, so a look-alike name cannot pass for a well-known one.
func domainOf(u *url.URL) string {
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	return strings.TrimPrefix(h, "www.")
}

var (
	breakTagRe = regexp.MustCompile(`(?i)</?(br|p|div|li|tr|td|h[1-6])\b[^>]*>`)
	tagRe      = regexp.MustCompile(`<[^>]*>`)
)

// cleanText turns a title or snippet into one line of plain text: no HTML
// tags or entities, no control or invisible formatting characters (which
// can hide text or reverse it), spaces collapsed.
func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = breakTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(tagRe.ReplaceAllString(s, ""))
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == utf8.RuneError, invisible(r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// invisible reports characters outside Cf that show nothing yet can carry
// hidden text: the variation selectors supplement (used to smuggle bytes
// after a visible character) and the Hangul filler letters.
func invisible(r rune) bool {
	return (r >= 0xE0100 && r <= 0xE01EF) || r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0xFFA0
}

// cut shortens s to at most n characters, at a word boundary when there is
// one near, and marks the cut with an ellipsis.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n-1]
	if i := lastSpace(r); i > n/2 {
		r = r[:i]
	}
	return strings.TrimRight(string(r), " ,;:.-") + "…"
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return i
		}
	}
	return -1
}

// shortDate keeps the day of a SearXNG date such as
// "2026-12-01T08:00:00", which is all a spoken answer needs.
func shortDate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		if _, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return s[:10]
		}
	}
	return ""
}
