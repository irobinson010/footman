package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// errSetupFailed is returned after the problem has been explained on the
// screen, so main only sets the exit code.
var errSetupFailed = errors.New("setup failed")

// setupQuery is the test search. Any common word works; this one also shows
// the owner that current answers come back.
const setupQuery = "weather"

// runSetup is the `setup` command: it checks the settings, runs one test
// search, and says in plain words what works and what to do if it does not.
// It returns nil only when the search worked.
func runSetup(ctx context.Context, cfg Config, client *http.Client, out io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	say("Checking your web search settings.")
	s, err := newSearcher(cfg, client)
	if err != nil {
		say("")
		say("Problem: %v.", err)
		return errSetupFailed
	}
	say("")
	switch v := s.(type) {
	case *searxng:
		say("1. Search service: SearXNG at %s", v.base.Redacted())
		if v.base.Scheme == "http" && !isLoopback(v.base.Hostname()) {
			say("   Note: this address is not encrypted (http, not https), so your searches cross the network")
			say("   as plain text. That is fine on your own home network; use https for anything further away.")
		}
	case *brave:
		say("1. Search service: Brave Search API (the key is kept in your OS keychain)")
	}
	say("")
	say("2. Trying a test search for %q...", setupQuery)
	results, err := s.Search(ctx, setupQuery, 3)
	if err != nil {
		say("   FAILED")
		say("   %s.", searchErr(err))
		for _, l := range setupHelp(s, err) {
			say("   %s", l)
		}
		say("")
		say("Web search is not ready. Fix the problem above and run `footman plugin setup websearch` again.")
		return errSetupFailed
	}
	if len(results) == 0 {
		say("   The search worked but found nothing.")
		if _, isSearx := s.(*searxng); isSearx {
			say("   SearXNG answered, but none of its search engines returned anything. Open SearXNG in a browser")
			say("   and search for something: if that is empty too, its engines are blocked or switched off.")
		}
		say("")
		say("Web search is not ready. Run `footman plugin setup websearch` again once searches return results.")
		return errSetupFailed
	}
	say("   OK (%d results, the first from %s)", len(results), results[0].Domain)
	if cfg.FetchPages {
		say("")
		say("The AI may also read a public page from the results (never one on this computer or your network).")
		say("Set fetch_pages = false in the plugin's settings to allow search results only.")
	}
	say("")
	say("All set. With a local AI model, try saying: \"what's the weather today?\"")
	say("(With Claude, Footman uses Claude's own web search instead, and this plugin rests.)")
	return nil
}

// setupHelp is what to try after a failed test search.
func setupHelp(s searcher, err error) []string {
	var se *serviceError
	errors.As(err, &se)
	if v, isSearx := s.(*searxng); isSearx {
		if se == nil || se.Status == 0 {
			return []string{
				"Check that SearXNG is running and that you can open " + redactedHost(v.base) + " in a browser on this computer.",
				"If it runs in Docker, use the port it publishes (often http://localhost:8080 or :8888).",
			}
		}
		if se.Status == http.StatusOK {
			return []string{
				"The JSON output is switched on in SearXNG's settings.yml like this:",
				"  search:",
				"    formats:",
				"      - html",
				"      - json",
			}
		}
		return nil
	}
	if se != nil && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden || se.Status == http.StatusUnprocessableEntity) {
		return []string{
			"Make sure you copied the whole key, for the web search API, from https://api-dashboard.search.brave.com.",
		}
	}
	if se == nil || se.Status == 0 {
		return []string{"Check that this computer is online. A firewall may block api.search.brave.com."}
	}
	return nil
}

func redactedHost(u *url.URL) string {
	c := *u
	c.User = nil
	return strings.TrimSuffix(c.String(), "/")
}
