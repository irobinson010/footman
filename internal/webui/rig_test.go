package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	jobsfake "github.com/irobinson010/footman/internal/jobs/fake"
	llmfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/permissions"
	platformfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
	speechfake "github.com/irobinson010/footman/internal/speech/fake"
	"github.com/irobinson010/footman/internal/store"
)

const testConfig = `# my settings
version = 1

[dictation]
insert = "auto" # how text goes in
`

// fakeConfirms are the pending confirmations of the test daemon.
type fakeConfirms struct {
	mu       sync.Mutex
	pending  []permissions.Pending
	answered map[string]bool
}

func (f *fakeConfirms) Pending() []permissions.Pending {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]permissions.Pending(nil), f.pending...)
}

func (f *fakeConfirms) Answer(id string, allow bool, how string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.pending {
		if p.ID == id {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			if f.answered == nil {
				f.answered = map[string]bool{}
			}
			f.answered[id] = allow
			return nil
		}
	}
	return permissions.ErrNoRequest
}

type fakeActions struct{ entries []store.ActionEntry }

func (f fakeActions) RecentActions(_ context.Context, limit int) ([]store.ActionEntry, error) {
	if limit < len(f.entries) {
		return f.entries[:limit], nil
	}
	return f.entries, nil
}

// rig is a settings page in front of the real local API methods, backed by a
// pipeline of fakes and a real config file in a temp folder.
type rig struct {
	t        *testing.T
	srv      *Server
	pipeline *core.Pipeline
	rpc      *api.Client
	cfgPath  string
	dir      string
	confirms *fakeConfirms
	base     string // http://127.0.0.1:<port>
	port     int
	now      time.Time
	nowMu    sync.Mutex
}

type rigOpts struct {
	plugins  Plugins
	restart  func(context.Context) error
	rpc      func(RPC) RPC
	noActLog bool
	coach    api.Coach
}

func newRig(t *testing.T, edit ...func(*rigOpts)) *rig {
	t.Helper()
	var ro rigOpts
	for _, e := range edit {
		e(&ro)
	}
	r := &rig{t: t, dir: t.TempDir(), confirms: &fakeConfirms{}, now: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}

	plat, err := platformfake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	stt, _ := speechfake.NewSTT(registry.Map(nil))
	worker, _ := jobsfake.New(registry.Map(nil))
	model, _ := llmfake.New(registry.Map(nil))
	b := bus.New()
	r.pipeline, err = core.New(core.Deps{Bus: b, Platform: plat, STT: stt, LLM: model, Worker: worker}, core.Config{})
	if err != nil {
		t.Fatal(err)
	}
	r.cfgPath = filepath.Join(r.dir, "config.toml")
	if err := os.WriteFile(r.cfgPath, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.Deps{
		Pipeline: r.pipeline, Bus: b, Config: api.NewConfigFile(r.cfgPath, cfg), Confirm: r.confirms,
		Info: api.Info{Version: "test", Started: r.now, Implementations: map[string]string{"platform": "fake", "stt": "fake"},
			Socket: "/run/test.sock", ConfigPath: r.cfgPath,
			Accessibility: func(context.Context) string { return "off" }},
		Now: func() time.Time { return r.now.Add(90 * time.Second) },
	}
	if !ro.noActLog {
		deps.Actions = fakeActions{entries: []store.ActionEntry{
			{ID: 3, Time: r.now, Actor: "owner", Action: "fast_path", Tool: "open", Args: "{}", Result: "opened", Confirmation: "auto"},
			{ID: 2, Time: r.now, Actor: "api", Action: "setting", Tool: "quiet", Args: "off → on", Confirmation: "click"},
			{ID: 1, Time: r.now, Actor: "owner", Action: "tool", Tool: "weather", Confirmation: "auto"},
		}}
	}
	deps.Coach = ro.coach
	as := api.NewServer()
	api.Register(as, deps)
	a, c := net.Pipe()
	as.ServeConn(a)
	r.rpc = api.NewClient(c)

	var rpc RPC = r.rpc
	if ro.rpc != nil {
		rpc = ro.rpc(rpc)
	}
	r.srv, err = New(Options{
		RPC: rpc, Plugins: ro.plugins, TokenPath: filepath.Join(r.dir, "data", TokenFile),
		Restart: ro.restart, Now: func() time.Time { r.nowMu.Lock(); defer r.nowMu.Unlock(); return r.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	l, err := r.srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	r.port = l.Addr().(*net.TCPAddr).Port
	r.base = "http://127.0.0.1:" + strconv.Itoa(r.port)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = r.srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		<-served
		_ = r.rpc.Close()
		as.Close()
		r.pipeline.Close()
		b.Close()
	})
	return r
}

func (r *rig) advance(d time.Duration) {
	r.nowMu.Lock()
	r.now = r.now.Add(d)
	r.nowMu.Unlock()
}

// browser is a client with a cookie jar, like a person's browser tab.
type browser struct {
	t    *testing.T
	r    *rig
	c    *http.Client
	csrf string
}

func (r *rig) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return &browser{t: r.t, r: r, c: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

// login follows a fresh link, as the page's script does.
func (b *browser) login() {
	b.t.Helper()
	link, err := b.r.srv.Link("")
	if err != nil {
		b.t.Fatal(err)
	}
	code := codeOf(b.t, link)
	st, body := b.do(http.MethodPost, "/api/login", map[string]string{"code": code}, nil)
	if st != http.StatusOK {
		b.t.Fatalf("login: %d %s", st, body)
	}
	_, body = b.do(http.MethodGet, "/api/session", nil, nil)
	var s struct{ CSRF string }
	if err := json.Unmarshal([]byte(body), &s); err != nil || s.CSRF == "" {
		b.t.Fatalf("session: %v %s", err, body)
	}
	b.csrf = s.CSRF
}

func codeOf(t *testing.T, link string) string {
	t.Helper()
	_, frag, ok := strings.Cut(link, "#")
	if !ok {
		t.Fatalf("link %q has no fragment", link)
	}
	q, err := url.ParseQuery(frag)
	if err != nil || q.Get("login") == "" {
		t.Fatalf("link %q has no login code", link)
	}
	return q.Get("login")
}

// do sends a request. JSON requests carry the CSRF token when the browser
// has one; extra headers replace anything. A header set to "-" is removed.
func (b *browser) do(method, path string, body any, hdr map[string]string) (int, string) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, b.r.base+path, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		if b.csrf != "" {
			req.Header.Set("X-CSRF-Token", b.csrf)
		}
	}
	for k, v := range hdr {
		switch {
		case v == "-":
			req.Header.Del(k)
		case strings.EqualFold(k, "Host"):
			req.Host = v
		default:
			req.Header.Set(k, v)
		}
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// get decodes a successful JSON GET into v.
func (b *browser) get(path string, v any) {
	b.t.Helper()
	st, body := b.do(http.MethodGet, path, nil, nil)
	if st != http.StatusOK {
		b.t.Fatalf("GET %s: %d %s", path, st, body)
	}
	if err := json.Unmarshal([]byte(body), v); err != nil {
		b.t.Fatalf("GET %s: %v in %s", path, err, body)
	}
}

// post sends a JSON POST and returns the status and body.
func (b *browser) post(path string, body any) (int, string) {
	b.t.Helper()
	return b.do(http.MethodPost, path, body, nil)
}

func (r *rig) configText() string {
	r.t.Helper()
	raw, err := os.ReadFile(r.cfgPath)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
