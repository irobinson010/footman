// Package manifest parses and validates a plugin's footman.toml (design §26,
// ADR-0053). Parsing is strict: an unknown key, a bad value or an invalid
// permission level is an error that names the line.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/irobinson010/footman/internal/plugins"
)

// FileName is the manifest's name inside the plugin folder.
const FileName = "footman.toml"

// DefaultIdleTimeout is used when [run].idle_timeout is not set.
const DefaultIdleTimeout = 5 * time.Minute

// Duration is a time.Duration that reads "5m", "30s" and so on from TOML.
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q (want a value like \"30s\" or \"5m\")", b)
	}
	if v < 0 {
		return fmt.Errorf("duration %q is negative", b)
	}
	*d = Duration(v)
	return nil
}

// Manifest is a parsed footman.toml.
type Manifest struct {
	Plugin      Plugin               `toml:"plugin"`
	Run         Run                  `toml:"run"`
	Permissions Permissions          `toml:"permissions"`
	Config      map[string]ConfigKey `toml:"config"`
	Tools       []Tool               `toml:"tools"`
}

// Plugin identifies the plugin.
type Plugin struct {
	// ID is unique and lowercase: letters, digits and hyphens.
	ID          string `toml:"id"`
	Name        string `toml:"name"`
	Version     string `toml:"version"`
	Description string `toml:"description"`
	License     string `toml:"license"`
	// Footman is the range of core versions the plugin works with, such as
	// ">=0.1" or ">=0.2, <1.0".
	Footman string `toml:"footman"`
}

// Run says how to start the plugin.
type Run struct {
	// Command is the program and its arguments. A first element that is a
	// relative path (it contains a slash) is resolved against the plugin
	// folder; a bare name such as "uvx" is looked up on PATH.
	Command []string `toml:"command"`
	// IdleTimeout stops the plugin after this long with no calls (default
	// DefaultIdleTimeout).
	IdleTimeout Duration `toml:"idle_timeout"`
	// Platforms limits the operating systems (GOOS names); empty means all.
	Platforms []string `toml:"platforms"`
}

// Permissions are what the plugin asks for. The host does not grant or
// enforce them yet (install, approval and the sandbox are P-02).
type Permissions struct {
	Network    []string   `toml:"network"`
	Filesystem Filesystem `toml:"filesystem"`
	Desktop    bool       `toml:"desktop"`
	Events     bool       `toml:"events"`
	// Sandbox is "auto" (default), "always" or "never".
	Sandbox string `toml:"sandbox"`
}

// Filesystem lists the folders the plugin may read and write.
type Filesystem struct {
	Read  []string `toml:"read"`
	Write []string `toml:"write"`
}

// ConfigKey is one entry of the [config] schema.
type ConfigKey struct {
	// Type is "string", "secret", "bool", "int", "float" or "string-list".
	Type        string `toml:"type"`
	Required    bool   `toml:"required"`
	Description string `toml:"description"`
	Default     any    `toml:"default"`
}

// Tool is per-tool metadata from a [[tools]] entry. It is optional for MCP
// servers: a tool the server lists with no entry gets defaults.
type Tool struct {
	Name string `toml:"name"`
	// Permission is the declared level; zero means not declared.
	Permission plugins.Permission `toml:"permission"`
	// Phrases are simple-tier fast-path triggers, such as "render {book}".
	Phrases []string `toml:"phrases"`
}

var (
	idRe       = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	toolNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
	configRe   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	platformOK = []string{"linux", "darwin", "windows"}
	configType = []string{"string", "secret", "bool", "int", "float", "string-list"}
	sandboxOK  = []string{"auto", "always", "never"}
)

// Error is a manifest problem. Line is 0 when it is not tied to one line.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", FileName, e.Line, e.Msg)
	}
	return FileName + ": " + e.Msg
}

// Parse parses and validates the text of a footman.toml.
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	dec := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) && len(strict.Errors) > 0 {
			de := strict.Errors[0]
			line, _ := de.Position()
			return nil, &Error{Line: line, Msg: "unknown key " + strings.Join(de.Key(), ".")}
		}
		var de *toml.DecodeError
		if errors.As(err, &de) {
			line, _ := de.Position()
			return nil, &Error{Line: line, Msg: strings.TrimPrefix(de.Error(), "toml: ")}
		}
		return nil, &Error{Msg: err.Error()}
	}
	if err := m.validate(data); err != nil {
		return nil, err
	}
	return &m, nil
}

// Load reads and parses dir/footman.toml. It also returns the raw bytes,
// which the host hashes to key its tool cache.
func Load(dir string) (*Manifest, []byte, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return nil, nil, fmt.Errorf("read manifest: %w", err)
	}
	m, err := Parse(data)
	if err != nil {
		return nil, data, err
	}
	return m, data, nil
}

func (m *Manifest) validate(src []byte) error {
	fail := func(key, format string, args ...any) error {
		return &Error{Line: lineOf(src, key), Msg: fmt.Sprintf(format, args...)}
	}
	p := m.Plugin
	if !idRe.MatchString(p.ID) || len(p.ID) > 32 {
		return fail("id", "[plugin].id %q must be lowercase letters, digits and hyphens, starting with a letter (at most 32)", p.ID)
	}
	if strings.TrimSpace(p.Version) == "" {
		return fail("version", "[plugin].version is required")
	}
	if strings.TrimSpace(p.Name) == "" {
		m.Plugin.Name = p.ID
	}
	if p.Footman != "" {
		if _, err := ParseRange(p.Footman); err != nil {
			return fail("footman", "[plugin].footman: %v", err)
		}
	}
	if len(m.Run.Command) == 0 || strings.TrimSpace(m.Run.Command[0]) == "" {
		return fail("command", "[run].command is required")
	}
	if c := m.Run.Command[0]; strings.ContainsAny(c, `/\`) && !filepath.IsAbs(c) {
		clean := filepath.Clean(filepath.FromSlash(c))
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fail("command", "[run].command %q leaves the plugin folder", c)
		}
	}
	if m.Run.IdleTimeout == 0 {
		m.Run.IdleTimeout = Duration(DefaultIdleTimeout)
	}
	for _, pl := range m.Run.Platforms {
		if !slices.Contains(platformOK, pl) {
			return fail("platforms", "[run].platforms: unknown platform %q (want linux, darwin or windows)", pl)
		}
	}
	if m.Permissions.Sandbox == "" {
		m.Permissions.Sandbox = "auto"
	}
	if !slices.Contains(sandboxOK, m.Permissions.Sandbox) {
		return fail("sandbox", "[permissions].sandbox %q must be auto, always or never", m.Permissions.Sandbox)
	}
	for _, h := range m.Permissions.Network {
		if strings.TrimSpace(h) == "" || strings.ContainsAny(h, " \t/") {
			return fail("network", "[permissions].network: %q is not a host, host:port or \"any\"", h)
		}
	}
	for name, k := range m.Config {
		if !configRe.MatchString(name) {
			return fail(name, "[config].%s: the key must be lowercase letters, digits and underscores", name)
		}
		if !slices.Contains(configType, k.Type) {
			return fail(name, "[config].%s: unknown type %q (want %s)", name, k.Type, strings.Join(configType, ", "))
		}
		if k.Default != nil && !defaultFits(k.Type, k.Default) {
			return fail(name, "[config].%s: default does not match type %q", name, k.Type)
		}
		if k.Type == "secret" && k.Default != nil {
			return fail(name, "[config].%s: a secret cannot have a default", name)
		}
	}
	seen := map[string]bool{}
	for _, t := range m.Tools {
		if !toolNameRe.MatchString(t.Name) {
			return fail(t.Name, "[[tools]] name %q must be 1 to 48 letters, digits, underscores or hyphens", t.Name)
		}
		if seen[t.Name] {
			return fail(t.Name, "[[tools]] name %q is listed twice", t.Name)
		}
		seen[t.Name] = true
		for _, ph := range t.Phrases {
			if strings.TrimSpace(ph) == "" {
				return fail(t.Name, "[[tools]] %s has an empty phrase", t.Name)
			}
		}
	}
	return nil
}

func defaultFits(typ string, v any) bool {
	switch typ {
	case "string", "secret":
		_, ok := v.(string)
		return ok
	case "bool":
		_, ok := v.(bool)
		return ok
	case "int":
		_, ok := v.(int64)
		return ok
	case "float":
		switch v.(type) {
		case float64, int64:
			return true
		}
		return false
	case "string-list":
		l, ok := v.([]any)
		if !ok {
			return false
		}
		for _, x := range l {
			if _, ok := x.(string); !ok {
				return false
			}
		}
		return true
	}
	return false
}

// lineOf returns the 1-based line of the first line that mentions key, as a
// TOML key or a quoted value, or 0. It only points the error message at the
// right place; it never decides anything.
func lineOf(src []byte, key string) int {
	if key == "" {
		return 0
	}
	for i, l := range strings.Split(string(src), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, key+" ") || strings.HasPrefix(t, key+"=") || strings.Contains(t, `"`+key+`"`) {
			return i + 1
		}
	}
	return 0
}

// SupportsPlatform reports whether the plugin runs on goos (the runtime's
// GOOS when goos is empty).
func (m *Manifest) SupportsPlatform(goos string) bool {
	if goos == "" {
		goos = runtime.GOOS
	}
	return len(m.Run.Platforms) == 0 || slices.Contains(m.Run.Platforms, goos)
}

// Tool returns the [[tools]] entry named name.
func (m *Manifest) Tool(name string) (Tool, bool) {
	for _, t := range m.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// Range is a parsed [plugin].footman constraint.
type Range struct{ terms []term }

type term struct {
	op string
	v  [3]int
}

// ParseRange parses constraints such as ">=0.1" or ">=0.2, <1.0". Operators
// are >=, >, <=, < and =; a bare version means =.
func ParseRange(s string) (Range, error) {
	var r Range
	for _, f := range strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == ' ' }) {
		op := "="
		for _, o := range []string{">=", "<=", ">", "<", "="} {
			if strings.HasPrefix(f, o) {
				op, f = o, strings.TrimPrefix(f, o)
				break
			}
		}
		v, ok := parseVersion(f)
		if !ok {
			return Range{}, fmt.Errorf("invalid version constraint %q", s)
		}
		r.terms = append(r.terms, term{op, v})
	}
	if len(r.terms) == 0 {
		return Range{}, fmt.Errorf("empty version constraint")
	}
	return r, nil
}

// Contains reports whether the core version v satisfies the range. A version
// that does not parse (a development build) satisfies every range.
func (r Range) Contains(v string) bool {
	cv, ok := parseVersion(v)
	if !ok {
		return true
	}
	for _, t := range r.terms {
		c := slices.Compare(cv[:], t.v[:])
		var okTerm bool
		switch t.op {
		case ">=":
			okTerm = c >= 0
		case ">":
			okTerm = c > 0
		case "<=":
			okTerm = c <= 0
		case "<":
			okTerm = c < 0
		default:
			okTerm = c == 0
		}
		if !okTerm {
			return false
		}
	}
	return true
}

// parseVersion reads "1", "1.2" or "v1.2.3" (anything after a "-" or "+" is
// ignored) into major, minor, patch.
func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if s == "" || len(parts) > 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
