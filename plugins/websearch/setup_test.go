package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func runSetupTest(t *testing.T, cfg Config) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runSetup(context.Background(), cfg, searchClient(), &out)
	return out.String(), err
}

func TestSetupSucceeds(t *testing.T) {
	f := newFakeSearch(t)
	out, err := runSetupTest(t, searxCfg(f))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"SearXNG at http://127.0.0.1:", `test search for "weather"`, "OK (3 results, the first from weather.example)", "fetch_pages = false", "All set"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not encrypted") {
		t.Errorf("warned about http on this computer:\n%s", out)
	}
	if len(f.requests()) != 1 {
		t.Errorf("setup made %d searches", len(f.requests()))
	}

	out, err = runSetupTest(t, braveCfg(f))
	if err != nil || !strings.Contains(out, "Brave Search API") || !strings.Contains(out, "first from markets.example.com") {
		t.Errorf("%v\n%s", err, out)
	}
	if strings.Contains(out, testKey) {
		t.Errorf("the key was shown:\n%s", out)
	}
}

func TestSetupExplainsProblems(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cfg    func(*fakeSearch) Config
		status int
		body   string
		want   []string
	}{
		{"nothing set", func(*fakeSearch) Config { return Config{} }, 0, "", []string{"no search service is set"}},
		{"no address", func(*fakeSearch) Config { return Config{Backend: "searxng"} }, 0, "", []string{"no server address"}},
		{"no key", func(*fakeSearch) Config { return Config{Backend: "brave"} }, 0, "", []string{"no API key", "api-dashboard.search.brave.com"}},
		{"json off", searxCfg, http.StatusForbidden, "", []string{"FAILED", "add json under search.formats"}},
		{"not searxng", searxCfg, 0, "<html></html>", []string{"not like a SearXNG server", "formats:", "- json"}},
		{"empty", searxCfg, 0, `{"results":[]}`, []string{"found nothing", "engines"}},
		{"bad key", func(f *fakeSearch) Config { c := braveCfg(f); c.BraveKey = "wrong"; return c }, 0, "", []string{"refused the API key", "copied the whole key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSearch(t)
			f.status, f.body = tc.status, tc.body
			out, err := runSetupTest(t, tc.cfg(f))
			if !errors.Is(err, errSetupFailed) {
				t.Errorf("err = %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in:\n%s", w, out)
				}
			}
		})
	}
}

func TestSetupWhenSearXNGIsNotRunning(t *testing.T) {
	f := newFakeSearch(t)
	cfg := searxCfg(f)
	f.srv.Close()
	out, err := runSetupTest(t, cfg)
	if !errors.Is(err, errSetupFailed) || !strings.Contains(out, "could not reach SearXNG") || !strings.Contains(out, "Check that SearXNG is running") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestSetupWarnsAboutPlainHTTPAcrossTheNetwork(t *testing.T) {
	// The warning comes before the search, and the search never leaves
	// this computer: the context is already cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	_ = runSetup(ctx, Config{Backend: "searxng", SearXNGURL: "http://192.0.2.1:8888"}, searchClient(), &out)
	if !strings.Contains(out.String(), "not encrypted") {
		t.Errorf("no warning:\n%s", out.String())
	}
}
