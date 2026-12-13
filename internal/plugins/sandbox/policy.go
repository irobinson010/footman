package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sync"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// Mode is plugin_host.sandbox: auto, always or never.
type Mode string

// The modes.
const (
	// Auto sandboxes plugins when bubblewrap works, and otherwise runs
	// them without it, saying so once in the journal.
	Auto Mode = "auto"
	// Always refuses to start a plugin outside the sandbox.
	Always Mode = "always"
	// Never runs every plugin without the sandbox.
	Never Mode = "never"
)

// EnvVar is set in a sandboxed plugin's environment ("bwrap"), so a plugin
// can tell why something outside its sandbox is out of reach.
const EnvVar = "FOOTMAN_SANDBOX"

// Policy decides whether a plugin runs sandboxed and builds its command. A
// nil *Policy runs every plugin as it is. It is safe for concurrent use.
type Policy struct {
	// Mode is plugin_host.sandbox; empty is Auto.
	Mode Mode
	// Unsandboxed lists the plugins the owner lets run outside the sandbox
	// (plugin_host.unsandboxed, a security-sensitive setting).
	Unsandboxed []string
	// Home is the owner's home folder, what "~/" means in a manifest.
	Home string
	// Protect lists Footman's own folders (see Spec.Protect).
	Protect []string
	// Identity is a private folder for the passwd and group files a
	// sandboxed plugin sees; they are written on first use. Empty shows
	// none.
	Identity string
	// Logf writes to the journal.
	Logf func(format string, args ...any)
	// Prober finds out whether bubblewrap works; the zero value looks at
	// the real computer.
	Prober Prober

	mu       sync.Mutex
	probed   bool
	status   Status
	warned   sync.Once
	identity sync.Once
	idErr    error
}

func (p *Policy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

func (p *Policy) mode() Mode {
	if p.Mode == "" {
		return Auto
	}
	return p.Mode
}

// Status probes bubblewrap once and returns what it found. A probe cut
// short by ctx is not kept, so a cancelled start does not leave plugins
// unsandboxed under auto for the rest of the run.
func (p *Policy) Status(ctx context.Context) Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.probed {
		return p.status
	}
	st := p.Prober.Probe(ctx)
	if ctx.Err() != nil && !st.OK {
		return st
	}
	p.status, p.probed = st, true
	return st
}

// Decision is how one plugin runs.
type Decision struct {
	// Sandboxed: in bubblewrap.
	Sandboxed bool
	// Why says, when it is not sandboxed, why not (for `footman plugin
	// list` and the journal). Empty when sandboxed.
	Why string
}

// Decide says whether the plugin runs sandboxed. An error means it must not
// start at all: the sandbox is required (plugin_host.sandbox = always, or
// the manifest's sandbox = "always") and does not work, or the manifest asks
// to run outside it and the owner has not allowed that.
func (p *Policy) Decide(ctx context.Context, man *manifest.Manifest) (Decision, error) {
	if p == nil {
		return Decision{Why: "the plugin host has no sandbox"}, nil
	}
	id := man.Plugin.ID
	exempt := slices.Contains(p.Unsandboxed, id)
	switch {
	case p.mode() == Never:
		return Decision{Why: "plugin_host.sandbox is never"}, nil
	case exempt:
		return Decision{Why: "you let it run outside the sandbox (plugin_host.unsandboxed)"}, nil
	case man.Permissions.Sandbox == "never":
		return Decision{}, fmt.Errorf("it asks to run outside the sandbox, which only you can allow: add %q to plugin_host.unsandboxed (in config.toml or on the settings page) and restart Footman", id)
	}
	st := p.Status(ctx)
	if st.OK {
		return Decision{Sandboxed: true}, nil
	}
	why := st.Problem
	if st.Fix != "" {
		why += ". " + st.Fix
	}
	switch {
	case p.mode() == Always:
		return Decision{}, fmt.Errorf("plugin_host.sandbox is always, and the sandbox cannot be used: %s", why)
	case man.Permissions.Sandbox == "always":
		return Decision{}, fmt.Errorf("the plugin runs only in the sandbox, which cannot be used: %s", why)
	}
	p.warned.Do(func() { p.logf("plugins: running plugins without the sandbox: %s", why) })
	return Decision{Why: st.Problem}, nil
}

// Target is one plugin process to sandbox.
type Target struct {
	Manifest *manifest.Manifest
	// Command is the program, as an absolute path, and its arguments.
	Command []string
	AppDir  string
	DataDir string
	DepsDir string
}

// Command returns the command to run for t in the sandbox: bwrap and its
// arguments. Paths the manifest names that do not exist are left out and
// noted in the journal.
func (p *Policy) Command(ctx context.Context, t Target) ([]string, error) {
	st := p.Status(ctx)
	if !st.OK {
		return nil, errors.New("sandbox: bubblewrap does not work here")
	}
	plan, err := Args(p.spec(t))
	if err != nil {
		return nil, err
	}
	for _, n := range plan.Notes {
		p.logf("plugin %s: sandbox: %s", t.Manifest.Plugin.ID, n)
	}
	return append([]string{st.Program}, plan.Args...), nil
}

// Check reports whether the manifest's paths are ones the sandbox grants,
// without starting anything.
func (p *Policy) Check(t Target) error {
	_, err := Args(p.spec(t))
	return err
}

func (p *Policy) spec(t Target) Spec {
	perm := t.Manifest.Permissions
	s := Spec{
		Command: t.Command, AppDir: t.AppDir, DataDir: t.DataDir, DepsDir: t.DepsDir,
		Home: p.Home, Read: perm.Filesystem.Read, Write: perm.Filesystem.Write,
		Network: len(perm.Network) > 0, Protect: p.Protect,
	}
	if p.Identity != "" {
		p.identity.Do(func() { p.idErr = WriteIdentity(p.Identity) })
		if p.idErr == nil {
			s.Identity = p.Identity
		}
	}
	return s
}

// WriteIdentity writes the passwd and group files a sandboxed plugin sees:
// the owner's own entry and nobody's, never the computer's other accounts. A
// program that looks up the current user (Go's os/user, Java) then finds it.
func WriteIdentity(dir string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	group := u.Username
	if g, err := user.LookupGroupId(u.Gid); err == nil {
		group = g.Name
	}
	passwd := fmt.Sprintf("%s:x:%s:%s::%s:/bin/sh\nnobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\n", u.Username, u.Uid, u.Gid, u.HomeDir)
	groups := fmt.Sprintf("%s:x:%s:\nnogroup:x:65534:\n", group, u.Gid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, text := range map[string]string{"passwd": passwd, "group": groups} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}
