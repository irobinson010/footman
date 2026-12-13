package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// configEnv is the host's name for a config key: FOOTMAN_CONFIG_ and the key
// in capitals (ADR-0056).
func configEnv(key string) string {
	return "FOOTMAN_CONFIG_" + strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(key))
}

const (
	// mainAccountName is what the first calendar account is called unless
	// the owner gives it a name (account1_name).
	mainAccountName = "main"
	// maxAccounts is the first account and up to three more, in the
	// numbered settings account2_* to account4_* (as the email plugin,
	// ADR-0074).
	maxAccounts = 4
)

// Kinds of account.
const (
	kindICS    = "ics"    // a calendar feed address: one file, fetched whole
	kindCalDAV = "caldav" // a CalDAV server: a user name and an app password
)

// Account is one calendar source the owner set up: a short name to say
// aloud ("work"), the address, and for CalDAV the sign-in.
type Account struct {
	Name     string
	Slug     string
	URL      string // a secret: an ICS address is its own password
	Username string
	Password string
	Kind     string
	// Err is why the account cannot be used. The others still work.
	Err error
}

// noneWords are answers that mean "no value" for a question the install
// flow insists on (a numbered slot's user name and password, which a feed
// address does not have; ADR-0079 section 2).
var noneWords = map[string]bool{"none": true, "-": true, "no": true, "n/a": true, "ics": true}

func cleanOptional(s string) string {
	s = strings.TrimSpace(s)
	if noneWords[strings.ToLower(s)] {
		return ""
	}
	return s
}

// normalizeURL turns what the owner pasted into an address the plugin can
// fetch: webcal:// is https://, spaces around it are dropped.
func normalizeURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errNoURL
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "webcal://"), strings.HasPrefix(lower, "webcals://"):
		raw = "https://" + raw[strings.Index(raw, "://")+3:]
	case !strings.Contains(raw, "://"):
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("the calendar address is not a web address (it should start with https://)")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, errors.New("the calendar address starts with http://, which is not encrypted. Use the https:// address (Footman never fetches a calendar without encryption)")
		}
	default:
		return nil, fmt.Errorf("the calendar address starts with %s://; it should start with https://", u.Scheme)
	}
	return u, nil
}

// These are written for the owner to read.
var (
	errNoURL = errors.New("no calendar address is set. Run `footman plugin install calendar` again, or set url in the plugin's settings")
)

// guessKind says whether an address is a calendar feed (ICS) or a CalDAV
// server. A user name means CalDAV: a feed needs no sign-in. Without one it
// is a feed.
func guessKind(username string) string {
	if username != "" {
		return kindCalDAV
	}
	return kindICS
}

// accountSlug turns a name into lowercase words joined by hyphens.
func accountSlug(name string) string {
	return strings.ReplaceAll(strings.Join(words(name), " "), " ", "-")
}

// check reports why an account cannot be used, or nil.
func (a *Account) check() error {
	u, err := normalizeURL(a.URL)
	if err != nil {
		return err
	}
	if u.User != nil {
		return errors.New("the calendar address has a user name or password in it. Give the address without them, and the user name and app password as their own settings")
	}
	if a.Kind == kindCalDAV && a.Password == "" {
		return errors.New("a CalDAV user name is set but no password. Use an app password (see the plugin's README)")
	}
	return nil
}

// loadAccounts reads the first account and the numbered slots from the
// FOOTMAN_CONFIG_* variables. getenv is os.Getenv in the plugin.
func loadAccounts(getenv func(string) string) []Account {
	env := func(key string) string { return strings.TrimSpace(getenv(configEnv(key))) }
	name := env("account1_name")
	if name == "" {
		name = mainAccountName
	}
	first := Account{Name: name, Slug: accountSlug(name), URL: env("url"), Username: cleanOptional(env("account1_user")), Password: cleanOptional(getenv(configEnv("account1_user_password")))}
	if first.Slug == "" {
		first.Name, first.Slug = mainAccountName, mainAccountName
	}
	first.Kind = guessKind(first.Username)
	if first.URL == "" {
		first.Err = errNoURL
	} else if err := first.check(); err != nil {
		first.Err = err
	}
	accts := []Account{first}
	used := map[string]string{first.Slug: first.Name}
	for n := 2; n <= maxAccounts; n++ {
		key := func(k string) string { return fmt.Sprintf("account%d_%s", n, k) }
		a := Account{
			Name: env(key("name")), URL: env(key("url")),
			Username: cleanOptional(env(key("user"))), Password: cleanOptional(getenv(configEnv(key("user_password")))),
		}
		if a.Name == "" && a.URL == "" && a.Username == "" && a.Password == "" {
			continue // the slot is not used
		}
		a.Slug = accountSlug(a.Name)
		a.Kind = guessKind(a.Username)
		switch {
		case a.Slug == "":
			a.Name, a.Slug = fmt.Sprintf("calendar %d", n), fmt.Sprintf("calendar-%d", n)
			a.Err = fmt.Errorf("%s has settings but no name. Give it a short name such as \"work\" (account%d_name)", a.Name, n)
		case used[a.Slug] != "":
			a.Err = fmt.Errorf("the name %q is already used by the calendar %q. Give each calendar its own name", a.Name, used[a.Slug])
			a.Slug += fmt.Sprintf("-%d", n)
		case a.URL == "":
			a.Err = fmt.Errorf("the calendar %q has no address (account%d_url)", a.Name, n)
		default:
			if err := a.check(); err != nil {
				a.Err = fmt.Errorf("the calendar %q cannot be used: %w", a.Name, err)
			}
		}
		used[a.Slug] = a.Name
		accts = append(accts, a)
	}
	return accts
}

// Settings are the plugin-wide settings.
type Settings struct {
	// Reminders is how long before a timed event to announce it; zero is
	// off (the default).
	Reminders time.Duration
	// Refresh is how long a fetched calendar is used before it is fetched
	// again.
	Refresh time.Duration
}

func loadSettings(getenv func(string) string) (Settings, error) {
	s := Settings{Refresh: 5 * time.Minute}
	r := strings.ToLower(strings.TrimSpace(getenv(configEnv("reminders"))))
	switch r {
	case "", "off", "no", "false", "0", "none":
	default:
		if n, err := parseMinutes(r); err == nil {
			s.Reminders = n
		} else {
			d, err := time.ParseDuration(r)
			if err != nil || d < time.Minute || d > 24*time.Hour {
				return s, fmt.Errorf("reminders %q is not off or a time such as 10m (1m to 24h)", r)
			}
			s.Reminders = d
		}
	}
	return s, nil
}

// parseMinutes reads a bare number of minutes ("10").
func parseMinutes(s string) (time.Duration, error) {
	n := 0
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(c-'0')
		if n > 24*60 {
			return 0, errors.New("too long")
		}
	}
	if n < 1 {
		return 0, errors.New("too short")
	}
	return time.Duration(n) * time.Minute, nil
}
