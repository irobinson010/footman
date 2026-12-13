package webui

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Plugins manages plugins for the page. PluginManager implements it over
// the plugin installer (ADR-0056); tests use a fake.
type Plugins interface {
	// List returns the installed plugins and those that can be installed.
	List(ctx context.Context) ([]PluginView, error)
	// Preview describes what installing or setting up a plugin will do,
	// without doing any of it.
	Preview(ctx context.Context, id string) (*PluginPreview, error)
	// Install starts installing a plugin, and Setup starts its setup step
	// again. Both run on in the background and report through Job. The
	// request is refused unless it carries the digest Preview returned, so
	// what is installed is what was shown.
	Install(ctx context.Context, req PluginRequest) (jobID string, err error)
	Setup(ctx context.Context, req PluginRequest) (jobID string, err error)
	// Enable, Disable and Remove change an installed plugin at once and say
	// what happened.
	Enable(ctx context.Context, id string) (string, error)
	Disable(ctx context.Context, id string) (string, error)
	Remove(ctx context.Context, id string, deleteData bool) (string, error)
	// Job reports a background install or setup.
	Job(id string) (JobView, bool)
	// Cancel stops one.
	Cancel(id string) bool
}

// ErrBadRequest marks an error that is the caller's to fix; its text is
// shown to the person.
var ErrBadRequest = errors.New("bad request")

// PluginView is a plugin as the page shows it.
type PluginView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	// State is "on", "off", "needs setup" or "available".
	State     string `json:"state"`
	Installed bool   `json:"installed"`
	// Permissions says what the plugin asks for, in plain words, one line
	// each.
	Permissions []string `json:"permissions"`
	// Requires lists programs the plugin needs.
	Requires []string `json:"requires"`
	// Tools lists the plugin's tools and the level of each.
	Tools []string `json:"tools"`
	// Settings are the values the plugin asks for when installed or set up.
	Settings []PluginSetting `json:"settings"`
	// Missing lists required settings that have no value yet.
	Missing []string `json:"missing"`
	// SetupStep says what the plugin's own setup step does ("" if it has
	// none).
	SetupStep string `json:"setup_step,omitempty"`
}

// PluginSetting is one value a plugin asks for.
type PluginSetting struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Type is "string", "secret", "bool", "int", "float" or "string-list".
	Type string `json:"type"`
	// HasValue is true when a value is already stored. The value itself is
	// never sent to the page, and a secret's never leaves the keychain.
	HasValue bool `json:"has_value"`
	Default  any  `json:"default,omitempty"`
	// Optional: the plugin works without it, so it may be left blank.
	Optional bool `json:"optional,omitempty"`
	// Needs is another setting that must be filled in for this one to be
	// used (a second email account's address needs its name).
	Needs string `json:"needs,omitempty"`
}

// PluginPreview is what installing a plugin will do, shown before the person
// confirms.
type PluginPreview struct {
	PluginView
	// Summary is the plain-words approval text the terminal shows too.
	Summary []string `json:"summary"`
	// Downloads are the programs that will be fetched if not already
	// installed, with the address and the pinned checksum of each.
	Downloads []Download `json:"downloads"`
	// Digest identifies exactly this description; Install must send it back.
	Digest string `json:"digest"`
	// TerminalSetup is true when the plugin has a setup step. It runs here
	// and its output is shown, but it cannot ask questions.
	TerminalSetup bool `json:"terminal_setup"`
}

// Download is one program a plugin needs that Footman may fetch.
type Download struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	// Fetchable is false when there is no download for this computer, so
	// the program must already be installed.
	Fetchable bool `json:"fetchable"`
}

// PluginRequest asks to install a plugin or set it up again.
type PluginRequest struct {
	ID string `json:"-"`
	// Confirm is the person's explicit yes to what the preview showed.
	Confirm bool `json:"confirm"`
	// Digest must be the preview's.
	Digest string `json:"digest"`
	// Settings are the answers to the plugin's non-secret questions, as
	// typed. A blank answer keeps the stored value or the default.
	Settings map[string]string `json:"settings"`
	// Secrets are answers to its secret questions. They go straight to the
	// keychain: they are never logged, stored by the page or sent back.
	Secrets map[string]string `json:"secrets"`
}

// JobView is a background install or setup.
type JobView struct {
	ID     string `json:"id"`
	Plugin string `json:"plugin"`
	Kind   string `json:"kind"`
	// State is "running", "done" or "failed".
	State string `json:"state"`
	// Log is what the install printed, with every secret replaced by ***.
	Log   string `json:"log"`
	Error string `json:"error,omitempty"`
	// Message says what to do next when the job is done.
	Message string `json:"message,omitempty"`
}

func (s *Server) plugins(w http.ResponseWriter) Plugins {
	if s.o.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugins are not available here")
		return nil
	}
	return s.o.Plugins
}

func (s *Server) pluginErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBadRequest) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

func (s *Server) pluginsList(w http.ResponseWriter, r *http.Request) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	list, err := p.List(ctx)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if list == nil {
		list = []PluginView{}
	}
	out := map[string]any{"plugins": list, "restart_needed": s.restartList()}
	if pp := s.pluginPolicies(r.Context()); pp != nil {
		out["policies"] = pp
	}
	writeJSON(w, http.StatusOK, out)
}

// pluginID returns the plugin id of the request, refusing anything that is
// not a plain id (a path, say): the page installs only by name.
func pluginID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !pluginIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "not a plugin id")
		return "", false
	}
	return id, true
}

func (s *Server) pluginPreview(w http.ResponseWriter, r *http.Request) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	pv, err := p.Preview(ctx, id)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

// startJob handles install and setup, which are alike.
func (s *Server) startJob(w http.ResponseWriter, r *http.Request, start func(Plugins, context.Context, PluginRequest) (string, error)) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var req PluginRequest
	if !decode(w, r, &req) {
		return
	}
	req.ID = id
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, "confirm what the plugin will do first")
		return
	}
	// The job outlives this request, so it is not tied to it.
	job, err := start(p, context.WithoutCancel(r.Context()), req)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) pluginInstall(w http.ResponseWriter, r *http.Request) {
	s.startJob(w, r, func(p Plugins, ctx context.Context, req PluginRequest) (string, error) { return p.Install(ctx, req) })
}

func (s *Server) pluginSetup(w http.ResponseWriter, r *http.Request) {
	s.startJob(w, r, func(p Plugins, ctx context.Context, req PluginRequest) (string, error) { return p.Setup(ctx, req) })
}

func (s *Server) pluginEnable(w http.ResponseWriter, r *http.Request) {
	s.pluginSwitch(w, r, func(p Plugins, ctx context.Context, id string) (string, error) { return p.Enable(ctx, id) })
}

func (s *Server) pluginDisable(w http.ResponseWriter, r *http.Request) {
	s.pluginSwitch(w, r, func(p Plugins, ctx context.Context, id string) (string, error) { return p.Disable(ctx, id) })
}

func (s *Server) pluginSwitch(w http.ResponseWriter, r *http.Request, do func(Plugins, context.Context, string) (string, error)) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	msg, err := do(p, ctx, id)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.needsRestart("a plugin was switched on or off")
	writeJSON(w, http.StatusOK, map[string]any{"message": msg, "restart_needed": s.restartList()})
}

func (s *Server) pluginRemove(w http.ResponseWriter, r *http.Request) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var req struct {
		Confirm    bool `json:"confirm"`
		DeleteData bool `json:"delete_data"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, "confirm the removal")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	msg, err := p.Remove(ctx, id, req.DeleteData)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.needsRestart("a plugin was removed")
	writeJSON(w, http.StatusOK, map[string]any{"message": msg, "restart_needed": s.restartList()})
}

func (s *Server) jobGet(w http.ResponseWriter, r *http.Request) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	j, ok := p.Job(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "no such job")
		return
	}
	if j.State == "done" {
		s.needsRestart("a plugin was installed or set up")
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request) {
	p := s.plugins(w)
	if p == nil {
		return
	}
	if !p.Cancel(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, "no such running job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}
