package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/mail"
	"os"
	"strconv"
	"strings"
)

// Config is what the owner told the install flow. The host passes every
// [config] key of footman.toml as FOOTMAN_CONFIG_<KEY> (uppercased); flags
// with the same names exist for running the plugin by hand.
type Config struct {
	Address     string
	Password    string
	Username    string // login name when it is not the address
	DisplayName string
	IMAPHost    string
	IMAPPort    int
	SMTPHost    string
	SMTPPort    int

	// InsecureLoopback allows an unencrypted connection to a server on this
	// machine. It exists so the tests can talk to in-process servers; it
	// never applies to any other host.
	InsecureLoopback bool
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
	address := fs.String("address", env("address"), "the email address")
	// A password given as a flag is visible to other programs on the
	// machine; the environment is the real route.
	password := fs.String("password", os.Getenv(configEnv("password")), "the app password (development only; prefer FOOTMAN_CONFIG_PASSWORD)")
	username := fs.String("username", env("username"), "the login name, when it is not the address")
	display := fs.String("display-name", env("display_name"), "the name shown on mail you send")
	imapHost := fs.String("imap-host", env("imap_host"), "the incoming (IMAP) server; found from the address when empty")
	imapPort := fs.String("imap-port", env("imap_port"), "the IMAP port")
	smtpHost := fs.String("smtp-host", env("smtp_host"), "the outgoing (SMTP) server; found from the address when empty")
	smtpPort := fs.String("smtp-port", env("smtp_port"), "the SMTP port")
	loop := fs.Bool("insecure-loopback", os.Getenv("FOOTMAN_EMAIL_INSECURE_LOOPBACK") == "1", "allow unencrypted connections to a server on this machine (testing)")
	return func() (Config, error) {
		c := Config{
			Address: strings.TrimSpace(*address), Password: *password, Username: strings.TrimSpace(*username),
			DisplayName: strings.TrimSpace(*display),
			IMAPHost:    strings.TrimSpace(*imapHost), SMTPHost: strings.TrimSpace(*smtpHost),
			InsecureLoopback: *loop,
		}
		var err error
		if c.IMAPPort, err = parsePort("imap_port", *imapPort); err != nil {
			return c, err
		}
		if c.SMTPPort, err = parsePort("smtp_port", *smtpPort); err != nil {
			return c, err
		}
		return c, nil
	}
}

func parsePort(name, s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%s %q is not a port number (1 to 65535)", name, s)
	}
	return n, nil
}

// These are written for the owner to read.
var (
	errNoAddress  = errors.New("no email address is set. Run `footman plugin install email` again, or set address in the plugin's settings")
	errNoPassword = errors.New("no password is set. For Gmail this is an app password, not your normal password; see the plugin's README")
)

// check reports a missing or unusable address or password.
func (c *Config) check() error {
	if c.Address == "" {
		return errNoAddress
	}
	if _, err := mail.ParseAddress(c.Address); err != nil || !strings.Contains(c.Address, "@") || strings.ContainsAny(c.Address, " <>\r\n") {
		return fmt.Errorf("%q does not look like an email address (it should be like name@example.com)", c.Address)
	}
	if c.Password == "" {
		return errNoPassword
	}
	return nil
}

func (c *Config) domain() string {
	i := strings.LastIndex(c.Address, "@")
	return strings.ToLower(c.Address[i+1:])
}

func (c *Config) localPart() string {
	return c.Address[:strings.LastIndex(c.Address, "@")]
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ---- several accounts (ADR-0074) ----

const (
	// mainAccountName is what the first account is called unless the owner
	// gives it a name (account1_name).
	mainAccountName = "main"
	// maxAccounts is the main account and up to three more, in the numbered
	// settings account2_*, account3_* and account4_*.
	maxAccounts = 4
)

// accountKeys are the settings of an extra account, after "accountN_".
var accountKeys = []string{"name", "address", "password", "display_name", "username", "imap_host", "imap_port", "smtp_host", "smtp_port"}

// Account is one mailbox the owner has set up: a short name to say aloud
// ("work") and the settings that sign in to it. The first account is the
// main one: it is used when the owner names none.
type Account struct {
	Name string
	Slug string // the name as it appears inside message ids: "work", "second-gmail"
	Config
	// Err is why this account cannot be used (an address without a
	// password, a name used twice). The other accounts still work.
	Err error
}

// accountSlug turns a name into one word for message ids, or "" if nothing
// is left of it.
func accountSlug(name string) string {
	return strings.ReplaceAll(normalize(name), " ", "-")
}

// loadAccounts returns the main account (first) and every extra account the
// owner set up. getenv reads FOOTMAN_CONFIG_* names. An owner with one
// address and one password gets exactly one account named "main".
func loadAccounts(first Config, getenv func(string) string) []Account {
	env := func(key string) string { return strings.TrimSpace(getenv(configEnv(key))) }
	name := env("account1_name")
	if name == "" {
		name = mainAccountName
	}
	main := Account{Name: name, Slug: accountSlug(name), Config: first}
	if main.Slug == "" {
		main.Name, main.Slug = mainAccountName, mainAccountName
	}
	accts := []Account{main}
	used := map[string]string{main.Slug: main.Name}
	for n := 2; n <= maxAccounts; n++ {
		key := func(k string) string { return fmt.Sprintf("account%d_%s", n, k) }
		given := false
		for _, k := range accountKeys {
			if env(key(k)) != "" {
				given = true
			}
		}
		if !given {
			continue
		}
		a := Account{Name: env(key("name"))}
		a.Slug = accountSlug(a.Name)
		a.Address, a.Username, a.DisplayName = env(key("address")), env(key("username")), env(key("display_name"))
		a.Password = normalizePassword(getenv(configEnv(key("password"))))
		a.IMAPHost, a.SMTPHost = env(key("imap_host")), env(key("smtp_host"))
		a.InsecureLoopback = first.InsecureLoopback
		var perr error
		if a.IMAPPort, perr = parsePort(key("imap_port"), env(key("imap_port"))); perr != nil {
			a.Err = perr
		}
		if a.SMTPPort, perr = parsePort(key("smtp_port"), env(key("smtp_port"))); perr != nil && a.Err == nil {
			a.Err = perr
		}
		label := a.Name
		switch {
		case a.Slug == "":
			label = fmt.Sprintf("account %d", n)
			a.Name, a.Slug = label, fmt.Sprintf("account-%d", n)
			if a.Err == nil {
				a.Err = fmt.Errorf("%s has settings but no name. Give it a short name such as \"work\" (account%d_name)", label, n)
			}
		case used[a.Slug] != "":
			if a.Err == nil {
				a.Err = fmt.Errorf("the name %q is already used by the account %q. Give each account its own name", a.Name, used[a.Slug])
			}
			a.Slug += fmt.Sprintf("-%d", n) // ids stay unambiguous; the account is unusable anyway
		}
		if a.Err == nil {
			if err := a.Config.check(); err != nil {
				a.Err = fmt.Errorf("the account %q cannot be used: %w", label, err)
			}
		}
		used[a.Slug] = a.Name
		accts = append(accts, a)
	}
	return accts
}
