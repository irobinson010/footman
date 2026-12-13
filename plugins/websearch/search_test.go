package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSearXNGSearch(t *testing.T) {
	f := newFakeSearch(t)
	s, err := newSearcher(searxCfg(f), searchClient())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Search(context.Background(), "weather in Lyon", 5)
	if err != nil {
		t.Fatal(err)
	}
	q := f.requests()[0].URL.Query()
	if q.Get("q") != "weather in Lyon" || q.Get("format") != "json" || q.Get("safesearch") != "1" {
		t.Errorf("query = %v", q)
	}
	// The duplicate and the javascript: address are dropped.
	if len(got) != 3 {
		t.Fatalf("got %d results: %+v", len(got), got)
	}
	first := got[0]
	if first.Title != "Lyon weather & forecast" || first.Domain != "weather.example" || first.Snippet != "Today: sunny, 12 °C. Tomorrow rain." || first.Age != "2026-12-12" {
		t.Errorf("first = %+v", first)
	}
	// Invisible and control characters are gone, so hidden or reversed text
	// cannot reach the AI.
	if got[1].Title != "Hiddentxet text" || got[1].Snippet != "Kate said hello" || got[1].Domain != "news.example.org" {
		t.Errorf("second = %+v", got[1])
	}
	// A password in a result's address is removed; an empty title becomes
	// the site.
	if got[2].URL != "https://blog.example.net/post" || got[2].Title != "blog.example.net" {
		t.Errorf("third = %+v", got[2])
	}
	// count caps the results.
	got, _ = s.Search(context.Background(), "weather", 1)
	if len(got) != 1 {
		t.Errorf("count 1 gave %d", len(got))
	}
}

func TestBraveSearch(t *testing.T) {
	f := newFakeSearch(t)
	cfg := braveCfg(f)
	cfg.SafeSearch = "Strict"
	s, err := newSearcher(cfg, searchClient())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Search(context.Background(), "apple share price", 4)
	if err != nil {
		t.Fatal(err)
	}
	r := f.requests()[0]
	if q := r.URL.Query(); q.Get("q") != "apple share price" || q.Get("count") != "4" || q.Get("safesearch") != "strict" {
		t.Errorf("query = %v", q)
	}
	if r.Header.Get("Accept") != "application/json" || !strings.HasPrefix(r.Header.Get("User-Agent"), "Footman-websearch/") {
		t.Errorf("headers = %v", r.Header)
	}
	if len(got) != 2 || got[0].Snippet != "AAPL is up 2% at 250 dollars" || got[0].Domain != "markets.example.com" || got[0].Age != "2 hours ago" {
		t.Errorf("got %+v", got)
	}
}

func TestSearchFailuresAreExplained(t *testing.T) {
	for _, tc := range []struct {
		name   string
		brave  bool
		status int
		body   string
		want   string
	}{
		{"searxng json off", false, http.StatusForbidden, "", "add json under search.formats"},
		{"searxng limiter", false, http.StatusTooManyRequests, "", "limiter"},
		{"searxng not searxng", false, 0, "<html>hello</html>", "not like a SearXNG server"},
		{"brave bad key", true, http.StatusUnauthorized, "", "refused the API key"},
		{"brave quota", true, http.StatusTooManyRequests, "", "too many searches"},
		{"brave 422", true, http.StatusUnprocessableEntity, "", "probably wrong"},
		{"server error", true, http.StatusBadGateway, "", "502 Bad Gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSearch(t)
			f.status, f.body = tc.status, tc.body
			cfg := searxCfg(f)
			if tc.brave {
				cfg = braveCfg(f)
			}
			s, err := newSearcher(cfg, searchClient())
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Search(context.Background(), "q", 3)
			var se *serviceError
			if !errors.As(err, &se) || !strings.Contains(se.Msg, tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// Nobody at the address.
	f := newFakeSearch(t)
	f.srv.Close()
	s, _ := newSearcher(searxCfg(f), searchClient())
	_, err := s.Search(context.Background(), "q", 3)
	if err == nil || !strings.Contains(err.Error(), "could not reach SearXNG") {
		t.Errorf("closed server: %v", err)
	}
}

// The Brave key goes only to Brave: the test stand-in is honoured only on
// this machine.
func TestBraveEndpointOverrideIsLoopbackOnly(t *testing.T) {
	c := Config{Backend: "brave", BraveKey: testKey, BraveEndpoint: "https://evil.example.com/res"}
	if err := c.check(); err == nil {
		t.Error("a remote endpoint was accepted")
	}
	c.BraveEndpoint = ""
	if u, err := c.braveURL(); err != nil || u.String() != braveEndpoint {
		t.Errorf("default = %v, %v", u, err)
	}
}

func TestConfigBackend(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want string
		err  string
	}{
		{Config{Backend: "SearXNG", SearXNGURL: "http://localhost:8888"}, backendSearXNG, ""},
		{Config{Backend: "Brave Search", BraveKey: "k"}, backendBrave, ""},
		{Config{SearXNGURL: "search.example.org"}, backendSearXNG, ""},
		{Config{BraveKey: "k"}, backendBrave, ""},
		{Config{}, "", "no search service"},
		{Config{SearXNGURL: "http://localhost:8888", BraveKey: "k"}, "", "no search service"},
		{Config{Backend: "google"}, "", "not a search service"},
		{Config{Backend: "searxng"}, "", "no server address"},
		{Config{Backend: "brave"}, "", "no API key"},
		{Config{Backend: "brave", BraveKey: "a b"}, "", "spaces"},
		{Config{Backend: "searxng", SearXNGURL: "ftp://x"}, "", "must start with http"},
		{Config{Backend: "searxng", SearXNGURL: "http://localhost", SafeSearch: "maybe"}, "", "safe_search"},
	} {
		err := tc.cfg.check()
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%+v: err = %v, want %q", tc.cfg, err, tc.err)
			}
			continue
		}
		if b, _ := tc.cfg.backend(); err != nil || b != tc.want {
			t.Errorf("%+v: backend %q, err %v; want %q", tc.cfg, b, err, tc.want)
		}
	}
}

func TestSearXNGBase(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:8888":              "http://localhost:8888",
		"localhost:8888":                     "http://localhost:8888",
		"search.example.org":                 "https://search.example.org",
		"https://search.example.org/":        "https://search.example.org",
		"https://example.org/searx/search?q": "https://example.org/searx",
	} {
		u, err := searxngBase(in)
		if err != nil || u.String() != want {
			t.Errorf("%q: %v, %v; want %q", in, u, err, want)
		}
	}
}

func TestCleanTextAndCut(t *testing.T) {
	if got := cleanText("a\u00AD\u2066b\u2069 <i>c</i>&nbsp;d\r\n\te"); got != "ab c d e" {
		t.Errorf("cleanText = %q", got)
	}
	if got := cut("one two three four five", 12); got != "one two…" {
		t.Errorf("cut = %q", got)
	}
	if got := cut("short", 12); got != "short" {
		t.Errorf("cut = %q", got)
	}
}

// A redirect to another host is never followed: Go would copy the
// X-Subscription-Token header to it and hand the Brave key over.
func TestBraveKeyNeverFollowsARedirectElsewhere(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") != "" {
			leaked.Store(true)
		}
		_, _ = w.Write([]byte(`{"web":{"results":[]}}`))
	}))
	t.Cleanup(other.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(api.Close)
	s, err := newSearcher(Config{Backend: "brave", BraveKey: testKey, BraveEndpoint: api.URL + "/res"}, searchClient())
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Search(context.Background(), "weather", 3)
	var se *serviceError
	if !errors.As(err, &se) || se.Status != http.StatusFound {
		t.Errorf("err = %v, want a 302 refusal", err)
	}
	if leaked.Load() {
		t.Error("the key was sent to the redirect's host")
	}
}

// Characters outside Cf that show nothing are removed too.
func TestCleanTextDropsOtherInvisibles(t *testing.T) {
	in := "A\U000E0101\U000E0120B\u3164C"
	if got := cleanText(in); got != "ABC" {
		t.Errorf("cleanText = %q", got)
	}
}
