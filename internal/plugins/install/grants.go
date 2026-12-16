package install

import (
	"path"
	"strings"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// riskyPlace is a path whose grant amounts to no sandbox (ADR-0080): a
// plugin that may use it can reach the owner's keys, or programs outside the
// sandbox, through it. Its parts are matched one by one with path.Match, so
// "*" stands for one part (a user id or name); a first part "~" is the
// owner's home folder.
type riskyPlace struct {
	parts []string
	// what is the place, for "<grant> holds <what>".
	what string
	// inside: a grant of something inside the place is risky too.
	inside bool
	// write: only a write grant is risky (a place whose files the owner's
	// own session runs, so writing one runs code outside the sandbox).
	write bool
}

// homeRisks are the places in a home folder, as parts under it.
var homeRisks = []struct {
	rel   string
	what  string
	write bool
}{
	{"", "your whole home folder", false},
	{".ssh", "your SSH keys", false},
	{".gnupg", "your GnuPG keys", false},
	{".local/share/keyrings", "your saved passwords (the keyring folders)", false},
	{".local/share/kwalletd", "your saved passwords (the keyring folders)", false},
	{".password-store", "your saved passwords (the keyring folders)", false},
	// Files the owner's session runs: a plugin that may write one runs
	// code outside the sandbox at the next login or shell.
	{".config/autostart", "programs your desktop starts when you log in", true},
	{".config/systemd", "services your session runs", true},
	{".config/environment.d", "your session's environment, which can make it run other programs", true},
	{".local/bin", "programs your shell runs by name", true},
	{"bin", "programs your shell runs by name", true},
	{".profile", "your login settings, which your shell runs", true},
	{".bash_profile", "your login settings, which your shell runs", true},
	{".bash_login", "your login settings, which your shell runs", true},
	{".bashrc", "your shell settings, which your shell runs", true},
	{".zshrc", "your shell settings, which your shell runs", true},
	{".zprofile", "your login settings, which your shell runs", true},
	{".zshenv", "your shell settings, which your shell runs", true},
	{".config/fish", "your shell settings, which your shell runs", true},
	{".xprofile", "your login settings, which your desktop runs", true},
	{".xsessionrc", "your login settings, which your desktop runs", true},
}

// riskyPlaces lists every risky place: the ones in a home folder, written
// as ~/..., /home/<name>/..., /var/home/<name>/... and /root/..., then the
// session's sockets.
var riskyPlaces = func() []riskyPlace {
	var out []riskyPlace
	for _, h := range homeRisks {
		var rel []string
		if h.rel != "" {
			rel = strings.Split(h.rel, "/")
		}
		inside := h.rel != ""
		for _, home := range [][]string{{"~"}, {"home", "*"}, {"var", "home", "*"}, {"root"}} {
			parts := append(append([]string{}, home...), rel...)
			out = append(out, riskyPlace{parts: parts, what: h.what, inside: inside, write: h.write})
		}
	}
	return append(out,
		riskyPlace{parts: []string{"run", "user", "*"}, inside: true,
			what: "your session's sockets (D-Bus, the keyring, ssh-agent), through which a program can run commands and use your keys outside the sandbox"},
		riskyPlace{parts: []string{"tmp"},
			what: "the temporary folder every program shares, with your display's and ssh-agent's sockets"},
		riskyPlace{parts: []string{"tmp", ".X11-unix"}, inside: true,
			what: "your display's sockets, through which a program can read and type into your windows"},
		riskyPlace{parts: []string{"tmp", "ssh-*"}, inside: true,
			what: "ssh-agent's socket, which signs with your SSH keys"},
	)
}()

// grantParts splits a [permissions.filesystem] entry into its parts: "~"
// first for one in the home folder, none for "/".
func grantParts(p string) []string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		rest := strings.Trim(path.Clean("/"+strings.TrimPrefix(p, "~")), "/")
		if rest == "" {
			return []string{"~"}
		}
		return append([]string{"~"}, strings.Split(rest, "/")...)
	}
	rest := strings.Trim(path.Clean("/"+p), "/")
	if rest == "" {
		return nil
	}
	return strings.Split(rest, "/")
}

// matchParts says whether the first len(pattern) parts of parts match
// pattern.
func matchParts(pattern, parts []string) bool {
	if len(parts) < len(pattern) {
		return false
	}
	for i, pat := range pattern {
		if ok, _ := path.Match(pat, parts[i]); !ok {
			return false
		}
	}
	return true
}

// grantRisk says in words why granting p (for writing when write is set)
// amounts to no sandbox, or "" when it does not, as far as the path alone
// tells.
func grantRisk(p string, write bool) string {
	g := grantParts(p)
	if len(g) == 0 {
		return p + " is the whole computer"
	}
	var holds []string
	seen := map[string]bool{}
	for _, r := range riskyPlaces {
		if r.write && !write {
			continue
		}
		switch {
		case len(g) == len(r.parts) && matchParts(r.parts, g):
			// The grant is the place itself.
			if strings.HasPrefix(r.what, "the ") || strings.HasPrefix(r.what, "your whole") {
				return p + " is " + r.what
			}
			return p + " holds " + r.what
		case len(g) < len(r.parts) && matchParts(g, r.parts):
			// The grant is a folder that holds the place.
			if !seen[r.what] {
				seen[r.what] = true
				holds = append(holds, r.what)
			}
		case r.inside && matchParts(r.parts, g):
			return p + " is part of " + r.what
		}
	}
	if seen[homeRisks[0].what] {
		holds = []string{homeRisks[0].what} // the rest is in it
	}
	if len(holds) == 0 {
		return ""
	}
	return p + " holds " + strings.Join(holds, ", and ")
}

// riskyGrants lists, one line each, the filesystem grants of fs that amount
// to no sandbox.
func riskyGrants(fs manifest.Filesystem) []string {
	var out []string
	seen := map[string]bool{}
	writes := map[string]bool{}
	for _, p := range fs.Write {
		writes[p] = true
	}
	for _, p := range append(append([]string{}, fs.Read...), fs.Write...) {
		if seen[p] {
			continue
		}
		seen[p] = true
		if why := grantRisk(p, writes[p]); why != "" {
			out = append(out, why)
		}
	}
	return out
}
