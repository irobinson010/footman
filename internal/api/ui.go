package api

import (
	"context"
	"encoding/json"
	"errors"
)

// UILinker makes the one-time link that opens the local settings page signed
// in (ADR-0072). The webui server implements it.
type UILinker interface {
	// Link returns the page's address for a section ("" for the first),
	// with a login code that works once, briefly.
	Link(section string) (string, error)
}

// UILinkParams are the params of ui.link.
type UILinkParams struct {
	// Section is "status", "plugins", "permissions", "settings" or
	// "actions"; empty opens the first.
	Section string `json:"section,omitempty"`
}

// UILinkResult is the result of ui.link.
type UILinkResult struct {
	// URL is the settings page on 127.0.0.1 with a one-time login code in
	// its fragment. Open it in a browser on this computer; do not share it.
	URL string `json:"url"`
}

func (m *methods) uiLink(ctx context.Context, c *Conn, params json.RawMessage) (any, error) {
	var p UILinkParams
	if err := DecodeParams(params, &p); err != nil {
		return nil, err
	}
	if m.d.UI == nil {
		return nil, Errorf(CodeUnavailable, "the settings page is off (set ui.web to true and restart Footman)")
	}
	u, err := m.d.UI.Link(p.Section)
	if err != nil {
		var ae *Error
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, Errorf(CodeFailed, "%v", err)
	}
	return UILinkResult{URL: u}, nil
}
