package host

import (
	"encoding/json"

	"github.com/irobinson010/footman/internal/plugins"
)

// Where a tool's permission level came from, for the journal and tests.
const (
	SourceManifest   = "manifest"
	SourceOverride   = "override"
	SourceAnnotation = "annotation"
	SourceDefault    = "default"
)

// annotations are the MCP tool annotations that bear on permission. They are
// hints from the plugin, never trusted beyond the plugin's approval.
type annotations struct {
	ReadOnly    *bool `json:"readOnlyHint"`
	Destructive *bool `json:"destructiveHint"`
	OpenWorld   *bool `json:"openWorldHint"`
}

func parseAnnotations(raw json.RawMessage) annotations {
	var a annotations
	if len(raw) > 0 && json.Unmarshal(raw, &a) != nil {
		return annotations{} // malformed annotations are no annotations
	}
	return a
}

func isTrue(b *bool) bool { return b != nil && *b }

// level maps annotations to a level: destructiveHint to Destructive,
// readOnlyHint to Read, openWorldHint to Outward. Only an explicit true
// counts. A tool that claims both read-only and destructive gets the more
// cautious reading.
func (a annotations) level() (plugins.Permission, bool) {
	switch {
	case isTrue(a.Destructive):
		return plugins.Destructive, true
	case isTrue(a.ReadOnly):
		return plugins.Read, true
	case isTrue(a.OpenWorld):
		return plugins.Outward, true
	}
	return 0, false
}

// MapInput is what decides one tool's level.
type MapInput struct {
	// Declared is the level in the manifest's [[tools]] entry, or 0 for none.
	Declared plugins.Permission
	// Override is the user's own level for this tool, or 0 for none.
	Override plugins.Permission
	// Annotations is the raw MCP annotations object, or nil.
	Annotations json.RawMessage
	// Approved is true for a plugin whose install approval matches what is
	// on disk (ADR-0056, ADR-0058). Only then is a plugin's own "read"
	// believed: anything else is floored at Act.
	Approved bool
}

// MapPermission is the level a plugin tool gets and where it came from
// (design §26): the manifest, then the user's override, then the MCP
// annotations, else Act. A plugin nobody approved is never below Act, so a
// development plugin's "read" still asks under the Act policy (ADR-0053).
func MapPermission(in MapInput) (plugins.Permission, string) {
	level, source := plugins.Act, SourceDefault
	switch {
	case in.Declared.Valid():
		level, source = in.Declared, SourceManifest
	case in.Override.Valid():
		level, source = in.Override, SourceOverride
	default:
		if l, ok := parseAnnotations(in.Annotations).level(); ok {
			level, source = l, SourceAnnotation
		}
	}
	if !in.Approved && level < plugins.Act {
		level = plugins.Act
	}
	return level, source
}
