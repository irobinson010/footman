package permissions

import (
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/config"
)

// Guard decides whether an element or a window is sensitive, so that no
// hands-free operation reads, searches, numbers, edits, copies or types into
// it (ADR-0046 section 9). The platform backend gives roles and names; the
// guard owns the rules, so every tool applies the same ones.
//
// A Guard is immutable. Build a fresh one from the current config for each
// operation (NewGuard is cheap) so a change to handsfree.* applies at once.
type Guard struct {
	words    [][]string // each secret word or phrase, as lower-case words
	denyApps []string   // each denied app, squashed (see squash)
}

// NewGuard builds a Guard from handsfree.secret_words and
// handsfree.deny_apps. A nil config means the defaults.
func NewGuard(cfg *config.Config) *Guard {
	if cfg == nil {
		cfg = defaults
	}
	return NewGuardFrom(cfg.Strings("handsfree.secret_words"), cfg.Strings("handsfree.deny_apps"))
}

// NewGuardFrom builds a Guard from explicit lists.
func NewGuardFrom(secretWords, denyApps []string) *Guard {
	g := &Guard{}
	for _, w := range secretWords {
		if ws := splitWords(w); len(ws) > 0 {
			g.words = append(g.words, ws)
		}
	}
	for _, a := range denyApps {
		if s := squash(a); s != "" {
			g.denyApps = append(g.denyApps, s)
		}
	}
	return g
}

// SensitiveRole reports whether an accessibility role is a password field:
// AT-SPI "password text", UI Automation "IsPassword" and macOS
// "AXSecureTextField" all count.
func SensitiveRole(role string) bool {
	r := squash(role)
	return strings.Contains(r, "password") || strings.Contains(r, "securetext")
}

// SensitiveName reports whether an element's accessible name contains one of
// the secret words as a whole word (or whole phrase): "Password" and
// "Enter your PIN" match, "Passport" and "Pinterest" do not.
func (g *Guard) SensitiveName(name string) bool {
	nw := splitWords(name)
	for _, w := range g.words {
		if containsRun(nw, w) {
			return true
		}
	}
	return false
}

// SensitiveApp reports whether an app (its name, desktop id or window class)
// is on the deny list. Case, spaces and punctuation are ignored, so
// "org.keepassxc.KeePassXC" and "KeePassXC" both match "KeePassXC".
func (g *Guard) SensitiveApp(app string) bool {
	a := squash(app)
	if a == "" {
		return false
	}
	for _, d := range g.denyApps {
		if a == d || strings.Contains(a, d) {
			return true
		}
	}
	return false
}

// SensitiveElement reports whether an element must be skipped: a password
// role, a secret-sounding name, or it lives in a denied app.
func (g *Guard) SensitiveElement(app, role, name string) bool {
	return SensitiveRole(role) || g.SensitiveName(name) || g.SensitiveApp(app)
}

// SensitiveWindow reports whether a whole window must be skipped: its app is
// denied, or its title names a secret ("Enter PIN").
func (g *Guard) SensitiveWindow(app, title string) bool {
	return g.SensitiveApp(app) || g.SensitiveName(title)
}

// splitWords lower-cases s and splits it into runs of letters and digits.
func splitWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// squash lower-cases s and drops everything but letters and digits.
func squash(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// containsRun reports whether run occurs in words as consecutive whole words.
func containsRun(words, run []string) bool {
	for i := 0; i+len(run) <= len(words); i++ {
		match := true
		for j, w := range run {
			if words[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
