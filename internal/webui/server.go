// Package webui is the local settings page (ADR-0072): an HTTP server bound
// to 127.0.0.1 only, serving the plain HTML, CSS and JavaScript in the web
// package and a small JSON API for it. The API calls the daemon's own local
// JSON-RPC methods (internal/api) for status, config, confirmations and the
// action log, and the plugin installer for plugins, so there is one
// implementation of each.
//
// Nothing here is reachable without signing in. A page is opened with a
// one-time login link (Server.Link) that sets a session cookie; every
// request is checked for a loopback Host and Origin, and every request that
// changes something carries a CSRF token and JSON content.
package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/web"
)

// RPC calls the daemon's local JSON-RPC methods. *api.Client implements it.
type RPC interface {
	Call(ctx context.Context, method string, params, result any) error
}

// Options configure a Server.
type Options struct {
	// RPC calls the daemon's own API. Required.
	RPC RPC
	// Plugins manages plugins; nil makes the Plugins page say they are not
	// available.
	Plugins Plugins
	// TokenPath is where the per-install token lives (mode 0600). Required.
	TokenPath string
	// Port is the port on 127.0.0.1; 0 picks a free one.
	Port int
	// Restart starts a restart of Footman and returns at once; nil means
	// there is no restart button.
	Restart func(ctx context.Context) error
	// Names are, per section of wildcard keys (such as "ai.providers"),
	// names the settings form offers rows for before any of their keys is
	// set, so a provider can be set up from the page.
	Names map[string][]string
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Logf logs one line; secrets and answers never go in it.
	Logf func(format string, args ...any)
}

// Server is the settings page.
type Server struct {
	o       Options
	auth    *auth
	handler http.Handler
	port    atomic.Int32

	mu             sync.Mutex
	restartReasons []string
	// pending are the restart-only settings that differ from the ones the
	// daemon started with, as the daemon last said (restart_pending).
	pending []string
}

// New makes a Server, creating the install token when there is none.
func New(o Options) (*Server, error) {
	if o.RPC == nil || o.TokenPath == "" {
		return nil, errors.New("webui: RPC and TokenPath are required")
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	key, err := loadToken(o.TokenPath)
	if err != nil {
		return nil, fmt.Errorf("web UI token: %w", err)
	}
	s := &Server{o: o, auth: newAuth(key, o.Now)}
	s.handler = s.routes()
	return s, nil
}

// Handler is the whole site, for httptest and Serve.
func (s *Server) Handler() http.Handler { return s.handler }

// Listen binds the settings page's port on 127.0.0.1, and only there: never
// another interface, whatever the config says.
func (s *Server) Listen() (net.Listener, error) {
	l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.o.Port)))
	if err != nil {
		return nil, err
	}
	tcp, ok := l.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		_ = l.Close()
		return nil, fmt.Errorf("webui: refusing to serve on %v: not a loopback address", l.Addr())
	}
	s.port.Store(int32(tcp.Port))
	return l, nil
}

// Serve serves on l until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	err := srv.Serve(l)
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// URL is the address of the page, without a login: "http://127.0.0.1:PORT/",
// or "" while the server is not listening. It opens nothing by itself; use
// Link for an address that signs in.
func (s *Server) URL() string {
	port := s.port.Load()
	if port == 0 {
		return ""
	}
	return "http://127.0.0.1:" + strconv.Itoa(int(port)) + "/"
}

// Link makes the address that opens the page signed in: the page on
// 127.0.0.1 with a login code that works once, for a minute, in the
// fragment (which is never sent to any server). section is one of
// core.Sections, or "" for the first.
func (s *Server) Link(section string) (string, error) {
	port := s.port.Load()
	if port == 0 {
		return "", errors.New("the settings page is not running")
	}
	if section != "" && !slices.Contains(core.Sections(), section) {
		return "", fmt.Errorf("unknown section %q (want one of %s)", section, strings.Join(core.Sections(), ", "))
	}
	code, err := s.auth.newCode()
	if err != nil {
		return "", err
	}
	frag := url.Values{"login": {code}}
	if section != "" {
		frag.Set("page", section)
	}
	return "http://127.0.0.1:" + strconv.Itoa(int(port)) + "/#" + frag.Encode(), nil
}

// NeedsRestart records that something changed that takes effect when
// Footman restarts.
func (s *Server) needsRestart(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.restartReasons, reason) {
		s.restartReasons = append(s.restartReasons, reason)
	}
}

// setPending records the daemon's list of settings waiting for a restart,
// which replaces the last one: a setting changed back drops out of it.
func (s *Server) setPending(keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = slices.Clone(keys)
}

func (s *Server) restartList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.restartReasons)
	for _, k := range s.pending {
		out = append(out, k+" changed")
	}
	return out
}

// sessionCookie is the cookie's name.
const sessionCookie = "footman_ui"

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(web.Static()))
	mux.HandleFunc("POST /api/login", s.login)
	authed := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, s.requireSession(h))
	}
	authed("GET /api/session", s.sessionInfo)
	authed("GET /api/status", s.status)
	authed("POST /api/listening", s.listening)
	authed("POST /api/restart", s.restart)
	authed("GET /api/actions", s.actions)
	authed("GET /api/permissions", s.permissions)
	authed("POST /api/permissions/override", s.permissionOverride)
	authed("POST /api/confirm", s.confirm)
	authed("POST /api/voice/{action}", s.voiceAction)
	authed("GET /api/settings", s.settingsGet)
	authed("POST /api/settings", s.settingsSet)
	authed("GET /api/profiles", s.profilesGet)
	authed("POST /api/profiles", s.profileCreate)
	authed("POST /api/profiles/{name}/activate", s.profileActivate)
	authed("POST /api/profiles/{name}/remove", s.profileRemove)
	authed("POST /api/profiles/{name}/unset", s.profileUnset)
	authed("GET /api/coaching", s.coachingGet)
	authed("POST /api/coaching/forget", s.coachingForget)
	authed("GET /api/plugins", s.pluginsList)
	authed("GET /api/plugins/{id}/preview", s.pluginPreview)
	authed("POST /api/plugins/{id}/install", s.pluginInstall)
	authed("POST /api/plugins/{id}/setup", s.pluginSetup)
	authed("POST /api/plugins/{id}/enable", s.pluginEnable)
	authed("POST /api/plugins/{id}/disable", s.pluginDisable)
	authed("POST /api/plugins/{id}/remove", s.pluginRemove)
	authed("GET /api/jobs/{id}", s.jobGet)
	authed("POST /api/jobs/{id}/cancel", s.jobCancel)
	return s.guard(mux)
}

// csp allows only the page's own files. Scripts and styles are never inline.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// guard puts the headers on every response and refuses requests that did not
// come from the page itself: a Host that is not this computer's loopback
// name (DNS rebinding), and, for the API, a cross-site Origin or fetch.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")

		if !s.hostOK(r.Host) {
			writeError(w, http.StatusForbidden, "this page is only served for 127.0.0.1 and localhost")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				writeError(w, http.StatusForbidden, "cross-site request refused")
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !s.originOK(o) {
				writeError(w, http.StatusForbidden, "cross-origin request refused")
				return
			}
			if !safeMethod(r.Method) && !isJSON(r.Header.Get("Content-Type")) {
				writeError(w, http.StatusUnsupportedMediaType, "send application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func isJSON(contentType string) bool {
	t, _, _ := strings.Cut(contentType, ";")
	return strings.EqualFold(strings.TrimSpace(t), "application/json")
}

// hostOK accepts the names a browser on this computer uses for it. A port, if
// given, must be the one served on; with a name that merely resolves to
// 127.0.0.1 (a rebinding attacker's), the name is what fails.
func (s *Server) hostOK(host string) bool {
	name, port, err := net.SplitHostPort(host)
	if err != nil {
		name, port = host, ""
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name != "127.0.0.1" && name != "localhost" {
		return false
	}
	if p := s.port.Load(); p != 0 && port != "" && port != strconv.Itoa(int(p)) {
		return false
	}
	return true
}

// originOK accepts an Origin that is this page's own.
func (s *Server) originOK(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.Path != "" && u.Path != "/" {
		return false
	}
	return s.hostOK(u.Host)
}

// requireSession lets a request through only with a valid session cookie,
// and, when it changes something, the CSRF token issued for that session.
func (s *Server) requireSession(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || !s.auth.validSession(c.Value) {
			writeError(w, http.StatusUnauthorized, "not signed in: open the page again with `footman ui` or by saying \"open settings\"")
			return
		}
		if !safeMethod(r.Method) && !s.auth.validCSRF(c.Value, r.Header.Get("X-CSRF-Token")) {
			writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
			return
		}
		next(w, r)
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !s.auth.useCode(req.Code) {
		writeError(w, http.StatusUnauthorized, "that link has expired or was already used: open the page again with `footman ui` or by saying \"open settings\"")
		return
	}
	v := s.auth.newSession()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: v, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL / time.Second),
	})
	writeJSON(w, http.StatusOK, map[string]any{"csrf": s.auth.csrf(v)})
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie(sessionCookie)
	writeJSON(w, http.StatusOK, map[string]any{
		"csrf":     s.auth.csrf(c.Value),
		"sections": core.Sections(),
		"restart":  s.o.Restart != nil,
	})
}

// call makes a JSON-RPC call for a request, writing the error response itself
// when it fails.
func (s *Server) call(w http.ResponseWriter, r *http.Request, method string, params, result any) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.o.RPC.Call(ctx, method, params, result); err != nil {
		writeRPCError(w, err)
		return false
	}
	return true
}

func writeRPCError(w http.ResponseWriter, err error) {
	var ae *api.Error
	if errors.As(err, &ae) {
		code := http.StatusInternalServerError
		switch ae.Code {
		case api.CodeInvalidParams:
			code = http.StatusBadRequest
		case api.CodeNotFound:
			code = http.StatusNotFound
		case api.CodeUnavailable:
			code = http.StatusServiceUnavailable
		case api.CodeBusy:
			code = http.StatusConflict
		}
		writeError(w, code, ae.Message)
		return
	}
	writeError(w, http.StatusBadGateway, "Footman's local API did not answer: "+err.Error())
}

// StatusView is what GET /api/status returns.
type StatusView struct {
	Version       string            `json:"version"`
	State         string            `json:"state"`
	UptimeSeconds float64           `json:"uptime_seconds"`
	Microphone    string            `json:"microphone"`
	MicrophoneErr string            `json:"microphone_error,omitempty"`
	Muted         bool              `json:"muted"`
	WakeListening bool              `json:"wake_listening"`
	Quiet         bool              `json:"quiet"`
	Persona       string            `json:"persona"`
	Engines       map[string]string `json:"engines"`
	STTPath       string            `json:"stt_path,omitempty"`
	Jobs          []string          `json:"jobs"`
	Hotkeys       []api.HotkeyInfo  `json:"hotkeys"`
	DevFakes      bool              `json:"dev_fakes"`
	Screen        ScreenView        `json:"screen_control"`
	RestartNeeded []string          `json:"restart_needed"`
}

// ScreenView is the state of screen control, with how to turn it on.
type ScreenView struct {
	// Setting is handsfree.accessibility: off, auto or on.
	Setting string `json:"setting"`
	// Text is the daemon's one-line report of it.
	Text string `json:"text"`
	// Enable and Disable are the terminal commands that change it; the page
	// cannot, because they write desktop launcher overrides (ADR-0062).
	Enable  string `json:"enable_command"`
	Disable string `json:"disable_command"`
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	var st api.StatusResult
	if !s.call(w, r, "status.get", nil, &st) {
		return
	}
	v := StatusView{
		Version: st.Version, State: st.State, UptimeSeconds: st.UptimeSeconds,
		Microphone: string(st.Microphone.State), MicrophoneErr: st.Microphone.Error,
		Muted: st.Muted, WakeListening: st.WakeListening, Quiet: st.Quiet,
		Engines: st.Implementations, STTPath: st.STTPath, Jobs: st.Jobs,
		Hotkeys: st.Hotkeys, DevFakes: st.DevFakes, RestartNeeded: s.restartList(),
		Screen: ScreenView{
			Text: st.Accessibility, Enable: "footman a11y enable", Disable: "footman a11y disable",
		},
	}
	if v.Engines == nil {
		v.Engines = map[string]string{}
	}
	if v.Jobs == nil {
		v.Jobs = []string{}
	}
	if v.Hotkeys == nil {
		v.Hotkeys = []api.HotkeyInfo{}
	}
	// Best effort: a missing value leaves the field empty rather than
	// failing the whole page.
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var cv api.ConfigValue
	if s.o.RPC.Call(ctx, "config.get", api.ConfigGetParams{Key: "personas.default"}, &cv) == nil {
		v.Persona, _ = cv.Value.(string)
	}
	if s.o.RPC.Call(ctx, "config.get", api.ConfigGetParams{Key: "handsfree.accessibility"}, &cv) == nil {
		v.Screen.Setting, _ = cv.Value.(string)
	}
	writeJSON(w, http.StatusOK, v)
}

// listening switches wake-word listening (which also reopens the microphone
// after a stop) and quiet mode.
func (s *Server) listening(w http.ResponseWriter, r *http.Request) {
	var p api.ListeningParams
	if !decode(w, r, &p) {
		return
	}
	var res api.ListeningResult
	if s.call(w, r, "system.set_listening", p, &res) {
		writeJSON(w, http.StatusOK, res)
	}
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if !decode(w, r, &req) {
		return
	}
	if s.o.Restart == nil {
		writeError(w, http.StatusNotImplemented, "Footman was not started by its service, so it cannot restart itself: restart it yourself")
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, "confirm the restart")
		return
	}
	if err := s.o.Restart(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"restarting": true})
}

func (s *Server) actions(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if q := r.URL.Query().Get("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > api.MaxActionsLimit {
			writeError(w, http.StatusBadRequest, "limit must be a number from 1 to "+strconv.Itoa(api.MaxActionsLimit))
			return
		}
		limit = n
	}
	var res api.ActionsResult
	if s.call(w, r, "actions.list", api.ActionsParams{Limit: limit}, &res) {
		writeJSON(w, http.StatusOK, res)
	}
}

// decode reads a small JSON body into v, refusing unknown fields.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return true // no body: the zero value
		}
		writeError(w, http.StatusBadRequest, "bad request body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
