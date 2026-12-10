package commands

import "strings"

// secretPrefixes are environment variable prefixes that belong to Footman or
// hold AI provider credentials.
var secretPrefixes = []string{"FOOTMAN_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "GEMINI_", "GOOGLE_API_", "ELEVENLABS_", "AZURE_OPENAI_"}

// secretParts are parts of a variable name that mark a credential.
var secretParts = []string{"API_KEY", "APIKEY", "_TOKEN", "_SECRET", "PASSWORD", "PASSWD"}

// ScrubEnv returns env (KEY=value pairs, as os.Environ gives them) without
// Footman's own variables and anything named like an API key, token, secret
// or password, so a command never sees Footman's secrets.
func ScrubEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if SecretName(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// SecretName reports whether an environment variable is one ScrubEnv drops.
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
	return false
}
