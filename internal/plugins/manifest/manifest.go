// Package manifest parses and validates a plugin's footman.toml (design §26,
// ADR-0053). Parsing is strict: an unknown key, a bad value or an invalid
// permission level is an error that names the line.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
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
	Requires    []Requirement        `toml:"requires"`
	Setup       Setup                `toml:"setup"`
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
	// Background starts the plugin when Footman loads it and keeps it
	// running (restarted after a crash, never stopped for being idle), so it
	// can watch something and announce it with footman/notify. The host
	// honours it only for an approved plugin (ADR-0075); IdleTimeout does
	// not apply while it holds.
	Background bool `toml:"background"`
}

// Permissions are what the plugin asks for; the user approves them at
// install. On Linux the sandbox enforces Network (on or off) and Filesystem
// (ADR-0080).
type Permissions struct {
	Network    []string   `toml:"network"`
	Filesystem Filesystem `toml:"filesystem"`
	Desktop    bool       `toml:"desktop"`
	Events     bool       `toml:"events"`
	// Sandbox is "auto" (default), "always" or "never" (ADR-0080): always
	// means the plugin must not run without the sandbox; never asks to run
	// outside it, which only the owner can allow.
	Sandbox string `toml:"sandbox"`
	// ListedToolsOnly offers the AI only the tools with a [[tools]] entry:
	// one the server lists later is left out, so it cannot arrive at a level
	// nobody approved. Footman sets it in the manifests it makes for
	// existing MCP servers (ADR-0084).
	ListedToolsOnly bool `toml:"listed_tools_only"`
	// Notifications names the sources of the notification inbox (ADR-0054)
	// the plugin may read with footman/notifications.list, such as "Teams".
	// Empty means none (ADR-0087).
	Notifications []string `toml:"notifications"`
	// OpenURLs names the hosts whose https addresses the plugin may ask the
	// core to open in the browser with footman/open_url, during one of its
	// own tool calls at Act or above. A host covers its subdomains. Empty
	// means none (ADR-0087).
	OpenURLs []string `toml:"open_urls"`
}

// Filesystem lists the folders the plugin may read and write, besides its
// own. Each is "~/..." (the owner's home folder) or an absolute path; see
// CheckPath.
type Filesystem struct {
	Read  []string `toml:"read"`
	Write []string `toml:"write"`
}

// ConfigKey is one entry of the [config] schema.
type ConfigKey struct {
	// Type is "string", "secret", "bool", "int", "float" or "string-list".
	Type     string `toml:"type"`
	Required bool   `toml:"required"`
	// Description says what the key is, for settings screens and docs.
	Description string `toml:"description"`
	// Prompt is the question `footman plugin setup` asks in the terminal,
	// such as "Your mail server". It falls back to Description, then to the
	// key name.
	Prompt  string `toml:"prompt"`
	Default any    `toml:"default"`
	// Offer makes the install flow ask for a key that is not required.
	// The answer may be empty, which leaves the key unset.
	Offer bool `toml:"offer"`
	// Needs names another key of the same plugin. The install flow asks
	// for this key only once that key has a value, and then the answer is
	// required. It lets a plugin offer an optional group (a second
	// account: a name, then its address and password) without asking
	// for the rest when the first is skipped. It implies Offer.
	Needs string `toml:"needs"`
}

// Asked reports whether the install flow and the settings page ask for the
// key.
func (k ConfigKey) Asked() bool { return k.Required || k.Offer || k.Needs != "" }

// PluginKept reports whether the key is a secret the plugin keeps itself,
// such as a sign-in's refresh token: a secret nobody is asked for. Only such
// a key may be written with footman/secrets.set (ADR-0087).
func (k ConfigKey) PluginKept() bool { return k.Type == "secret" && !k.Asked() }

// PluginKeptKeys lists the keys PluginKept accepts, sorted.
func (m *Manifest) PluginKeptKeys() []string {
	var out []string
	for name, k := range m.Config {
		if k.PluginKept() {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// AskedKeys lists the keys the install flow asks for, in the order it asks:
// the required ones first, then the offered ones, each key followed by the
// keys that need it. Names are sorted within those groups.
func (m *Manifest) AskedKeys() []string {
	var names []string
	for k := range m.Config {
		names = append(names, k)
	}
	slices.Sort(names)
	var out []string
	add := func(first bool) {
		var visit func(k string)
		visit = func(k string) {
			out = append(out, k)
			for _, d := range names {
				if m.Config[d].Needs == k && m.Config[d].Asked() {
					visit(d)
				}
			}
		}
		for _, k := range names {
			spec := m.Config[k]
			if !spec.Asked() || spec.Needs != "" || spec.Required != first {
				continue
			}
			visit(k)
		}
	}
	add(true)
	add(false)
	return out
}

// Requirement is an external program the plugin needs (ADR-0056).
// `footman plugin install` looks for it, and fetches it into the plugin's
// own deps folder when it is missing.
type Requirement struct {
	// Name is the program's file name, such as "signal-cli". It is what the
	// plugin runs, and the name it gets inside the deps folder.
	Name        string `toml:"name"`
	Description string `toml:"description"`
	// Check says how to tell the program is there and new enough.
	Check Check `toml:"check"`
	// Install lists where to get the program, one entry per platform.
	Install []Source `toml:"install"`
}

// Check runs the program to see whether it works.
type Check struct {
	// Command is the program and its arguments, such as
	// ["signal-cli", "--version"]. The first element must be the
	// requirement's name.
	Command []string `toml:"command"`
	// VersionRegex finds the version in the command's output. It needs one
	// capture group, such as `signal-cli (\d+\.\d+\.\d+)`.
	VersionRegex string `toml:"version_regex"`
	// MinVersion is the oldest version that is good enough, such as
	// "0.13.0". It needs VersionRegex.
	MinVersion string `toml:"min_version"`
}

// Source is one downloadable build of a requirement.
type Source struct {
	// OS and Arch are GOOS and GOARCH names ("linux", "amd64").
	OS   string `toml:"os"`
	Arch string `toml:"arch"`
	// URL must be https. SHA256 is the hash of the file at URL, as 64
	// lowercase hex digits; nothing is kept that does not match.
	URL    string `toml:"url"`
	SHA256 string `toml:"sha256"`
	// Format is "tar.gz", "zip" or "binary" (the download is the program).
	// It is worked out from the URL's ending when left out.
	Format string `toml:"format"`
	// Binary is the program's path inside the archive. It is not used for
	// the "binary" format.
	Binary string `toml:"binary"`
}

// Setup is an interactive step the plugin owns, such as linking an account.
// It runs in the user's terminal during `footman plugin install` and
// `footman plugin setup`.
type Setup struct {
	// Command is the program and arguments; the first element follows the
	// same rules as [run].command. Exit 0 means done.
	Command []string `toml:"command"`
	// Description is one plain sentence about what the step does.
	Description string `toml:"description"`
}

// Tool is per-tool metadata from a [[tools]] entry. It is optional for MCP
// servers: a tool the server lists with no entry gets defaults.
type Tool struct {
	Name string `toml:"name"`
	// Permission is the declared level; zero means not declared.
	Permission plugins.Permission `toml:"permission"`
	// Phrases are simple-tier fast-path triggers, such as "render {book}".
	Phrases []string `toml:"phrases"`
	// WebSearch marks a tool that searches or reads the web. The core
	// leaves it out while the AI provider searches the web itself
	// (ADR-0044), so a model never gets two ways to search (ADR-0078).
	WebSearch bool `toml:"web_search"`
}

var (
	idRe       = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	toolNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
	configRe   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// sourceRe is a notification source name, such as "Teams" (ADR-0054).
	sourceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .-]{0,39}$`)
	// openHostRe is a lowercase host name for [permissions].open_urls.
	openHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	platformOK = []string{"linux", "darwin", "windows"}
	configType = []string{"string", "secret", "bool", "int", "float", "string-list"}
	sandboxOK  = []string{"auto", "always", "never"}
	archOK     = []string{"amd64", "arm64"}
	formatOK   = []string{"tar.gz", "zip", "binary"}
	reqNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	sha256Re   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ReservedConfig are the keys of [plugins.<id>] that belong to Footman, not
// the plugin: whether it is switched on, and the user's own policy for its
// tools (ADR-0081). A manifest may not declare them, so a plugin is never
// handed them and cannot shape them.
var ReservedConfig = []string{"enabled", "permissions"}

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
	for _, src := range m.Permissions.Notifications {
		if !sourceRe.MatchString(src) {
			return fail("notifications", "[permissions].notifications: %q is not a source name such as \"Teams\" (letters, digits, spaces, dots and hyphens, at most 40)", src)
		}
	}
	for _, h := range m.Permissions.OpenURLs {
		if !openHostRe.MatchString(h) || !strings.Contains(h, ".") {
			return fail("open_urls", "[permissions].open_urls: %q is not a host name such as \"teams.microsoft.com\"", h)
		}
	}
	for _, list := range []struct {
		key   string
		paths []string
	}{{"read", m.Permissions.Filesystem.Read}, {"write", m.Permissions.Filesystem.Write}} {
		for _, p := range list.paths {
			if err := CheckPath(p); err != nil {
				return fail(list.key, "[permissions.filesystem].%s: %v", list.key, err)
			}
		}
	}
	for name, k := range m.Config {
		if !configRe.MatchString(name) {
			return fail(name, "[config].%s: the key must be lowercase letters, digits and underscores", name)
		}
		if slices.Contains(ReservedConfig, name) {
			return fail(name, "[config].%s: the name is Footman's own (whether the plugin is on, and your policy for its tools); choose another", name)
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
		if k.Needs != "" {
			gate, found := m.Config[k.Needs]
			switch {
			case !found || k.Needs == name:
				return fail(name, "[config].%s: needs %q, which is not another key of [config]", name, k.Needs)
			case gate.Needs != "":
				return fail(name, "[config].%s: needs %q, which itself needs another key (one level only)", name, k.Needs)
			case gate.Type == "secret" || gate.Required:
				return fail(name, "[config].%s: needs %q, which must be an optional, non-secret key", name, k.Needs)
			case k.Required:
				return fail(name, "[config].%s: a key that needs another cannot also be required", name)
			}
		}
	}
	if err := m.validateRequires(fail); err != nil {
		return err
	}
	if err := m.validateSetup(fail); err != nil {
		return err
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

type failFunc func(key, format string, args ...any) error

func (m *Manifest) validateRequires(fail failFunc) error {
	names := map[string]bool{}
	for _, r := range m.Requires {
		if !reqNameRe.MatchString(r.Name) {
			return fail("name", "[[requires]] name %q must be a program file name (letters, digits, . _ + -)", r.Name)
		}
		if names[r.Name] {
			return fail(r.Name, "[[requires]] %s is listed twice", r.Name)
		}
		names[r.Name] = true
		c := r.Check
		if len(c.Command) == 0 || c.Command[0] != r.Name {
			return fail(r.Name, "[[requires]] %s: check.command is required and must start with %q", r.Name, r.Name)
		}
		if c.VersionRegex != "" {
			re, err := regexp.Compile(c.VersionRegex)
			if err != nil {
				return fail("version_regex", "[[requires]] %s: check.version_regex: %v", r.Name, err)
			}
			if re.NumSubexp() != 1 {
				return fail("version_regex", "[[requires]] %s: check.version_regex needs exactly one capture group (the version)", r.Name)
			}
		}
		if c.MinVersion != "" {
			if c.VersionRegex == "" {
				return fail("min_version", "[[requires]] %s: check.min_version needs check.version_regex", r.Name)
			}
			if _, ok := parseVersion(c.MinVersion); !ok {
				return fail("min_version", "[[requires]] %s: check.min_version %q is not a version", r.Name, c.MinVersion)
			}
		}
		seen := map[string]bool{}
		for _, s := range r.Install {
			if err := validateSource(r.Name, s, fail); err != nil {
				return err
			}
			k := s.OS + "/" + s.Arch
			if seen[k] {
				return fail(s.URL, "[[requires]] %s: two install sources for %s", r.Name, k)
			}
			seen[k] = true
		}
	}
	return nil
}

func validateSource(name string, s Source, fail failFunc) error {
	if !slices.Contains(platformOK, s.OS) {
		return fail("os", "[[requires.install]] for %s: unknown os %q (want linux, darwin or windows)", name, s.OS)
	}
	if !slices.Contains(archOK, s.Arch) {
		return fail("arch", "[[requires.install]] for %s: unknown arch %q (want amd64 or arm64)", name, s.Arch)
	}
	if !strings.HasPrefix(s.URL, "https://") || strings.ContainsAny(s.URL, " \t\r\n") {
		return fail("url", "[[requires.install]] for %s: url %q must start with https://", name, s.URL)
	}
	if !sha256Re.MatchString(s.SHA256) {
		return fail("sha256", "[[requires.install]] for %s: sha256 must be 64 lowercase hex digits", name)
	}
	f := s.ResolvedFormat()
	if !slices.Contains(formatOK, f) {
		return fail("format", "[[requires.install]] for %s: unknown format %q (want %s)", name, s.Format, strings.Join(formatOK, ", "))
	}
	if f != "binary" {
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(s.Binary)))
		if s.Binary == "" || strings.HasPrefix(s.Binary, "/") || filepath.IsAbs(s.Binary) || clean == ".." || strings.HasPrefix(clean, "../") || clean == "." {
			return fail("binary", "[[requires.install]] for %s: binary must be a path inside the archive", name)
		}
	}
	return nil
}

// ResolvedFormat is Format, or the format the URL's ending suggests.
func (s Source) ResolvedFormat() string {
	if s.Format != "" {
		return s.Format
	}
	u := strings.ToLower(s.URL)
	switch {
	case strings.HasSuffix(u, ".tar.gz"), strings.HasSuffix(u, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(u, ".zip"):
		return "zip"
	}
	return "binary"
}

func (m *Manifest) validateSetup(fail failFunc) error {
	c := m.Setup.Command
	if len(c) == 0 {
		if m.Setup.Description != "" {
			return fail("description", "[setup].description needs [setup].command")
		}
		return nil
	}
	if strings.TrimSpace(c[0]) == "" {
		return fail("command", "[setup].command is empty")
	}
	if first := c[0]; strings.ContainsAny(first, `/\`) && !filepath.IsAbs(first) {
		clean := filepath.Clean(filepath.FromSlash(first))
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fail("command", "[setup].command %q leaves the plugin folder", first)
		}
	}
	return nil
}

// SourceFor returns the install source for goos/goarch.
func (r Requirement) SourceFor(goos, goarch string) (Source, bool) {
	for _, s := range r.Install {
		if s.OS == goos && s.Arch == goarch {
			return s, true
		}
	}
	return Source{}, false
}

// EnvName is the environment variable the host uses to hand a config key to
// the plugin: FOOTMAN_CONFIG_ plus the key in capitals, with every character
// that is not a letter or digit turned into an underscore.
func EnvName(key string) string {
	b := []byte(strings.ToUpper(key))
	for i, c := range b {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			b[i] = '_'
		}
	}
	return "FOOTMAN_CONFIG_" + string(b)
}

// VersionAtLeast reports whether version v is at least floor. A v that does not
// parse is not.
func VersionAtLeast(v, floor string) bool {
	a, ok1 := parseVersion(v)
	b, ok2 := parseVersion(floor)
	return ok1 && ok2 && slices.Compare(a[:], b[:]) >= 0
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

// CheckPath reports whether a [permissions.filesystem] entry is one the
// sandbox can grant (ADR-0080): "~/..." in the owner's home folder, or an
// absolute path, with no "." or ".." part. The whole home folder, "/", and
// /proc, /sys and /dev (which the sandbox sets up itself) are refused.
func CheckPath(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return errors.New("an empty path")
	case strings.ContainsAny(p, "\x00\n\r"):
		return fmt.Errorf("%q has a control character", p)
	case p == "~" || p == "~/":
		return errors.New("\"~\" is the whole home folder; name the folders the plugin needs")
	case strings.HasPrefix(p, "~") && !strings.HasPrefix(p, "~/"):
		return fmt.Errorf("%q: only \"~/\" (the owner's home folder) is understood", p)
	}
	rest := p
	if strings.HasPrefix(p, "~/") {
		rest = p[1:]
	} else if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("%q is not absolute (start it with / or ~/)", p)
	}
	for _, part := range strings.Split(strings.Trim(rest, "/"), "/") {
		if part == ".." || part == "." {
			return fmt.Errorf("%q has a %q part", p, part)
		}
	}
	clean := path.Clean(rest)
	if clean == "/" {
		if rest == p {
			return errors.New("\"/\" is the whole computer")
		}
		return errors.New("\"~/\" is the whole home folder; name the folders the plugin needs")
	}
	if rest == p {
		for _, sys := range []string{"/proc", "/sys", "/dev"} {
			if clean == sys || strings.HasPrefix(clean, sys+"/") {
				return fmt.Errorf("%q: the sandbox sets up %s itself", p, sys)
			}
		}
	}
	return nil
}
