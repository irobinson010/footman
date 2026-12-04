package core

import (
	"encoding/json"
	"testing"
)

// The provenance check (ADR-0073) says yes only for a bare site or an app the
// owner named in the utterance.
func TestOwnedURLs(t *testing.T) {
	sites := map[string]string{"work mail": "https://mail.example.org"}
	for _, tc := range []struct {
		name string
		args string
		said string
		want bool
	}{
		{"site named", `{"url":"https://www.amazon.com"}`, "open Amazon", true},
		{"apex form", `{"url":"https://amazon.com/"}`, "open amazon", true},
		{"no scheme", `{"url":"amazon.com"}`, "please open Amazon for me", true},
		{"said with the domain", `{"url":"https://www.amazon.com"}`, "open amazon.com", true},
		{"said with dot com", `{"url":"https://www.amazon.com"}`, "open amazon dot com", true},
		{"two-part suffix", `{"url":"https://www.bbc.co.uk"}`, "open BBC", true},
		{"split by speech to text", `{"url":"https://www.youtube.com"}`, "open you tube", true},
		{"hyphenated name", `{"url":"https://www.t-mobile.com"}`, "open T Mobile", true},
		{"default alias", `{"url":"https://mail.google.com"}`, "open Gmail", true},
		{"own alias", `{"url":"https://mail.example.org"}`, "open work mail", true},
		{"several, all named", `{"urls":["https://www.amazon.com","https://www.youtube.com"]}`, "open Amazon and YouTube", true},
		{"url and urls", `{"url":"https://www.amazon.com","urls":["https://www.youtube.com"]}`, "open Amazon and YouTube", true},

		{"not said", `{"url":"https://shop.example"}`, "open Amazon", false},
		{"one of several not said", `{"urls":["https://www.amazon.com","https://evil.example"]}`, "open Amazon and YouTube", false},
		{"query carries data", `{"url":"https://amazon.com/?q=hunter2"}`, "open Amazon", false},
		{"empty query mark", `{"url":"https://amazon.com/?"}`, "open Amazon", false},
		{"path carries data", `{"url":"https://amazon.com/hunter2"}`, "open Amazon", false},
		{"fragment carries data", `{"url":"https://amazon.com/#hunter2"}`, "open Amazon", false},
		{"credentials", `{"url":"https://amazon.com@evil.example"}`, "open Amazon", false},
		{"userinfo", `{"url":"https://user:pw@amazon.com"}`, "open Amazon", false},
		{"port", `{"url":"https://amazon.com:8443"}`, "open Amazon", false},
		{"said name is a subdomain of the attacker", `{"url":"https://amazon.evil.example"}`, "open Amazon", false},
		{"suffix trick", `{"url":"https://amazon.com.evil.example"}`, "open Amazon", false},
		{"longer name", `{"url":"https://amazon-deals.example"}`, "open Amazon", false},
		{"subdomain of the named site", `{"url":"https://secret.amazon.com"}`, "open Amazon", false},
		{"a command word is no site", `{"url":"https://open.example"}`, "open Amazon", false},
		{"short word", `{"url":"https://it.example"}`, "open it", false},
		{"alias said, other host", `{"url":"https://evil.example"}`, "open Gmail", false},
		{"not http", `{"url":"ftp://amazon.com"}`, "open Amazon", false},
		{"single label host", `{"url":"http://amazon"}`, "open Amazon", false},
		{"punycode", `{"url":"https://xn--amazn-mye.com"}`, "open Amazon", false},
		{"nothing to open", `{}`, "open Amazon", false},
		{"not json", `nope`, "open Amazon", false},
		{"too many", `{"urls":["a.example","a.example","a.example","a.example","a.example","a.example"]}`, "open a example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownedURLs(json.RawMessage(tc.args), tc.said, sites); got != tc.want {
				t.Errorf("ownedURLs(%s, %q) = %v, want %v", tc.args, tc.said, got, tc.want)
			}
		})
	}
}

func TestOwnedApp(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
		said string
		want bool
	}{
		{"named", `{"app":"Firefox"}`, "open firefox", true},
		{"loose: settings said, app Footman", `{"app":"Footman"}`, "open the Footman settings", true},
		{"vendor word left out", `{"app":"Google Chrome"}`, "launch chrome", true},
		{"desktop id", `{"app":"org.kde.dolphin.desktop"}`, "open Dolphin", true},
		{"two words said", `{"app":"Visual Studio Code"}`, "open visual studio code", true},

		{"not said", `{"app":"Terminal"}`, "open Firefox", false},
		{"one word of the name not said", `{"app":"Firefox Terminal"}`, "open Firefox", false},
		{"arguments after the name", `{"app":"firefox https://evil.example/?q=hunter2"}`, "open firefox", false},
		{"a path", `{"app":"/tmp/firefox"}`, "open firefox", false},
		{"only vendor words", `{"app":"Google"}`, "open google", false},
		{"a command word", `{"app":"Open"}`, "open firefox", false},
		{"empty", `{"app":""}`, "open firefox", false},
		{"not json", `nope`, "open firefox", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownedApp(json.RawMessage(tc.args), tc.said); got != tc.want {
				t.Errorf("ownedApp(%s, %q) = %v, want %v", tc.args, tc.said, got, tc.want)
			}
		})
	}
}
