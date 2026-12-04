package core

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/plugins"
)

// Provenance of an open (ADR-0072, amending ADR-0047).
//
// Once untrusted content is in the task, every Act call needs a confirmation
// (ADR-0047). That is right for a link the AI picked from a web page, and
// wrong for "open Amazon": the target came from the owner's own words, so the
// content in the task did not choose it. ownedOpen says whether an open_url or
// open_app call is exactly that. It is deliberately narrow: it can only say
// yes for a target the owner named in this turn's utterance, and a URL that
// could carry data (a path, a query, a fragment, a port, credentials) never
// counts, so a page cannot smuggle anything out through a link the owner
// "named" (https://amazon.com/?q=<secret> still asks).

// ownedOpen reports whether call, a call of t, opens only things the owner
// named in said. Only the built-in open_url and open_app can be owned; every
// other tool, and a call that cannot be read, is not.
func (p *Pipeline) ownedOpen(t plugins.Tool, args json.RawMessage, said string) bool {
	switch t.(type) {
	case openURLTool:
		return ownedURLs(args, said, p.cfg.Sites)
	case openAppTool:
		return ownedApp(args, said)
	}
	return false
}

// ownedURLs is ownedOpen for open_url: every address (url and each of urls)
// must be a bare site the owner named.
func ownedURLs(args json.RawMessage, said string, sites map[string]string) bool {
	var a struct {
		URL  string   `json:"url"`
		URLs []string `json:"urls"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	list := a.URLs
	if a.URL != "" {
		list = append([]string{a.URL}, list...)
	}
	if len(list) == 0 || len(list) > MaxOpenURLs {
		return false
	}
	spoken := spokenWords(said)
	for _, raw := range list {
		if !ownedURL(strings.TrimSpace(raw), spoken, sites) {
			return false
		}
	}
	return true
}

// ownedURL reports whether raw is a bare http(s) site, with at most a "www."
// in front, whose registrable name or alias the owner said.
func ownedURL(raw string, spoken []string, sites map[string]string) bool {
	if raw == "" || strings.ContainsAny(raw, "?#") {
		return false
	}
	full, ok := asURL(raw)
	if !ok {
		return false
	}
	u, err := url.Parse(full)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Port() != "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !plainHost(host) {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	bare := strings.TrimPrefix(host, "www.")

	// A site alias ("gmail" for mail.google.com): the owner said the alias
	// and the address is the one it stands for.
	aliases := make(map[string]string, len(DefaultSites)+len(sites))
	for k, v := range DefaultSites {
		aliases[k] = v
	}
	for k, v := range sites {
		aliases[k] = v
	}
	for name, target := range aliases {
		if utteranceHas(spoken, spokenWords(name)) && hostOf(target) == bare {
			return true
		}
	}

	// The registrable name's main label ("amazon" for www.amazon.com). A
	// subdomain other than www does not count: it is a different site.
	main, registrable := mainLabel(strings.Split(bare, "."))
	if registrable != bare || main == "" || len(main) < 3 || notAName[main] {
		return false
	}
	return utteranceHas(spoken, []string{strings.ReplaceAll(main, "-", "")}) ||
		utteranceHas(spoken, strings.Split(main, "-"))
}

// hostOf is the lower-case host of a URL without "www.", or "".
func hostOf(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// plainHost reports whether host is made only of ASCII letters, digits,
// hyphens and dots (no punycode tricks, no odd characters).
func plainHost(host string) bool {
	if host == "" || strings.HasPrefix(host, "xn--") || strings.Contains(host, ".xn--") {
		return false
	}
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.' {
			return false
		}
	}
	return !strings.Contains(host, "..")
}

// secondLevel are the second-level labels under a two-letter country code
// that make "example.co.uk" registrable as a whole.
var secondLevel = map[string]bool{"co": true, "com": true, "org": true, "net": true, "gov": true, "edu": true, "ac": true, "or": true, "ne": true}

// mainLabel splits host labels into the registrable name's main label ("amazon")
// and the registrable domain ("amazon.com", "bbc.co.uk"). It is a heuristic,
// not the public suffix list; where it is wrong it errs by not matching.
func mainLabel(labels []string) (main, registrable string) {
	n := len(labels)
	if n < 2 {
		return "", ""
	}
	if n >= 3 && len(labels[n-1]) == 2 && secondLevel[labels[n-2]] {
		return labels[n-3], strings.Join(labels[n-3:], ".")
	}
	return labels[n-2], strings.Join(labels[n-2:], ".")
}

// notAName are words that are in nearly every request or that name a kind of
// thing rather than a site, so that saying one never makes "open.com" or
// "page.com" the owner's own target.
var notAName = map[string]bool{
	"open": true, "launch": true, "start": true, "run": true, "goto": true, "visit": true, "please": true,
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true, "these": true, "those": true,
	"site": true, "sites": true, "page": true, "pages": true, "website": true, "link": true, "links": true,
	"app": true, "apps": true, "search": true, "find": true, "show": true, "take": true, "can": true, "you": true,
	"could": true, "would": true, "now": true, "new": true, "then": true, "also": true, "play": true,
	"look": true, "tab": true, "browser": true, "web": true, "http": true, "https": true, "www": true,
	"com": true, "org": true, "net": true, "dot": true, "one": true, "two": true, "first": true, "second": true,
}

// appGeneric are words in an application's name that say who made it or what
// it is, not which one: "Google Chrome" is named by "chrome".
var appGeneric = map[string]bool{
	"google": true, "microsoft": true, "mozilla": true, "gnome": true, "kde": true, "org": true, "com": true,
	"net": true, "desktop": true, "app": true, "the": true,
}

// ownedApp is ownedOpen for open_app: the app's name is made of plain words
// and every word that says which app it is was said by the owner ("footman
// settings" said, app "Footman").
func ownedApp(args json.RawMessage, utterance string) bool {
	var a struct {
		App string `json:"app"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	app := strings.TrimSpace(a.App)
	if app == "" || len(app) > 64 {
		return false
	}
	for _, r := range app {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != ' ' && r != '.' && r != '-' && r != '_' {
			return false // a path, a URL or arguments, not a name
		}
	}
	words := spokenWords(app)
	if len(words) == 0 || len(words) > 6 {
		return false
	}
	spoken := spokenWords(utterance)
	significant := 0
	for _, w := range words {
		if appGeneric[w] || notAName[w] || len(w) < 3 {
			continue
		}
		significant++
		if !utteranceHas(spoken, []string{w}) {
			return false
		}
	}
	return significant > 0
}

// spokenWords splits text into lower-case words of letters and digits, so
// "amazon.com", "Amazon, please" and "amazon dot com" all give "amazon".
func spokenWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// utteranceHas reports whether the owner's words contain want, as a run of words, or
// want joined into one word that speech-to-text may have split ("foot man").
func utteranceHas(spoken, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for i := range spoken {
		// want as consecutive words
		if i+len(want) <= len(spoken) {
			match := true
			for j, w := range want {
				if spoken[i+j] != w {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
		// want is one word and the owner's words split it into 2 or 3
		if len(want) == 1 {
			joined := ""
			for k := i; k < len(spoken) && k < i+3; k++ {
				joined += spoken[k]
				if k > i && joined == want[0] {
					return true
				}
			}
		}
	}
	return false
}
