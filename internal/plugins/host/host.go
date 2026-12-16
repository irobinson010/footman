// Package host runs plugins: it launches them as child processes, speaks MCP
// to them over stdio (design §26, ADR-0053), caches what they offer, and
// exposes their tools through the plugins.Tool interface, so the permission
// gate and the AI see them like any built-in tool.
//
// Installed, approved plugins are trusted to their declared permission levels;
// development plugins are not, unless an approval record matches them
// (ADR-0053, ADR-0058).
package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// Defaults for the zero values in Config.
const (
	DefaultStartTimeout = 15 * time.Second
	DefaultCallTimeout  = 60 * time.Second
	DefaultStopGrace    = 3 * time.Second
	DefaultBackoffBase  = time.Second
	DefaultBackoffMax   = time.Minute
	DefaultStableAfter  = time.Minute
	DefaultMaxCrashes   = 3
	DefaultMaxResult    = 64 << 10
)

// Config says what to load and how patient to be. The zero value of every
// timing field means its default.
type Config struct {
	// DevDir holds one folder per plugin (DevDir/<id>/footman.toml). Only
	// plugins listed in Enabled are loaded from it.
	DevDir  string
	Enabled []string
	// Installed lists the ids of plugins put in place by `footman plugin
	// install` and switched on (ADR-0056). Each loads from
	// StateDir/<id>/app. A development plugin with the same id wins.
	Installed []string
	// Verify is asked before an installed plugin is read, with the manifest
	// text found in its folder. An error (not approved, or changed since it
	// was approved) keeps the plugin from loading. Nil allows everything.
	Verify func(id string, manifest []byte) error
	// Approve checks a development plugin against an install approval
	// (ADR-0058): it is given the plugin's id, its folder and manifest text,
	// and returns nil when an approval record matches them, program
	// included. A development plugin that passes is trusted to its declared
	// levels like an installed one. Nil means development plugins are never
	// approved.
	Approve func(id, dir string, manifest []byte) error
	// Override returns the user's own level for a tool (0 for none); it
	// ranks after the manifest and before MCP annotations (design §26). The
	// per-plugin policy override (ADR-0081) is read by the permission gate, not
	// here. Nil means no overrides.
	Override func(plugin, tool string) plugins.Permission
	// EnvFor returns the plugin's own config as FOOTMAN_CONFIG_<KEY>
	// variables (see manifest.EnvName), secrets included, for that plugin
	// only. It is called once when the plugin loads. An error keeps the
	// plugin from loading. Nil adds nothing.
	EnvFor func(ctx context.Context, man *manifest.Manifest) ([]string, error)
	// StateDir keeps each plugin's data folder and tool cache:
	// StateDir/<id>/data and StateDir/<id>/tools.json.
	StateDir string
	// CoreVersion is this Footman's version, checked against a manifest's
	// `footman` range and sent to plugins.
	CoreVersion string

	// Sandbox runs plugins in bubblewrap (ADR-0080). It decides at load
	// whether each plugin is sandboxed; a plugin it refuses does not load.
	// Nil runs every plugin as it is.
	Sandbox *sandbox.Policy

	// ExtraEnv is added to every plugin's environment ("KEY=value"). It is
	// the hook P-02 uses to inject a plugin's own config; tests use it too.
	ExtraEnv []string

	// Logf writes to the journal; every plugin line carries "plugin <id>:".
	Logf func(format string, args ...any)
	// Notify tells the user something, such as a plugin being switched off.
	Notify func(text string)
	// Progress receives MCP progress notifications for running calls.
	Progress func(Progress)

	// The footman/* extensions (ADR-0058). A nil hook means the extension is
	// not offered: it is left out of `initialize` and answers -32601.
	//
	// Confirm asks the user a plugin's question and returns the answer.
	Confirm func(ctx context.Context, req ConfirmRequest) (allowed bool, err error)
	// Announce shows a plugin's notice, and speaks it when n.Speak is set
	// and the core finds a good moment.
	Announce func(n Notice)
	// Events is what footman/events.subscribe reads from.
	Events EventSource
	// Notifications reads the notification inbox (ADR-0054) for
	// footman/notifications.list: the messages of q.Sources, newest first,
	// and whether the inbox is on. Offered only to a plugin whose manifest
	// names sources in [permissions].notifications (ADR-0087).
	Notifications func(q NotificationQuery) (msgs []InboxMessage, on bool)
	// OpenURL opens an https address in the owner's browser for
	// footman/open_url, after the host checked it against the manifest's
	// [permissions].open_urls (ADR-0087).
	OpenURL func(ctx context.Context, plugin, url string) error
	// SetSecret stores a plugin's own secret (footman/secrets.set): in the
	// keychain as plugin.<id>.<key>, with the config file's reference and the
	// install record kept in step. Only keys the manifest declares as
	// secrets nobody is asked for reach it (ADR-0087).
	SetSecret func(ctx context.Context, plugin, key, value string) error
	// Now is the clock (tests).
	Now func() time.Time

	StartTimeout time.Duration // initialize and tools/list
	CallTimeout  time.Duration // one tools/call
	StopGrace    time.Duration // between the steps of a stop
	BackoffBase  time.Duration // wait after the first crash; doubles each time
	BackoffMax   time.Duration
	StableAfter  time.Duration // a process this old that crashes starts the count again
	MaxCrashes   int           // consecutive crashes before the plugin is switched off
	MaxResult    int           // bytes of text kept from one result

	// GOOS overrides the platform check (tests).
	GOOS string
}

// Progress is an MCP progress notification for a running call.
type Progress struct {
	Plugin, Tool string
	Progress     float64
	Total        float64 // 0 when unknown
	Message      string
}

// backoff is the wait after the nth consecutive crash.
func (c *Config) backoff(n int) time.Duration {
	d := c.BackoffBase
	for i := 1; i < n && d < c.BackoffMax; i++ {
		d *= 2
	}
	return min(d, c.BackoffMax)
}

func (c *Config) setDefaults() {
	set := func(p *time.Duration, d time.Duration) {
		if *p <= 0 {
			*p = d
		}
	}
	set(&c.StartTimeout, DefaultStartTimeout)
	set(&c.CallTimeout, DefaultCallTimeout)
	set(&c.StopGrace, DefaultStopGrace)
	set(&c.BackoffBase, DefaultBackoffBase)
	set(&c.BackoffMax, DefaultBackoffMax)
	set(&c.StableAfter, DefaultStableAfter)
	if c.MaxCrashes <= 0 {
		c.MaxCrashes = DefaultMaxCrashes
	}
	if c.MaxResult <= 0 {
		c.MaxResult = DefaultMaxResult
	}
}

// Host owns the loaded plugins.
type Host struct {
	cfg Config

	mu      sync.Mutex
	plugins []*Plugin
}

// New returns a Host. Call Load to start it up and Close when done.
func New(cfg Config) (*Host, error) {
	if (cfg.DevDir != "" || len(cfg.Installed) > 0) && cfg.StateDir == "" {
		return nil, errors.New("plugin host: StateDir is required")
	}
	cfg.setDefaults()
	if cfg.GOOS == "" {
		cfg.GOOS = goos()
	}
	return &Host{cfg: cfg}, nil
}

func (h *Host) logf(format string, args ...any) {
	if h.cfg.Logf != nil {
		h.cfg.Logf(format, args...)
	}
}

func (h *Host) notify(text string) {
	if h.cfg.Notify != nil {
		h.cfg.Notify(text)
	}
}

var idRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// Load reads the enabled plugins' manifests and tool lists. A plugin that
// fails is skipped and reported in the returned error (joined); the others
// still load. A plugin with a valid tool cache is not started.
func (h *Host) Load(ctx context.Context) error {
	type src struct {
		id        string
		installed bool
	}
	var todo []src
	if h.cfg.DevDir != "" {
		for _, id := range h.cfg.Enabled {
			todo = append(todo, src{id, false})
		}
	}
	for _, id := range h.cfg.Installed {
		todo = append(todo, src{id, true})
	}
	var errs []error
	seen := map[string]bool{}
	for _, s := range todo {
		id := s.id
		if seen[id] {
			continue
		}
		seen[id] = true
		p, err := h.loadOne(ctx, id, s.installed)
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin %q: %w", id, err))
			continue
		}
		h.mu.Lock()
		h.plugins = append(h.plugins, p)
		h.mu.Unlock()
		h.logf("plugin %s %s loaded (%d tools)", id, p.man.Plugin.Version, len(p.tools))
		// A background plugin (ADR-0075) starts now and keeps running, but
		// only once the owner approved it: an unapproved plugin is started
		// by a call, like any other.
		switch {
		case p.man.Run.Background && p.approved:
			h.logf("plugin %s runs in the background", id)
			go p.keepRunning()
		case p.man.Run.Background:
			h.logf("plugin %s asks to run in the background, but it is not approved, so it starts on its first call", id)
		}
	}
	return errors.Join(errs...)
}

func (h *Host) loadOne(ctx context.Context, id string, installed bool) (*Plugin, error) {
	if !idRe.MatchString(id) {
		return nil, errors.New("not a valid plugin id")
	}
	dir := filepath.Join(h.cfg.DevDir, id)
	if installed {
		dir = AppDir(h.cfg.StateDir, id)
	}
	man, data, err := manifest.Load(dir)
	if err != nil {
		return nil, err
	}
	if installed && h.cfg.Verify != nil {
		if err := h.cfg.Verify(id, data); err != nil {
			return nil, err
		}
	}
	if man.Plugin.ID != id {
		return nil, fmt.Errorf("the folder is %q but footman.toml says id = %q", id, man.Plugin.ID)
	}
	if !man.SupportsPlatform(h.cfg.GOOS) {
		return nil, fmt.Errorf("does not support %s (it runs on %s)", h.cfg.GOOS, strings.Join(man.Run.Platforms, ", "))
	}
	if man.Plugin.Footman != "" {
		r, _ := manifest.ParseRange(man.Plugin.Footman)
		if !r.Contains(h.cfg.CoreVersion) {
			return nil, fmt.Errorf("needs Footman %s, this is %s", man.Plugin.Footman, h.cfg.CoreVersion)
		}
	}
	if err := os.MkdirAll(h.cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	p := newPlugin(h, man, dir, data)
	// Approved: an installed plugin that passed Verify, or a development
	// plugin an approval record matches (ADR-0058). Without a Verify hook
	// nothing vouches for anything.
	if installed {
		p.approved = h.cfg.Verify != nil
	} else if h.cfg.Approve != nil {
		p.approved = h.cfg.Approve(id, dir, data) == nil
	}
	if p.sandbox, err = h.cfg.Sandbox.Decide(ctx, man); err != nil {
		return nil, err
	}
	if p.sandbox.Sandboxed {
		if err := h.cfg.Sandbox.Check(p.sandboxTarget(nil)); err != nil {
			return nil, err
		}
	} else if h.cfg.Sandbox != nil {
		p.logf("runs without the sandbox: %s", p.sandbox.Why)
	}
	if h.cfg.EnvFor != nil {
		if p.extraEnv, err = h.cfg.EnvFor(ctx, man); err != nil {
			if !errors.Is(err, ErrEnvNotReady) {
				return nil, err
			}
			// Loaded now, so its tools are offered; started only once its
			// settings can be read (a keychain still locked at login).
			p.envPending = true
			p.logf("its settings cannot be read yet, so it starts once they can: %v", err)
		}
	}
	if err := p.loadTools(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// Tools returns the tools of every loaded plugin, ordered by name. Their
// names are "<plugin>__<tool>".
func (h *Host) Tools() []plugins.Tool {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []plugins.Tool
	for _, p := range h.plugins {
		out = append(out, p.agentTools()...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec().Name < out[j].Spec().Name })
	return out
}

// Status describes one plugin.
type Status struct {
	ID      string
	Name    string
	Version string
	// Running: a process is up now.
	Running bool
	// Disabled: it crashed too often and is switched off (Reenable).
	Disabled bool
	// Crashes counts consecutive crashes.
	Crashes int
	// Footman is the version of the footman/* extensions the plugin
	// announced in its handshake; 0 for a plain MCP server.
	Footman int
	// Approved: its install approval matches what is on disk, so its tools
	// run at their declared levels (ADR-0058).
	Approved bool
	// Sandboxed: it runs in bubblewrap (ADR-0080). Otherwise Unsandboxed
	// says why not.
	Sandboxed   bool
	Unsandboxed string
	Tools       []string
}

// Status lists the loaded plugins.
func (h *Host) Status() []Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Status, 0, len(h.plugins))
	for _, p := range h.plugins {
		p.mu.Lock()
		s := Status{
			ID: p.ID(), Name: p.man.Plugin.Name, Version: p.man.Plugin.Version, Approved: p.approved,
			Running: p.proc != nil && p.proc.ready.Load(), Disabled: p.disabled,
			Crashes: p.crashes, Footman: p.info.Footman,
			Sandboxed: p.sandbox.Sandboxed, Unsandboxed: p.sandbox.Why,
		}
		p.mu.Unlock()
		for _, t := range p.tools {
			s.Tools = append(s.Tools, t.Name)
		}
		out = append(out, s)
	}
	return out
}

// Reenable switches a plugin that was disabled for crashing back on.
func (h *Host) Reenable(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.plugins, func(p *Plugin) bool { return p.ID() == id })
	if i < 0 {
		return fmt.Errorf("no plugin %q is loaded", id)
	}
	p := h.plugins[i]
	p.mu.Lock()
	p.disabled, p.crashes, p.retryAt = false, 0, time.Time{}
	p.mu.Unlock()
	return nil
}

// Close stops every plugin. The host cannot be used afterwards.
func (h *Host) Close() error {
	h.mu.Lock()
	ps := h.plugins
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range ps {
		wg.Go(p.close)
	}
	wg.Wait()
	return nil
}
