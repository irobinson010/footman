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
