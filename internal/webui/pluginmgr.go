package webui

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/install"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// Installer is the part of the plugin installer the page uses. It is
// *install.Installer; tests use a fake.
type Installer interface {
	Install(ctx context.Context, arg string, o install.Options) (*install.Result, error)
	Setup(ctx context.Context, id string) (*install.Result, error)
	Enable(ctx context.Context, id string) error
	Disable(ctx context.Context, id string) error
	Remove(ctx context.Context, id string, o install.RemoveOptions) error
	List() ([]install.Entry, error)
}

// Limits of a background job.
const (
	jobTimeout = 15 * time.Minute // the Signal link code waits for a scan
	jobLogCap  = 256 << 10
	jobsKept   = 10
)

// PluginManager runs the plugin installer for the page (ADR-0072). Install
// and setup run in the background, with the installer's questions answered
// from the page's form instead of a terminal: non-secret answers are fed to
// it as lines, secrets through its hidden-input hook, which stores them in
// the keychain the way a terminal's would.
type PluginManager struct {
	// Base carries the folders, keychain and version. Each operation works
	// on a copy with its own input and output.
	Base install.Installer
	// New, if set, replaces building an installer from Base: it gets the
	// answers to read, where to write, and the hidden-input hook. For tests.
	New func(in *bufio.Reader, out io.Writer, readSecret func() (string, error)) Installer

	mu    sync.Mutex
	busy  bool // an install, setup or change is running
	seq   int
	jobs  map[string]*job
	order []string
}

func (m *PluginManager) installer(in *bufio.Reader, out io.Writer, readSecret func() (string, error)) Installer {
	if m.New != nil {
		return m.New(in, out, readSecret)
	}
	ins := m.Base
	ins.In, ins.Out, ins.Err = in, out, out
	ins.Stdin, ins.Terminal, ins.ReadSecret = nil, false, readSecret
	return &ins
}

func (m *PluginManager) stateDir() string { return filepath.Join(m.Base.DataDir, "plugins") }

func (m *PluginManager) store() install.Store {
	return install.Store{ConfigPath: m.Base.ConfigPath, Secrets: m.Base.Secrets}
}

func (m *PluginManager) platformNames() (string, string) {
	goos, goarch := m.Base.GOOS, m.Base.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

// manifestOf finds the manifest of a plugin: the installed copy, or the
// first-party one that can be installed. installed says which.
func (m *PluginManager) manifestOf(id string) (man *manifest.Manifest, text []byte, installed bool, err error) {
	if _, lerr := install.LoadRecord(m.stateDir(), id); lerr == nil {
		man, text, err = manifest.Load(host.AppDir(m.stateDir(), id))
		return man, text, true, err
	}
	src, err := install.Resolve(id, m.Base.PluginDirs)
	if err != nil || src.Kind != "first-party" {
		// Only plugins that came with Footman are offered here; a folder
		// on disk is installed from a terminal.
		return nil, nil, false, fmt.Errorf("%w: there is no plugin called %q to install here", ErrBadRequest, id)
	}
	man, text, err = manifest.Load(src.Dir)
	return man, text, false, err
}

// view describes man for the page. state is one of List's states.
func (m *PluginManager) view(ctx context.Context, man *manifest.Manifest, state string, installed bool) PluginView {
	v := PluginView{
		ID: man.Plugin.ID, Name: man.Plugin.Name, Version: man.Plugin.Version, Description: strings.TrimSpace(man.Plugin.Description),
		State: state, Installed: installed,
		Permissions: permissionLines(man), Requires: []string{}, Tools: []string{}, Settings: []PluginSetting{}, Missing: []string{},
		SetupStep: strings.TrimSpace(man.Setup.Description),
	}
	if len(man.Setup.Command) > 0 && v.SetupStep == "" {
		v.SetupStep = "runs a setup step"
	}
	for _, r := range man.Requires {
		line := r.Name
		if r.Description != "" {
			line += " (" + r.Description + ")"
		}
		v.Requires = append(v.Requires, line)
	}
	for _, t := range man.Tools {
		lvl := "level not declared; treated as changing things"
		if t.Permission.Valid() {
			lvl = t.Permission.String()
		}
		v.Tools = append(v.Tools, t.Name+": "+lvl)
	}
	st := m.store()
	cfg, _ := st.Config()
	for _, key := range man.AskedKeys() {
		spec := man.Config[key]
		set := PluginSetting{Key: key, Type: spec.Type, Default: spec.Default, Optional: !spec.Required && spec.Needs == "", Needs: spec.Needs}
		set.Label = firstNonEmpty(spec.Prompt, spec.Description, key)
		if spec.Type == "secret" {
			if st.Secrets != nil {
				_, err := st.Secrets.Get(ctx, install.SecretName(man.Plugin.ID, key))
				set.HasValue = err == nil
			}
		} else if cfg != nil {
			_, set.HasValue = cfg.Plugin(man.Plugin.ID)[key]
		}
		v.Settings = append(v.Settings, set)
	}
	if st.Secrets != nil {
		v.Missing = append(v.Missing, install.MissingSettings(ctx, man, st)...)
	}
	return v
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return strings.TrimSpace(x)
		}
	}
	return ""
}

// permissionLines says what the plugin asks for, one plain line each.
func permissionLines(man *manifest.Manifest) []string {
	p := man.Permissions
	var l []string
	switch {
	case len(p.Network) == 0:
		l = append(l, "No internet access")
	case contains(p.Network, "any"):
		l = append(l, "Internet access to any address")
	default:
		l = append(l, "Internet access to: "+strings.Join(p.Network, ", "))
	}
	if len(p.Filesystem.Read) > 0 {
		l = append(l, "Reads files in: "+strings.Join(p.Filesystem.Read, ", "))
	}
	if len(p.Filesystem.Write) > 0 {
		l = append(l, "Writes files in: "+strings.Join(p.Filesystem.Write, ", "))
	}
	if len(p.Filesystem.Read) == 0 && len(p.Filesystem.Write) == 0 {
		l = append(l, "Only its own private folder")
	}
	if p.Desktop {
		l = append(l, "Can type for you and read your windows and clipboard")
	}
	if p.Events {
		l = append(l, "Can listen to what Footman is doing")
	}
	if man.Run.Background {
		l = append(l, "Keeps running in the background while Footman runs")
	}
	return l
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// List implements Plugins.
func (m *PluginManager) List(ctx context.Context) ([]PluginView, error) {
	ents, err := m.installer(nil, io.Discard, nil).List()
	if err != nil {
		return nil, err
	}
	out := make([]PluginView, 0, len(ents))
	for _, e := range ents {
		man, _, installed, merr := m.manifestOf(e.ID)
		if merr != nil || man == nil {
			// Still listed, with what the list knows.
			out = append(out, PluginView{ID: e.ID, Name: e.Name, Version: e.Version, Description: e.Description, State: e.State,
				Installed: e.State != "available", Permissions: []string{}, Requires: []string{}, Tools: []string{}, Settings: []PluginSetting{}, Missing: []string{}})
			continue
		}
		out = append(out, m.view(ctx, man, e.State, installed))
	}
	return out, nil
}

// Preview implements Plugins.
func (m *PluginManager) Preview(ctx context.Context, id string) (*PluginPreview, error) {
	man, text, installed, err := m.manifestOf(id)
	if err != nil {
		return nil, err
	}
	goos, goarch := m.platformNames()
	if !man.SupportsPlatform(goos) {
		return nil, fmt.Errorf("%w: %s does not run on %s", ErrBadRequest, man.Plugin.Name, goos)
	}
	state := "available"
	if installed {
		state = "off"
	}
	pv := &PluginPreview{PluginView: m.view(ctx, man, state, installed), Summary: install.Describe(man, goos, goarch), Downloads: []Download{}}
	pv.TerminalSetup = len(man.Setup.Command) > 0
	h := sha256.New()
	h.Write(text)
	for _, l := range pv.Summary {
		h.Write([]byte(l + "\n"))
	}
	for _, r := range man.Requires {
		d := Download{Name: r.Name, Description: r.Description}
		if src, ok := r.SourceFor(goos, goarch); ok {
			d.URL, d.SHA256, d.Fetchable = src.URL, src.SHA256, true
		}
		pv.Downloads = append(pv.Downloads, d)
		h.Write([]byte(d.Name + "|" + d.URL + "|" + d.SHA256 + "\n"))
	}
	pv.Digest = hex.EncodeToString(h.Sum(nil))
	return pv, nil
}

// answers turns the form into what the installer reads: one line per
// required non-secret setting in the installer's order, and the secrets in
// theirs. A setting that has no value yet must be given.
func (m *PluginManager) answers(pv *PluginPreview, req PluginRequest) (input string, secrets []string, err error) {
	missing := map[string]bool{}
	for _, k := range pv.Missing {
		missing[k] = true
	}
	var b strings.Builder
	// have: settings with a value (given now or stored). The installer asks
	// a setting that needs another only when that one has a value, so this
	// leaves out the same ones and the lines stay in step.
	have := map[string]bool{}
	for _, s := range pv.Settings {
		if s.Needs != "" && !have[s.Needs] {
			// Filled in, but the setting it depends on (such as an extra
			// account's name) is blank: say so rather than drop it silently.
			if strings.TrimSpace(req.Settings[s.Key]) != "" || strings.TrimSpace(req.Secrets[s.Key]) != "" {
				return "", nil, fmt.Errorf("%w: %s is filled in, so %s is needed too", ErrBadRequest, s.Label, settingLabel(pv.Settings, s.Needs))
			}
			continue
		}
		needed := missing[s.Key] || s.Needs != ""
		if s.Type == "secret" {
			val := req.Secrets[s.Key]
			if strings.ContainsAny(val, "\r\n") {
				return "", nil, fmt.Errorf("%w: %s must be on one line", ErrBadRequest, s.Label)
			}
			if strings.TrimSpace(val) == "" && needed && !s.HasValue {
				return "", nil, fmt.Errorf("%w: %s is needed", ErrBadRequest, s.Label)
			}
			if strings.TrimSpace(val) == "" && !s.HasValue && s.Optional {
				continue // offered and left blank: the installer skips it
			}
			have[s.Key] = true
			secrets = append(secrets, val)
			continue
		}
		val := strings.TrimSpace(req.Settings[s.Key])
		if strings.ContainsAny(val, "\r\n") {
			return "", nil, fmt.Errorf("%w: %s must be on one line", ErrBadRequest, s.Label)
		}
		if val == "" && needed && !s.HasValue {
			return "", nil, fmt.Errorf("%w: %s is needed", ErrBadRequest, s.Label)
		}
		have[s.Key] = val != "" || s.HasValue
		b.WriteString(val + "\n")
	}
	for k := range req.Settings {
		if !hasSetting(pv.Settings, k, false) {
			return "", nil, fmt.Errorf("%w: the plugin does not ask for %q", ErrBadRequest, k)
		}
	}
	for k := range req.Secrets {
		if !hasSetting(pv.Settings, k, true) {
			return "", nil, fmt.Errorf("%w: the plugin does not ask for a secret called %q", ErrBadRequest, k)
		}
	}
	return b.String(), secrets, nil
}

func hasSetting(l []PluginSetting, key string, secret bool) bool {
	for _, s := range l {
		if s.Key == key && (s.Type == "secret") == secret {
			return true
		}
	}
	return false
}

// begin claims the one slot for a change to plugins or their settings, so
// two cannot edit the config file at once.
func (m *PluginManager) begin() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy {
		return fmt.Errorf("%w: another plugin change is running; wait for it to finish", ErrBadRequest)
	}
	m.busy = true
	return nil
}

func (m *PluginManager) end() {
	m.mu.Lock()
	m.busy = false
	m.mu.Unlock()
}

// Install implements Plugins.
func (m *PluginManager) Install(ctx context.Context, req PluginRequest) (string, error) {
	return m.run(ctx, "install", req, func(ctx context.Context, ins Installer, id string) (string, error) {
		res, err := ins.Install(ctx, id, install.Options{Yes: true, ApprovedBy: "settings page"})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is installed and switched on. Restart Footman so it can use it.", res.Name), nil
	})
}

// Setup implements Plugins.
func (m *PluginManager) Setup(ctx context.Context, req PluginRequest) (string, error) {
	return m.run(ctx, "setup", req, func(ctx context.Context, ins Installer, id string) (string, error) {
		res, err := ins.Setup(ctx, id)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is set up. Restart Footman to apply it.", res.Name), nil
	})
}

func (m *PluginManager) run(ctx context.Context, kind string, req PluginRequest, do func(context.Context, Installer, string) (string, error)) (string, error) {
	pv, err := m.Preview(ctx, req.ID)
	if err != nil {
		return "", err
	}
	if pv.Digest != req.Digest {
		return "", fmt.Errorf("%w: what this plugin does has changed since you looked at it; look again before confirming", ErrBadRequest)
	}
	if kind == "install" && pv.Installed {
		return "", fmt.Errorf("%w: %s is already installed", ErrBadRequest, pv.Name)
	}
	if kind == "setup" && !pv.Installed {
		return "", fmt.Errorf("%w: %s is not installed", ErrBadRequest, pv.Name)
	}
	input, secrets, err := m.answers(pv, req)
	if err != nil {
		return "", err
	}
	if err := m.begin(); err != nil {
		return "", err
	}
	j := m.newJob(kind, req.ID, req.Secrets)
	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobTimeout)
	j.cancel = cancel
	go func() {
		defer m.end()
		defer cancel()
		queue := secrets
		readSecret := func() (string, error) {
			if len(queue) == 0 {
				return "", io.EOF
			}
			v := queue[0]
			queue = queue[1:]
			return v, nil
		}
		ins := m.installer(bufio.NewReader(strings.NewReader(input)), j, readSecret)
		msg, err := do(jctx, ins, req.ID)
		j.finish(msg, err)
	}()
	return j.id, nil
}

// Enable implements Plugins.
func (m *PluginManager) Enable(ctx context.Context, id string) (string, error) {
	return m.change(id, func(ins Installer) error { return ins.Enable(ctx, id) })
}

// Disable implements Plugins.
func (m *PluginManager) Disable(ctx context.Context, id string) (string, error) {
	return m.change(id, func(ins Installer) error { return ins.Disable(ctx, id) })
}

// Remove implements Plugins.
func (m *PluginManager) Remove(ctx context.Context, id string, deleteData bool) (string, error) {
	return m.change(id, func(ins Installer) error {
		return ins.Remove(ctx, id, install.RemoveOptions{KeepData: !deleteData, DeleteData: deleteData})
	})
}

// change runs one quick change to an installed plugin and returns what the
// installer said.
func (m *PluginManager) change(id string, do func(Installer) error) (string, error) {
	if err := m.begin(); err != nil {
		return "", err
	}
	defer m.end()
	var out strings.Builder
	// A quick change asks nothing; an empty input makes any unexpected
	// question fail instead of waiting.
	ins := m.installer(bufio.NewReader(strings.NewReader("")), &out, nil)
	if err := do(ins); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadRequest, err)
	}
	return strings.TrimSpace(out.String()), nil
}

// job is one background install or setup.
type job struct {
	id, plugin, kind string
	secrets          []string
	cancel           context.CancelFunc

	mu    sync.Mutex
	log   []byte
	state string
	msg   string
	err   string
}

func (m *PluginManager) newJob(kind, plugin string, secrets map[string]string) *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs == nil {
		m.jobs = map[string]*job{}
	}
	m.seq++
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	j := &job{id: fmt.Sprintf("j%d-%s", m.seq, hex.EncodeToString(raw)), plugin: plugin, kind: kind, state: "running"}
	for _, s := range secrets {
		if len(strings.TrimSpace(s)) >= 3 {
			j.secrets = append(j.secrets, strings.TrimSpace(s))
		}
	}
	m.jobs[j.id] = j
	m.order = append(m.order, j.id)
	for len(m.order) > jobsKept {
		delete(m.jobs, m.order[0])
		m.order = m.order[1:]
	}
	return j
}

// Write collects what the installer prints. The log is capped, keeping the
// end.
func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.log = append(j.log, p...)
	if over := len(j.log) - jobLogCap; over > 0 {
		j.log = append([]byte(nil), j.log[over:]...)
	}
	return len(p), nil
}

func (j *job) finish(msg string, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err != nil {
		j.state, j.err = "failed", err.Error()
		return
	}
	j.state, j.msg = "done", msg
}

// view is the job as the page sees it. Every secret that was given is
// replaced by *** wherever it appears, even though the installer never
// prints one.
func (j *job) view() JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return JobView{ID: j.id, Plugin: j.plugin, Kind: j.kind, State: j.state,
		Log: j.redact(string(j.log)), Error: j.redact(j.err), Message: j.msg}
}

func (j *job) redact(s string) string {
	for _, sec := range j.secrets {
		s = strings.ReplaceAll(s, sec, "***")
	}
	return s
}

// Job implements Plugins.
func (m *PluginManager) Job(id string) (JobView, bool) {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j == nil {
		return JobView{}, false
	}
	return j.view(), true
}

// Cancel implements Plugins.
func (m *PluginManager) Cancel(id string) bool {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j == nil {
		return false
	}
	j.mu.Lock()
	running := j.state == "running"
	j.mu.Unlock()
	if running && j.cancel != nil {
		j.cancel()
	}
	return running
}

// settingLabel is the label of the setting with this key, or the key.
func settingLabel(settings []PluginSetting, key string) string {
	for _, s := range settings {
		if s.Key == key {
			return s.Label
		}
	}
	return key
}
