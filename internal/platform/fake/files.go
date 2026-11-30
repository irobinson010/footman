package fake

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/platform"
)

// Files is the scriptable file search behind the fake Platform's
// platform.FileSearch methods. Set the fields before the code under test runs.
type Files struct {
	// Recent is what RecentFiles returns, newest first.
	Recent []platform.FileEntry
	// All is what ListFiles returns (cut to the scan's MaxEntries, with
	// Truncated set when it did).
	All []platform.FileEntry
	// Index is what LookupFiles searches by name; nil means no index
	// (ErrUnsupported).
	Index []platform.FileEntry
	// Folders is what FileFolders returns.
	Folders map[string]string
	// Err, if set, is returned by every method.
	Err error

	// Scans records the scans asked for.
	Scans []platform.FileScan
	// Lookups counts LookupFiles calls.
	Lookups int
}

var _ platform.FileSearch = (*Platform)(nil)

// Files returns the scriptable file search.
func (p *Platform) Files() *Files { return &p.files }

// RecentFiles implements platform.FileSearch.
func (p *Platform) RecentFiles(_ context.Context, max int) ([]platform.FileEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.files.Err != nil {
		return nil, p.files.Err
	}
	out := slices.Clone(p.files.Recent)
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// ListFiles implements platform.FileSearch.
func (p *Platform) ListFiles(_ context.Context, scan platform.FileScan) (platform.FileList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files.Scans = append(p.files.Scans, scan)
	if p.files.Err != nil {
		return platform.FileList{}, p.files.Err
	}
	l := platform.FileList{Entries: slices.Clone(p.files.All)}
	if scan.MaxEntries > 0 && len(l.Entries) > scan.MaxEntries {
		l.Entries, l.Truncated = l.Entries[:scan.MaxEntries], true
	}
	return l, nil
}

// LookupFiles implements platform.FileSearch.
func (p *Platform) LookupFiles(_ context.Context, words []string, max int) ([]platform.FileEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files.Lookups++
	if p.files.Err != nil {
		return nil, p.files.Err
	}
	if p.files.Index == nil {
		return nil, fmt.Errorf("fake files: no index: %w", platform.ErrUnsupported)
	}
	var out []platform.FileEntry
	for _, e := range p.files.Index {
		name := strings.ToLower(e.Path[strings.LastIndex(e.Path, "/")+1:])
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(name, strings.ToLower(w))
		}
		if ok {
			out = append(out, e)
		}
	}
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// StatFile implements platform.FileSearch: it knows the entries in Recent,
// All and Index, and the Folders.
func (p *Platform) StatFile(_ context.Context, path string) (platform.FileEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.files.Err != nil {
		return platform.FileEntry{}, p.files.Err
	}
	for _, list := range [][]platform.FileEntry{p.files.All, p.files.Recent, p.files.Index} {
		for _, e := range list {
			if e.Path == path {
				return e, nil
			}
		}
	}
	for _, d := range p.files.Folders {
		if d == path {
			return platform.FileEntry{Path: d, Dir: true}, nil
		}
	}
	return platform.FileEntry{}, fmt.Errorf("fake files: %w", platform.ErrNotFound)
}

// FileFolders implements platform.FileSearch.
func (p *Platform) FileFolders(context.Context) (map[string]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.files.Err != nil {
		return nil, p.files.Err
	}
	return maps(p.files.Folders), nil
}

func maps(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
