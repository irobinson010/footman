package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// The search services the plugin can use.
const (
	backendSearXNG = "searxng"
	backendBrave   = "brave"
)

// braveEndpoint is the Brave Search API's web search address.
const braveEndpoint = "https://api.search.brave.com/res/v1/web/search"

// Config is what the owner told the install flow. The host passes every
// [config] key of footman.toml as FOOTMAN_CONFIG_<KEY> (uppercased); flags
// with the same names exist for running the plugin by hand.
type Config struct {
	Backend    string // searxng or brave
	SearXNGURL string
	BraveKey   string
	SafeSearch string // off, moderate or strict
	FetchPages bool

	// BraveEndpoint replaces braveEndpoint. It exists so the tests can
	// talk to an in-process server, and is honoured only for a server on
	// this machine, so the key can never be sent anywhere else.
	BraveEndpoint string
}

// configEnv is the host's name for a config key.
func configEnv(key string) string {
	r := strings.NewReplacer(".", "_", "-", "_")
	return "FOOTMAN_CONFIG_" + strings.ToUpper(r.Replace(key))
}

// registerFlags defines the flags, each defaulting to its FOOTMAN_CONFIG_*
// variable, and returns a function that builds the Config after Parse.
func registerFlags(fs *flag.FlagSet) func() (Config, error) {
	env := func(key string) string { return strings.TrimSpace(os.Getenv(configEnv(key))) }
	backend := fs.String("backend", env("backend"), "the search service: searxng or brave")
	searx := fs.String("searxng-url", env("searxng_url"), "the address of your SearXNG server")
	// A key given as a flag is visible to other programs on the machine;
	// the environment is the real route.
	key := fs.String("brave-api-key", env("brave_api_key"), "the Brave Search API key (development only; prefer FOOTMAN_CONFIG_BRAVE_API_KEY)")
	safe := fs.String("safe-search", env("safe_search"), "filtering of adult results: off, moderate or strict")
	fetch := fs.String("fetch-pages", env("fetch_pages"), "let the AI read a whole page (true or false)")
	brave := fs.String("brave-endpoint", os.Getenv("FOOTMAN_WEBSEARCH_BRAVE_ENDPOINT"), "a Brave API stand-in on this machine (testing)")
	return func() (Config, error) {
		c := Config{
			Backend: strings.TrimSpace(*backend), SearXNGURL: strings.TrimSpace(*searx),
			BraveKey: strings.TrimSpace(*key), SafeSearch: strings.TrimSpace(*safe),
			BraveEndpoint: strings.TrimSpace(*brave), FetchPages: true,
		}
		if s := strings.TrimSpace(*fetch); s != "" {
			b, err := strconv.ParseBool(s)
			if err != nil {
				return c, fmt.Errorf("fetch_pages %q is not true or false", s)
			}
			c.FetchPages = b
		}
		return c, nil
	}
}

// These are written for the owner to read.
var (
	errNoBackend = errors.New("no search service is set. Run `footman plugin setup websearch` and choose searxng or brave")
	errNoSearXNG = errors.New("the search service is SearXNG, but no server address is set. Run `footman plugin setup websearch` and give the address of your SearXNG server, such as http://localhost:8888")
	errNoKey     = errors.New("the search service is Brave Search, but no API key is set. Run `footman plugin setup websearch` and paste your key from https://api-dashboard.search.brave.com")
)

// backend says which search service to use. An empty backend with only one
// of the address and the key set means that one.
func (c *Config) backend() (string, error) {
	b := strings.ToLower(strings.Join(strings.Fields(c.Backend), ""))
	switch b {
	case "searxng", "searx":
		return backendSearXNG, nil
	case "brave", "bravesearch", "braveapi", "bravesearchapi":
		return backendBrave, nil
	case "":
		switch {
		case c.SearXNGURL != "" && c.BraveKey == "":
			return backendSearXNG, nil
		case c.BraveKey != "" && c.SearXNGURL == "":
			return backendBrave, nil
		}
		return "", errNoBackend
	}
	return "", fmt.Errorf("%q is not a search service this plugin knows. Set backend to searxng or brave", c.Backend)
}

// check reports a missing or unusable setting, in words for the owner.
func (c *Config) check() error {
	b, err := c.backend()
	if err != nil {
		return err
	}
	if _, err := c.safeSearch(); err != nil {
		return err
	}
	switch b {
	case backendSearXNG:
		if c.SearXNGURL == "" {
			return errNoSearXNG
		}
		if _, err := searxngBase(c.SearXNGURL); err != nil {
			return err
		}
	case backendBrave:
		if c.BraveKey == "" {
			return errNoKey
		}
		if strings.ContainsAny(c.BraveKey, " \t\r\n") {
			return errors.New("the Brave Search API key has spaces in it. Copy it again from https://api-dashboard.search.brave.com")
		}
		if _, err := c.braveURL(); err != nil {
			return err
		}
	}
	return nil
}

// safeSearch is the adult-content filter, moderate unless set.
func (c *Config) safeSearch() (string, error) {
	switch s := strings.ToLower(strings.TrimSpace(c.SafeSearch)); s {
	case "":
		return "moderate", nil
	case "off", "moderate", "strict":
		return s, nil
	}
	return "", fmt.Errorf("safe_search %q must be off, moderate or strict", c.SafeSearch)
}

// braveURL is the Brave endpoint: the real one, or a stand-in on this
// machine for the tests.
func (c *Config) braveURL() (*url.URL, error) {
	if c.BraveEndpoint == "" {
		return url.Parse(braveEndpoint)
	}
	u, err := url.Parse(c.BraveEndpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopback(u.Hostname()) {
		return nil, errors.New("FOOTMAN_WEBSEARCH_BRAVE_ENDPOINT may only name a server on this machine (it is for tests)")
	}
	return u, nil
}

// searxngBase checks the SearXNG address and returns it without a query or
// fragment. A bare host such as "search.example.org" is taken as https.
func searxngBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		scheme := "https://"
		if h := strings.SplitN(raw, "/", 2)[0]; isLoopback(hostOnly(h)) {
			scheme = "http://"
		}
		raw = scheme + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%q is not a web address. Give the address you open SearXNG at, such as http://localhost:8888", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("the SearXNG address must start with http:// or https://, not %s://", u.Scheme)
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/search")
	return u, nil
}

// hostOnly drops a port from host:port.
func hostOnly(h string) string {
	if u, err := url.Parse("http://" + h); err == nil {
		return u.Hostname()
	}
	return h
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return parseIP(host).IsLoopback()
}
