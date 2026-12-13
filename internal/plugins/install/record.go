package install

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// RecordFile is the name of a plugin's install record inside its folder.
const RecordFile = "install.json"

const recordSchema = 1

// Record is what `footman plugin install` knows about one plugin: what the
// user approved, where it came from and what was fetched for it. The host
// refuses to load an installed plugin whose files no longer match it.
type Record struct {
	Schema      int       `json:"schema"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	InstalledAt time.Time `json:"installed_at"`
	// Source is where the plugin came from: "first-party", "path", "url",
	// "git" or "mcp" (the Kind* constants).
	Source string `json:"source"`
	// SourceDir is the folder it was copied from, the archive's or the
	// repository's address, or the MCP server's runner and package.
	SourceDir string `json:"source_dir,omitempty"`
	// SourceSHA256 is the hash the owner gave for an archive (ADR-0084).
	SourceSHA256 string `json:"source_sha256,omitempty"`
	// Commit is the git commit it was installed at, and Submodules whether
	// the repository's submodules were fetched too.
	Commit     string `json:"commit,omitempty"`
	Submodules bool   `json:"submodules,omitempty"`
	// MCP is what was installed for an existing MCP server.
	MCP *MCPRecord `json:"mcp,omitempty"`
	// ManifestSHA256 and ProgramSHA256 pin what the user approved. The
	// program is [run].command[0] when that is a file inside the plugin's
	// folder.
	ManifestSHA256 string `json:"manifest_sha256"`
	Program        string `json:"program,omitempty"`
	ProgramSHA256  string `json:"program_sha256,omitempty"`
	// Built is true when install built the program from source.
	Built        bool                `json:"built,omitempty"`
	Approval     Approval            `json:"approval"`
	Requirements []RequirementRecord `json:"requirements,omitempty"`
	// Secrets are the keychain names this plugin's secret settings live in.
	Secrets []string `json:"secrets,omitempty"`
	// SetupDone is true once config prompts and the [setup] step finished.
	SetupDone bool `json:"setup_done"`
}

// MCPRecord is an existing MCP server installed with npm or uv (ADR-0084).
type MCPRecord struct {
	// Runner is "npx" or "uvx": how the server is published.
	Runner  string `json:"runner"`
	Package string `json:"package"`
	// Version is the exact version installed, pinned at install even when
	// none was asked for.
	Version string `json:"version"`
	// Dir is the folder inside deps/ it was installed into.
	Dir string `json:"dir"`
	// Args are the arguments the owner gave the server.
	Args []string `json:"args,omitempty"`
	// LockSHA256 is the hash of npm's package-lock.json, which pins every
	// package the server brought with it.
	LockSHA256 string `json:"lock_sha256,omitempty"`
	// TrustedReadOnly lists the tools whose claim to only read the owner
	// believed; every other tool that claims it runs at Act.
	TrustedReadOnly []string `json:"trusted_read_only,omitempty"`
}

// Approval is the user's yes.
type Approval struct {
	At time.Time `json:"at"`
	// By says how the yes was given: "terminal prompt" or "--yes flag".
	By string `json:"by"`
	// Summary is the plain-words text the user was shown.
	Summary []string `json:"summary"`
}

// RequirementRecord is one required program, as found or fetched.
type RequirementRecord struct {
	Name string `json:"name"`
	// Source is "path" (a program that was already installed, linked into
	// the deps folder) or "download".
	Source  string `json:"source"`
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// RecordPath is where a plugin's record is kept.
func RecordPath(stateDir, id string) string {
	return filepath.Join(stateDir, id, RecordFile)
}

// LoadRecord reads a plugin's record. A missing file wraps os.ErrNotExist.
func LoadRecord(stateDir, id string) (*Record, error) {
	b, err := os.ReadFile(RecordPath(stateDir, id))
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("install record for %s: %w", id, err)
	}
	if r.Schema != recordSchema || r.ID != id {
		return nil, fmt.Errorf("install record for %s: unsupported or mismatched (schema %d, id %q)", id, r.Schema, r.ID)
	}
	return &r, nil
}

// Save writes the record atomically with private permissions.
func (r *Record) Save(stateDir string) error {
	r.Schema = recordSchema
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	path := RecordPath(stateDir, r.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".install-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(append(b, '\n'))
	cerr := tmp.Chmod(0o600)
	clerr := tmp.Close()
	if err := errors.Join(werr, cerr, clerr); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Requirement returns the record of a required program.
func (r *Record) Requirement(name string) (RequirementRecord, bool) {
	for _, q := range r.Requirements {
		if q.Name == name {
			return q, true
		}
	}
	return RequirementRecord{}, false
}

// Verifier returns the host's Verify hook: an installed plugin loads only
// when it has an install record with an approval, and its manifest and
// program are the ones that were approved.
func Verifier(stateDir string) func(id string, manifestText []byte) error {
	check := DirVerifier(stateDir)
	return func(id string, manifestText []byte) error {
		return check(id, host.AppDir(stateDir, id), manifestText)
	}
}

// DirVerifier is Verifier for a plugin in any folder, such as a development
// plugin (host.Config.Approve): the approval record must match the manifest
// text and the program found under dir.
func DirVerifier(stateDir string) func(id, dir string, manifestText []byte) error {
	return func(id, dir string, manifestText []byte) error {
		rec, err := LoadRecord(stateDir, id)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("it was never installed with `footman plugin install %s`", id)
		}
		if err != nil {
			return err
		}
		if rec.Approval.At.IsZero() {
			return errors.New("its install was never approved")
		}
		if !rec.SetupDone {
			return fmt.Errorf("its setup did not finish; run `footman plugin setup %s`", id)
		}
		if sum := hashBytes(manifestText); sum != rec.ManifestSHA256 {
			return fmt.Errorf("its footman.toml changed after you approved it; run `footman plugin install %s` again", id)
		}
		if rec.Program != "" {
			got, err := hashFile(filepath.Join(dir, filepath.FromSlash(rec.Program)))
			if err != nil {
				return fmt.Errorf("its program is missing: %w", err)
			}
			if got != rec.ProgramSHA256 {
				return fmt.Errorf("its program changed after you approved it; run `footman plugin install %s` again", id)
			}
		}
		return nil
	}
}

func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// programPath returns the program of man when it is a file inside the
// plugin's folder, as a slash path relative to it.
func programPath(man *manifest.Manifest) string {
	c := man.Run.Command[0]
	if filepath.IsAbs(c) || !containsSlash(c) {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(c)))
}

func containsSlash(s string) bool {
	for _, r := range s {
		if r == '/' || r == '\\' {
			return true
		}
	}
	return false
}
