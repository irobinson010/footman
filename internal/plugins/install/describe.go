package install

import (
	"fmt"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// levelWords says what a permission level means, in plain words.
var levelWords = map[plugins.Permission]string{
	plugins.Read:        "only looks, changes nothing",
	plugins.Act:         "changes things on this computer",
	plugins.Destructive: "can delete or overwrite things",
	plugins.Outward:     "sends something out of your computer for you",
}

// Describe is what the user is shown before approving: what the plugin is
// and what it asks for, in plain words, one line each. The same lines are
// kept in the install record as the approval's summary.
func Describe(man *manifest.Manifest, goos, goarch string) []string {
	p := man.Plugin
	var l []string
	add := func(format string, args ...any) { l = append(l, fmt.Sprintf(format, args...)) }

	add("%s %s", p.Name, p.Version)
	if p.Description != "" {
		add("%s", p.Description)
	}
	add("")
	add("If you install it:")

	if len(man.Permissions.Network) == 0 {
		add("  - It does not connect to the internet.")
	} else if hasAny(man.Permissions.Network) {
		add("  - It can connect to any address on the internet, not a fixed list. (A mail plugin, for example, connects to whichever mail servers your address uses.)")
	} else {
		add("  - It connects to the internet, only to: %s.", strings.Join(man.Permissions.Network, ", "))
	}
	fs := man.Permissions.Filesystem
	switch {
	case len(fs.Read) == 0 && len(fs.Write) == 0:
		add("  - It uses its own private folder, and no other files.")
	default:
		add("  - It uses its own private folder, and also:")
		if len(fs.Read) > 0 {
			add("      reads files in %s", strings.Join(fs.Read, ", "))
		}
		if len(fs.Write) > 0 {
			add("      writes files in %s", strings.Join(fs.Write, ", "))
		}
	}
	if risky := riskyGrants(fs); len(risky) > 0 {
		add("  - Be careful: with these, Footman's sandbox does little to hold the plugin back, so approve them only if you trust it as much as a program you run yourself:")
		for _, r := range risky {
			add("      %s.", r)
		}
	}
	if man.Permissions.Desktop {
		add("  - It asks for desktop access (typing for you, reading your windows and clipboard). Footman does not grant that yet, so this has no effect.")
	}
	if man.Permissions.Events {
		add("  - It can listen to what Footman is doing.")
	}
	if n := man.Permissions.Notifications; len(n) > 0 {
		add("  - It can read the notifications Footman keeps from %s, text included, while message announcements are on.", strings.Join(n, ", "))
	}
	if h := man.Permissions.OpenURLs; len(h) > 0 {
		add("  - It can open pages on %s in your browser, only while one of its tools that changes things is running.", strings.Join(h, ", "))
	}
	if keys := man.PluginKeptKeys(); len(keys) > 0 {
		add("  - It keeps its own sign-in (%s) in your keychain, and can renew it there.", strings.Join(keys, ", "))
	}
	if man.Permissions.Sandbox == "never" {
		add("  - It asks to run outside Footman's sandbox, with your full rights. Footman runs it only once you add it to plugin_host.unsandboxed.")
	}
	if man.Permissions.ListedToolsOnly {
		add("  - Only the tools listed below reach Footman; any tool it adds later is left out until you install it again.")
	}
	if man.Run.Background {
		add("  - It keeps running in the background while Footman runs, so it can tell you when something happens.")
	}
	for _, r := range man.Requires {
		what := r.Name
		if r.Description != "" {
			what += " (" + r.Description + ")"
		}
		if s, ok := r.SourceFor(goos, goarch); ok {
			add("  - It needs the program %s. If you do not have it, Footman downloads it from %s into the plugin's own folder.", what, hostOf(s.URL))
		} else {
			add("  - It needs the program %s. Footman cannot fetch it for %s/%s, so it must be installed already.", what, goos, goarch)
		}
	}
	if keys := askedKeys(man); len(keys) > 0 {
		add("  - It will ask you for: %s.", strings.Join(keys, ", "))
	}
	if len(man.Setup.Command) > 0 {
		if man.Setup.Description != "" {
			add("  - Then it runs a setup step in this window: %s", sentence(man.Setup.Description))
		} else {
			add("  - Then it runs a setup step in this window.")
		}
	}
	if len(man.Tools) > 0 {
		add("  - It gives Footman these tools:")
		for _, t := range man.Tools {
			lvl := "changes things on this computer (not declared, so Footman assumes this)"
			if t.Permission.Valid() {
				lvl = levelWords[t.Permission]
			}
			add("      %s: %s", t.Name, lvl)
		}
	}
	add("  - Tools that only look run without asking. Footman asks before the others, as it does for its own tools, and always reads a message back before sending it.")
	return l
}

// withSource puts the lines that say where a plugin comes from (ADR-0084)
// first under "If you install it:".
func withSource(summary, lines []string) []string {
	if len(lines) == 0 {
		return summary
	}
	for k, l := range summary {
		if l == "If you install it:" {
			out := append(slices.Clone(summary[:k+1]), lines...)
			return append(out, summary[k+1:]...)
		}
	}
	return append(slices.Clone(summary), lines...)
}

func hasAny(hosts []string) bool {
	for _, h := range hosts {
		if h == "any" {
			return true
		}
	}
	return false
}

func hostOf(url string) string {
	u := strings.TrimPrefix(url, "https://")
	if i := strings.IndexAny(u, "/?#"); i >= 0 {
		u = u[:i]
	}
	return u
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func askedKeys(man *manifest.Manifest) []string {
	var out []string
	for _, k := range man.AskedKeys() {
		spec := man.Config[k]
		label := firstNonEmpty(spec.Prompt, spec.Description, k)
		if spec.Type == "secret" {
			label += " (kept in your OS keychain)"
		}
		out = append(out, label)
	}
	return out
}
