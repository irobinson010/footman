package platform

import (
	"context"
	"html"
	"regexp"
	"strings"
	"time"
)

// Urgency is how urgent a notification says it is (the Desktop Notifications
// Specification's "urgency" hint).
type Urgency int

// Urgencies, with the values the specification gives them.
const (
	UrgencyLow Urgency = iota
	UrgencyNormal
	UrgencyCritical
)

// String returns "low", "normal" or "critical".
func (u Urgency) String() string {
	switch u {
	case UrgencyLow:
		return "low"
	case UrgencyCritical:
		return "critical"
	}
	return "normal"
}

// IncomingNotification is a notification another application posted to the
// desktop, as the watcher saw it (ADR-0054). Its text is untrusted content
// (ADR-0015): anyone who can message the user can choose it.
type IncomingNotification struct {
	// App is the name the application gave itself (the spec's app_name),
	// such as "Brave" or "Microsoft Teams".
	App string
	// DesktopEntry is the desktop-entry hint, such as "brave-browser" or
	// "teams-for-linux", or "" when the application gave none.
	DesktopEntry string
	// Summary is the title line, with markup removed. Chat applications put
	// the sender's name here.
	Summary string
	// Body is the detail text, with markup removed. For a browser it does not
	// include the line naming the site, which is in Origin.
	Body string
	// Urgency is the urgency hint (UrgencyNormal when none was given).
	Urgency Urgency
	// At is when the notification was seen.
	At time.Time
	// Origin is the web site a browser said the notification came from, as a
	// bare host name such as "teams.microsoft.com", or "" when it is not from
	// a browser or the browser did not say.
	Origin string
}

// Notifications is an optional extension of Platform that sees the
// notifications other applications post (ADR-0054). Callers check for it with
// a type assertion. Watching needs a privileged view of the session bus, so
// it is only started when the user turns it on (config notifications.enabled).
type Notifications interface {
	// WatchNotifications starts watching and sends each notification posted
	// to the desktop until ctx is done, when the channel is closed. It sends
	// nothing to the desktop. It returns an error wrapping ErrUnsupported
	// when this desktop cannot be watched; the channel is also closed if the
	// watch ends by itself.
	WatchNotifications(ctx context.Context) (<-chan IncomingNotification, error)
}

// DoNotDisturb is an optional extension of Platform that says whether the
// desktop's Do Not Disturb mode is on, so announcements stay quiet while the
// user has asked not to be disturbed. It only reads.
type DoNotDisturb interface {
	// DoNotDisturb reports whether notifications are currently inhibited. It
	// returns an error wrapping ErrUnsupported when the desktop cannot say.
	DoNotDisturb(ctx context.Context) (bool, error)
}

var (
	tagRE      = regexp.MustCompile(`(?is)<[^>]*>`)
	imgAltRE   = regexp.MustCompile(`(?is)<img\b[^>]*?\balt\s*=\s*"([^"]*)"[^>]*>`)
	breakRE    = regexp.MustCompile(`(?is)<br\s*/?>|</p>`)
	spaceRunRE = regexp.MustCompile(`[ \t\f\v\x{00a0}]+`)
)

// StripMarkup turns a notification's summary or body into plain text. The
// Desktop Notifications Specification allows a small markup subset in the
// body (b, i, u, a, img and entities); servers that do not support it show
// the text unchanged, and applications often send plain text with "&" and
// "<" in it, so only real tags are removed. Image tags give their alt text,
// line breaks stay as newlines, entities are decoded, and runs of blanks are
// collapsed. Control characters are dropped.
func StripMarkup(s string) string {
	s = imgAltRE.ReplaceAllString(s, "$1")
	s = breakRE.ReplaceAllString(s, "\n")
	s = tagRE.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		l = strings.TrimSpace(spaceRunRE.ReplaceAllString(strings.ReplaceAll(l, "\t", " "), " "))
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// browserWords name the web browsers whose notifications can carry the site
// they came from. They are matched in the lower-cased application name and
// desktop entry.
var browserWords = []string{"brave", "chrome", "google-chrome", "chromium", "firefox", "vivaldi", "edge", "microsoft-edge", "opera", "librewolf", "floorp", "zen", "epiphany"}

// IsBrowser reports whether an application name or desktop entry is that of
// a web browser, including one of its installed web apps (whose desktop
// entries start with the browser's name, such as "brave-<id>-Default").
func IsBrowser(app, desktopEntry string) bool {
	for _, s := range []string{app, desktopEntry} {
		s = strings.ToLower(s)
		for _, w := range browserWords {
			if s == w || strings.HasPrefix(s, w+"-") || strings.HasPrefix(s, w+" ") || strings.HasPrefix(s, w+".") ||
				strings.Contains(s, "."+w) || strings.HasSuffix(s, "."+w) {
				return true
			}
		}
	}
	return false
}
