package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// testKey is the Brave API key the fake accepts. It is not a real key.
const testKey = "test-brave-key-0000"

// fakeSearch is an in-process SearXNG and Brave Search API: the plugin's
// tests never reach the real services.
type fakeSearch struct {
	t      *testing.T
	srv    *httptest.Server
	status int // answer with this status instead (0: 200)
	body   string

	mu   sync.Mutex
	reqs []*http.Request
}

func newFakeSearch(t *testing.T) *fakeSearch {
	t.Helper()
	f := &fakeSearch{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSearch) requests() []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*http.Request(nil), f.reqs...)
}

func (f *fakeSearch) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if f.body != "" {
		_, _ = w.Write([]byte(f.body))
		return
	}
	switch r.URL.Path {
	case "/search": // SearXNG
		if r.URL.Query().Get("format") != "json" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"query": r.URL.Query().Get("q"), "results": searxResults})
	case "/res/v1/web/search": // Brave
		if r.Header.Get("X-Subscription-Token") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "search", "web": map[string]any{"results": braveResults}})
	default:
		http.NotFound(w, r)
	}
}

// searxURL is the fake's address as a SearXNG server.
func (f *fakeSearch) searxURL() string { return f.srv.URL }

// braveURL is the fake's address as the Brave endpoint.
func (f *fakeSearch) braveURL() string { return f.srv.URL + "/res/v1/web/search" }

func searxCfg(f *fakeSearch) Config {
	return Config{Backend: "searxng", SearXNGURL: f.searxURL(), FetchPages: true}
}

func braveCfg(f *fakeSearch) Config {
	return Config{Backend: "brave", BraveKey: testKey, BraveEndpoint: f.braveURL(), FetchPages: true}
}

// What the fakes return. The text has the things real results carry:
// highlighting tags, entities, a duplicate, an address that is not a web
// page, and characters that hide or reverse text.
var searxResults = []map[string]any{
	{"title": "Lyon weather &amp; forecast", "url": "https://www.weather.example/lyon", "content": "Today: <b>sunny</b>, 12 °C.\nTomorrow rain.", "publishedDate": "2026-12-12T08:00:00"},
	{"title": "Duplicate", "url": "https://www.weather.example/lyon", "content": "again"},
	{"title": "Not a page", "url": "javascript:alert(1)", "content": "x"},
	{"title": "Hidden\u202Etxet\u200B text", "url": "https://news.example.org/lyon?x=1", "content": "Kate said\u0007 hello"},
	{"title": "", "url": "https://user:secret@blog.example.net/post", "content": "Noah's post"},
}

var braveResults = []map[string]any{
	{"title": "Apple share price", "url": "https://markets.example.com/aapl", "description": "AAPL is <strong>up 2%</strong> at 250 dollars", "age": "2 hours ago"},
	{"title": "Apple Inc.", "url": "https://en.example.org/wiki/Apple_Inc.", "description": "Apple is a company."},
}
