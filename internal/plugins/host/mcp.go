package host

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// protocolVersion is the MCP revision the host asks for. A plugin may answer
// with an older one from supportedProtocols.
const protocolVersion = "2025-06-18"

var supportedProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// ExtensionVersion is the version of the footman/* extensions this core
// speaks. It is sent in the initialize request under
// capabilities.experimental.footman.
const ExtensionVersion = 1

// serverInfo is what a plugin says about itself in initialize.
type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// handshakeInfo is what the host learns from initialize, kept in the tool
// cache so it is known without starting the plugin.
type handshakeInfo struct {
	// Protocol is the MCP revision the plugin chose.
	Protocol string `json:"protocol"`
	// Footman is the plugin's announced experimental.footman.version, or 0
	// for a plain MCP server.
	Footman int        `json:"footman"`
	Server  serverInfo `json:"server"`
}

// mcpTool is a tool as tools/list returns it. Annotations are kept raw: they
// are hints that the permission mapping (P-03) reads later.
type mcpTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
}

// content is one part of a tools/call result.
type content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
	Resource *struct {
		URI  string `json:"uri"`
		Text string `json:"text,omitempty"`
	} `json:"resource,omitempty"`
}

type callResult struct {
	Content           []content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// handshake runs initialize and sends notifications/initialized.
func handshake(ctx context.Context, c *conn, coreVersion string) (handshakeInfo, error) {
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Experimental map[string]json.RawMessage `json:"experimental"`
		} `json:"capabilities"`
		ServerInfo serverInfo `json:"serverInfo"`
	}
	err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			// Offered to every plugin; a plain MCP server ignores it. The
			// extensions list is empty until P-03 adds footman/confirm and
			// the others, and is where core-mediated capabilities (design
			// §26, ADR-0053) are announced.
			"experimental": map[string]any{"footman": map[string]any{"version": ExtensionVersion, "extensions": []string{}}},
		},
		"clientInfo": map[string]any{"name": "footman", "version": coreVersion},
	}, &res)
	if err != nil {
		return handshakeInfo{}, fmt.Errorf("initialize: %w", err)
	}
	if !slices.Contains(supportedProtocols, res.ProtocolVersion) {
		return handshakeInfo{}, fmt.Errorf("initialize: the plugin speaks MCP %q, which this Footman does not (supported: %s)",
			res.ProtocolVersion, strings.Join(supportedProtocols, ", "))
	}
	info := handshakeInfo{Protocol: res.ProtocolVersion, Server: res.ServerInfo}
	if raw, ok := res.Capabilities.Experimental["footman"]; ok {
		var ext struct {
			Version int `json:"version"`
		}
		// A malformed announcement counts as a plain MCP server.
		if json.Unmarshal(raw, &ext) == nil && ext.Version > 0 {
			info.Footman = ext.Version
		}
	}
	if err := c.notifyPlugin("notifications/initialized", map[string]any{}); err != nil {
		return handshakeInfo{}, fmt.Errorf("initialized: %w", err)
	}
	return info, nil
}

// maxToolPages stops a plugin that never ends its tools/list pagination.
const maxToolPages = 20

// listTools runs tools/list, following the cursor.
func listTools(ctx context.Context, c *conn) ([]mcpTool, error) {
	var all []mcpTool
	cursor := ""
	for range maxToolPages {
		var res struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := c.call(ctx, "tools/list", params, &res); err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return nil, fmt.Errorf("tools/list: more than %d pages", maxToolPages)
}
