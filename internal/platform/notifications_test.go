package platform_test

import (
	"testing"

	"github.com/irobinson010/footman/internal/platform"
)

func TestStripMarkup(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain text", "plain text"},
		{"<b>bold</b> and <i>italic</i> and <u>under</u>", "bold and italic and under"},
		{`see <a href="https://example.com/x">this page</a>`, "see this page"},
		{`<img src="a.png" alt="a cat"/> arrived`, "a cat arrived"},
		{"line one<br/>line two<br>line three", "line one\nline two\nline three"},
		{"R&amp;D &lt;3 &quot;quoted&quot; &#39;x&#39;", `R&D <3 "quoted" 'x'`},
		// Entities decode after tags go, so an escaped tag stays text.
		{"&lt;b&gt;not bold&lt;/b&gt;", "<b>not bold</b>"},
		{"  spaced \t out   words  ", "spaced out words"},
		{"a\n\n\n  b  \n", "a\nb"},
		{"bell\x07 and \x00null", "bell and null"},
		{"", ""},
	}
	for _, c := range cases {
		if got := platform.StripMarkup(c.in); got != c.want {
			t.Errorf("StripMarkup(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestIsBrowser(t *testing.T) {
	yes := [][2]string{
		{"Brave", ""}, {"", "brave-browser"}, {"Brave-browser", ""}, {"", "com.brave.Browser"},
		{"Google Chrome", "google-chrome"}, {"chromium", "chromium.desktop"}, {"Firefox", "firefox"},
		{"Microsoft Teams", "brave-cifhbcnohmdccbgoicgdjpfamggdegmo-Default"},
		{"", "org.mozilla.firefox"}, {"", "microsoft-edge"}, {"Vivaldi", ""},
	}
	for _, c := range yes {
		if !platform.IsBrowser(c[0], c[1]) {
			t.Errorf("IsBrowser(%q, %q) = false", c[0], c[1])
		}
	}
	no := [][2]string{
		{"Thunderbird", "thunderbird"}, {"teams-for-linux", "teams-for-linux"}, {"Slack", "slack"},
		{"", ""}, {"Zendesk", ""}, {"Operations", "operations"}, {"Edgewater Notes", ""},
	}
	for _, c := range no {
		if platform.IsBrowser(c[0], c[1]) {
			t.Errorf("IsBrowser(%q, %q) = true", c[0], c[1])
		}
	}
}

func TestUrgencyString(t *testing.T) {
	for u, want := range map[platform.Urgency]string{platform.UrgencyLow: "low", platform.UrgencyNormal: "normal", platform.UrgencyCritical: "critical"} {
		if u.String() != want {
			t.Errorf("%d = %q, want %q", u, u.String(), want)
		}
	}
}
