package commands

import (
	"regexp"
	"strings"
)

// secretPrefixes are environment variable prefixes that belong to Footman or
// hold AI provider credentials.
var secretPrefixes = []string{"FOOTMAN_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "GEMINI_", "GOOGLE_API_", "ELEVENLABS_", "AZURE_OPENAI_"}

// secretParts are parts of a variable name that mark a credential.
var secretParts = []string{"API_KEY", "APIKEY", "_TOKEN", "_SECRET", "PASSWORD", "PASSWD", "PASSPHRASE", "CREDENTIAL", "_KEY_", "PRIVATE_KEY"}

// secretSuffixes are endings of a variable name that mark a credential
// (OPENROUTER_KEY, GITHUB_PAT, NPM_AUTH, SMTP_PASS).
var secretSuffixes = []string{"_KEY", "_PAT", "_AUTH", "_PASS", "_PWD", "_CREDS"}

// urlUserinfo matches an address with a user name or password in it, such
// as postgres://user:secret@host/db.
var urlUserinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s@]+@`)

// ScrubEnv returns env (KEY=value pairs, as os.Environ gives them) without
// Footman's own variables, anything named like an API key, token, secret,
// password or credential, and any variable whose value is an address with a
// password in it (DATABASE_URL=postgres://user:secret@host), so a command
// never sees Footman's secrets.
func ScrubEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if SecretName(name) || urlUserinfo.MatchString(value) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// SecretName reports whether an environment variable is one ScrubEnv drops
// by its name.
func SecretName(name string) bool {
	up := strings.ToUpper(name)
	for _, p := range secretPrefixes {
		if strings.HasPrefix(up, p) {
			return true
		}
	}
	for _, p := range secretParts {
		if strings.Contains(up, p) || strings.HasPrefix(up, strings.TrimPrefix(p, "_")) {
			return true
		}
	}
	for _, s := range secretSuffixes {
		if strings.HasSuffix(up, s) {
			return true
		}
	}
	return false
}
