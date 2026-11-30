package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// errSetupFailed is returned after the problem has been explained on the
// screen, so main only sets the exit code.
var errSetupFailed = errors.New("setup failed")

// googleAppPassword is how Google shows an app password: 16 letters, often
// copied with spaces between groups of four.
var googleAppPassword = regexp.MustCompile(`^[a-z]{16}$`)

// normalizePassword removes the spaces Google puts in an app password.
func normalizePassword(p string) string {
	if squeezed := strings.Join(strings.Fields(p), ""); googleAppPassword.MatchString(squeezed) {
		return squeezed
	}
	return p
}

// runSetup is the `setup` command: it tests the sign-in for reading and for
// sending, in plain words, and returns nil only when both work. It never
// sends a message.
func runSetup(ctx context.Context, cfg Config, det *detector, tlsCfg *tls.Config, out io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	say("Checking your email settings.")
	if err := cfg.check(); err != nil {
		say("")
		say("Problem: %v.", err)
		return errSetupFailed
	}
	cfg.Password = normalizePassword(cfg.Password)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	src := &serverSource{cfg: cfg, det: det}
	srv, err := src.get(ctx)
	if err != nil {
		say("")
		say("Problem: %v.", err)
		say("")
		say("Footman could not find the mail servers for %s on its own.", cfg.domain())
		say("Ask your email provider (or look in its help pages) for the \"IMAP\" and \"SMTP\" server names,")
		say("then set imap_host and smtp_host in the plugin's settings. The ports are usually 993 and 587 (or 465).")
		return errSetupFailed
	}
	say("")
	say("1. Mail servers (from %s)", srv.Source)
	say("   reading:  %s", srv.IMAP.addr())
	say("   sending:  %s", srv.SMTP.addr())

	failed := false
	mb := newMailbox(cfg, src, nil)
	mb.tls = tlsCfg
	defer mb.close()
	say("")
	say("2. Signing in to read your mail...")
	if n, err := mb.unread(ctx, "INBOX"); err != nil {
		failed = true
		say("   FAILED")
		explain(out, err, srv, cfg, "reading")
	} else {
		say("   OK (%s in the inbox)", plural(int(n), "unread email"))
	}

	say("")
	say("3. Signing in to send mail (nothing will be sent)...")
	sm := &smtpSender{cfg: cfg, src: src, tls: tlsCfg}
	if err := sm.check(ctx); err != nil {
		failed = true
		say("   FAILED")
		explain(out, err, srv, cfg, "sending")
	} else {
		say("   OK")
	}

	say("")
	if failed {
		say("The email plugin is not ready. Fix the problem above and run the setup again.")
		return errSetupFailed
	}
	say("All set. Try saying: \"do I have any new email?\"")
	return nil
}

// explain says in plain words what went wrong and what to do about it.
func explain(out io.Writer, err error, srv Servers, cfg Config, what string) {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format+"\n", a...) }
	var ce *connError
	if !errors.As(err, &ce) {
		say("   %s", userError(err))
		return
	}
	switch ce.Kind {
	case kindNetwork:
		say("   Could not reach %s: %s.", ce.Host, networkReason(ce.Err))
		say("   Check that this computer is online. If it is, the server name or port may be wrong (set imap_host,")
		say("   smtp_host and the ports in the plugin's settings), or a firewall may block the port.")
	case kindTLS:
		say("   Could not make a secure connection to %s: %s.", ce.Host, tlsReason(ce.Err))
		say("   Check the server name and port. Footman only connects over an encrypted connection.")
	case kindAuth:
		say("   %s refused the sign-in for %s.", ce.Host, cfg.Address)
		for _, l := range authHelp(srv.Provider, cfg) {
			say("   %s", l)
		}
	}
	_ = what
}

// authHelp is what to try when the password is refused, for each provider.
func authHelp(provider string, cfg Config) []string {
	switch provider {
	case "Gmail":
		return []string{
			"Gmail does not accept your normal Google password here. It needs an \"app password\":",
			"  1. Turn on 2-Step Verification for the Google account: https://myaccount.google.com/security",
			"  2. Make an app password: https://myaccount.google.com/apppasswords (call it Footman)",
			"  3. Copy the 16 letters Google shows and use them as the password. Spaces do not matter.",
			"Also check that IMAP is on (Gmail settings > See all settings > Forwarding and POP/IMAP).",
			"A work or school Google account may have app passwords switched off by its administrator.",
		}
	case "Outlook":
		return []string{
			"Microsoft is turning off password sign-in for some Outlook, Hotmail and Microsoft 365 accounts.",
			"If two-step verification is on, make an app password at https://account.live.com/proofs/AppPassword and use that.",
			"If it is still refused, the account may only allow Microsoft's own sign-in, which this plugin does not support yet.",
		}
	case "iCloud":
		return []string{
			"iCloud needs an app-specific password, not your Apple Account password:",
			"  sign in at https://account.apple.com, open Sign-In and Security > App-Specific Passwords, and make one.",
		}
	case "Yahoo", "AOL":
		return []string{
			provider + " needs an app password, not your normal password. In your account's security settings,",
			"choose \"Generate app password\" (for Yahoo: https://login.yahoo.com/account/security) and use that.",
		}
	case "Fastmail":
		return []string{
			"Fastmail needs an app password with access to mail (IMAP and SMTP):",
			"  Settings > Privacy & Security > Integrations > New app password.",
		}
	}
	lines := []string{
		"Check the address and password. If the account uses two-step verification, the provider usually needs an",
		"\"app password\" made in its security settings instead of your normal password.",
	}
	if cfg.Username == "" {
		lines = append(lines, "If your login name is not the email address, set username in the plugin's settings.")
	}
	return lines
}
