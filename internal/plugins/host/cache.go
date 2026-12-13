package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const cacheSchema = 1

// toolCache is what the host remembers about a plugin between runs, so that
// routing never has to start a plugin just to see which tools it offers
// (design §26). It is valid for one plugin id, version and Key.
type toolCache struct {
	Schema  int    `json:"schema"`
	Plugin  string `json:"plugin"`
	Version string `json:"version"`
	// Key changes when the manifest text or the plugin's program changes,
	// so a rebuilt dev plugin with the same version is listed again.
	Key       string        `json:"key"`
	Handshake handshakeInfo `json:"handshake"`
	Tools     []mcpTool     `json:"tools"`
}

// cacheKey hashes the manifest text and, when the command is a path, the
// program's size and modification time.
func cacheKey(manifest []byte, program string) string {
	h := sha256.New()
	h.Write(manifest)
	if program != "" {
		if st, err := os.Stat(program); err == nil {
			_, _ = fmt.Fprintf(h, "\x00%s\x00%d\x00%d", program, st.Size(), st.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// readCache returns the cache at path when it is valid for id, version and
// key.
func readCache(path, id, version, key string) (*toolCache, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var c toolCache
	if json.Unmarshal(b, &c) != nil || c.Schema != cacheSchema || c.Plugin != id || c.Version != version || c.Key != key {
		return nil, false
	}
	return &c, true
}

// writeCache writes the cache atomically.
func writeCache(path string, c *toolCache) error {
	c.Schema = cacheSchema
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tools-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		if werr != nil {
			return werr
		}
		return cerr
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ListedTool is a tool as a plugin listed it, before any mapping: what
// `footman plugin install` shows the owner when it makes a manifest for an
// existing MCP server (ADR-0084).
type ListedTool struct {
	Name        string
	Title       string
	Description string
	// Annotations is the raw MCP annotations object, or nil.
	Annotations json.RawMessage
}

// Hints are the MCP annotations that bear on a tool's level. Each is set
// only when the server said true.
type Hints struct {
	ReadOnly, Destructive, OpenWorld bool
}

// Hints reads the tool's annotations. Malformed annotations are none.
func (t ListedTool) Hints() Hints {
	a := parseAnnotations(t.Annotations)
	return Hints{ReadOnly: isTrue(a.ReadOnly), Destructive: isTrue(a.Destructive), OpenWorld: isTrue(a.OpenWorld)}
}

// Listed returns the tools a loaded plugin listed, as it listed them.
func (h *Host) Listed(id string) ([]ListedTool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.plugins {
		if p.ID() != id {
			continue
		}
		out := make([]ListedTool, 0, len(p.tools))
		for _, t := range p.tools {
			out = append(out, ListedTool{Name: t.Name, Title: t.Title, Description: t.Description, Annotations: t.Annotations})
		}
		return out, true
	}
	return nil, false
}
