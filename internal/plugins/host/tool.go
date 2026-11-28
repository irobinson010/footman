package host

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/irobinson010/footman/internal/plugins"
)

func goos() string { return runtime.GOOS }

// Limits on what a plugin may put in front of the AI.
const (
	// maxToolName is the longest tool name the AI providers accept.
	maxToolName = 64
	// maxDescription caps a tool description: it goes into the AI's prompt
	// on every request.
	maxDescription = 1000
)

// ToolName is the name the AI sees for a plugin's tool.
func ToolName(plugin, tool string) string { return plugin + "__" + tool }

// pluginTool adapts one plugin tool to plugins.Tool.
type pluginTool struct {
	p      *Plugin
	remote string // the plugin's own name for the tool
	spec   plugins.ToolSpec
}

func (t *pluginTool) Spec() plugins.ToolSpec { return t.spec }

// Run calls the plugin, starting it if needed. Its output is always marked
// untrusted, errors included (ADR-0015).
func (t *pluginTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	return t.p.callTool(ctx, t.remote, args)
}

// agentTools builds the plugins.Tool for each tool the plugin listed.
func (p *Plugin) agentTools() []plugins.Tool {
	var out []plugins.Tool
	for _, mt := range p.tools {
		name := ToolName(p.ID(), mt.Name)
		if len(name) > maxToolName || !validRemoteName(mt.Name) {
			p.logf("ignoring tool %q: the name is not usable (letters, digits, - and _, at most %d characters in all)", mt.Name, maxToolName)
			continue
		}
		decl, _ := p.man.Tool(mt.Name)
		desc := mt.Description
		if desc == "" {
			desc = mt.Title
		}
		if utf8.RuneCountInString(desc) > maxDescription {
			desc = string([]rune(desc)[:maxDescription])
		}
		out = append(out, &pluginTool{p: p, remote: mt.Name, spec: plugins.ToolSpec{
			Name:        name,
			Description: strings.TrimSpace(desc + " (from the " + p.man.Plugin.Name + " plugin)"),
			Schema:      mt.InputSchema,
			Permission:  EffectivePermission(decl.Permission),
			Phrases:     decl.Phrases,
			// Not approved by anyone yet: every call asks (ADR-0053).
			AlwaysConfirm: true,
		}})
	}
	return out
}

func validRemoteName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !ok {
			return false
		}
	}
	return true
}

// EffectivePermission is the level a plugin tool gets from the level its
// manifest declared (0 for none): never below Act. Until P-02 adds install
// approval, nothing vouches that a plugin's own "read" is true, so a plugin
// cannot make its tools run without the Act policy. The full mapping order
// (manifest, user override, MCP annotations) is P-03.
func EffectivePermission(declared plugins.Permission) plugins.Permission {
	if !declared.Valid() || declared < plugins.Act {
		return plugins.Act
	}
	return declared
}

// toResult turns an MCP tool result into a plugins.Result: text parts joined
// by newlines, other parts named, structured content kept as Data, and
// always Untrusted.
func toResult(r callResult, maxBytes int) plugins.Result {
	var parts []string
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "image", "audio":
			parts = append(parts, fmt.Sprintf("[%s omitted: %s]", c.Type, c.MimeType))
		case "resource_link":
			parts = append(parts, fmt.Sprintf("[resource: %s]", c.URI))
		case "resource":
			if c.Resource != nil && c.Resource.Text != "" {
				parts = append(parts, c.Resource.Text)
			} else if c.Resource != nil {
				parts = append(parts, fmt.Sprintf("[resource: %s]", c.Resource.URI))
			}
		default:
			parts = append(parts, fmt.Sprintf("[%s omitted]", c.Type))
		}
	}
	text := strings.Join(parts, "\n")
	if len(text) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + fmt.Sprintf("\n[output cut at %d bytes]", maxBytes)
	}
	return plugins.Result{Text: text, Data: r.StructuredContent, IsError: r.IsError, Untrusted: true}
}
