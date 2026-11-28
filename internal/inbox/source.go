package inbox

import (
	"strings"

	"github.com/irobinson010/footman/internal/platform"
)

// known is a table of chat and mail applications Footman recognises, however
// they reach the desktop: a web app in a browser, an installed web app, or a
// desktop client. A notification belongs to a source when its web origin is
// one of hosts (or a sub-domain), or its application name or desktop entry
// contains one of words (lower case).
var known = []struct {
	name  string
	hosts []string
	words []string
}{
	{"Teams", []string{"teams.microsoft.com", "teams.live.com", "teams.cloud.microsoft"},
		[]string{"microsoft teams", "microsoft-teams", "teams-for-linux", "teams for linux", "ms-teams", "msteams", "com.microsoft.teams"}},
	{"Slack", []string{"slack.com"}, []string{"slack"}},
	{"Discord", []string{"discord.com"}, []string{"discord"}},
	{"Outlook", []string{"outlook.office.com", "outlook.office365.com", "outlook.live.com"}, []string{"outlook"}},
	{"Gmail", []string{"mail.google.com"}, []string{"gmail"}},
	{"WhatsApp", []string{"web.whatsapp.com"}, []string{"whatsapp"}},
	{"Telegram", []string{"web.telegram.org"}, []string{"telegram"}},
	{"Signal", nil, []string{"signal-desktop", "org.signal", "signal desktop"}},
	{"Thunderbird", nil, []string{"thunderbird"}},
}

// Classify says which source a notification came from, such as "Teams". An
// application it knows gets its usual name whatever the route, so Teams in
// Brave, in a Brave installed web app and in teams-for-linux are all
// "Teams". For a browser that named the site, it is the site ("example.com");
// otherwise it is the application's own name.
func Classify(n platform.IncomingNotification) string {
	origin := strings.ToLower(n.Origin)
	app := strings.ToLower(n.App)
	entry := strings.ToLower(n.DesktopEntry)
	for _, k := range known {
		for _, h := range k.hosts {
			if origin != "" && (origin == h || strings.HasSuffix(origin, "."+h)) {
				return k.name
			}
		}
	}
	for _, k := range known {
		for _, w := range k.words {
			if strings.Contains(app, w) || strings.Contains(entry, w) {
				return k.name
			}
		}
	}
	if n.Origin != "" {
		return n.Origin
	}
	switch {
	case strings.TrimSpace(n.App) != "":
		return strings.TrimSpace(n.App)
	case n.DesktopEntry != "":
		return n.DesktopEntry
	}
	return "Unknown app"
}

// IsOwn reports whether n is one of Footman's own notifications (replies,
// confirmations), which are never kept.
func IsOwn(n platform.IncomingNotification) bool {
	return strings.EqualFold(strings.TrimSpace(n.App), "footman") || strings.EqualFold(n.DesktopEntry, "footman")
}

// Canonical turns a source named aloud or in config ("teams", "Microsoft
// Teams", "slack") into the form Classify gives, so they compare equal. A
// name it does not know is returned lower-cased.
func Canonical(name string) string {
	l := strings.ToLower(strings.TrimSpace(name))
	for _, k := range known {
		if l == strings.ToLower(k.name) || l == "the "+strings.ToLower(k.name) {
			return k.name
		}
		for _, w := range k.words {
			if l == w {
				return k.name
			}
		}
	}
	return l
}

// SameSource reports whether a message's source matches a wanted one (both
// as named by Classify, said aloud or set in config), ignoring case.
func SameSource(source, want string) bool {
	return strings.EqualFold(Canonical(source), Canonical(want))
}

// KnownSource reports whether name is one of the applications Classify
// knows by name ("teams", "Microsoft Teams", "slack").
func KnownSource(name string) bool {
	c := Canonical(name)
	for _, k := range known {
		if k.name == c {
			return true
		}
	}
	return false
}
