package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins/install"
)

// fakePlugins is a Plugins that records what it is asked.
type fakePlugins struct {
	mu      sync.Mutex
	list    []PluginView
	calls   []string
	reqs    []PluginRequest
	failure error
}

func (f *fakePlugins) record(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

func (f *fakePlugins) List(context.Context) ([]PluginView, error) { return f.list, f.failure }
func (f *fakePlugins) Preview(_ context.Context, id string) (*PluginPreview, error) {
	f.record("preview " + id)
	return &PluginPreview{PluginView: PluginView{ID: id, Name: id}, Digest: "d1"}, f.failure
}
func (f *fakePlugins) Install(_ context.Context, r PluginRequest) (string, error) {
	f.record("install " + r.ID)
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	return "j1", f.failure
}
func (f *fakePlugins) Setup(_ context.Context, r PluginRequest) (string, error) {
	f.record("setup " + r.ID)
	return "j2", f.failure
}
func (f *fakePlugins) Enable(_ context.Context, id string) (string, error) {
	f.record("enable " + id)
	return "on", f.failure
}
func (f *fakePlugins) Disable(_ context.Context, id string) (string, error) {
	f.record("disable " + id)
	return "off", f.failure
}
func (f *fakePlugins) Remove(_ context.Context, id string, del bool) (string, error) {
	f.record(fmt.Sprintf("remove %s %v", id, del))
	return "gone", f.failure
}
func (f *fakePlugins) Job(id string) (JobView, bool) {
	if id == "j1" {
		return JobView{ID: id, State: "done", Message: "ok"}, true
	}
	return JobView{}, false
}
func (f *fakePlugins) Cancel(id string) bool { return id == "j1" }

func TestPluginRoutes(t *testing.T) {
	fp := &fakePlugins{list: []PluginView{{ID: "mail", Name: "Mail", State: "on", Installed: true}}}
	r := newRig(t, func(o *rigOpts) { o.plugins = fp })
	b := r.browser()
	b.login()

	var list struct{ Plugins []PluginView }
	b.get("/api/plugins", &list)
	if len(list.Plugins) != 1 || list.Plugins[0].ID != "mail" {
		t.Errorf("list = %+v", list)
	}

	// Install needs the explicit confirm, and only the person's own click.
	if st, _ := b.post("/api/plugins/mail/install", map[string]any{"digest": "d1"}); st != http.StatusBadRequest {
		t.Errorf("install without confirm: %d, want 400", st)
	}
	if st, _ := b.post("/api/plugins/mail/remove", map[string]any{}); st != http.StatusBadRequest {
		t.Errorf("remove without confirm: %d, want 400", st)
	}
	for _, c := range fp.calls {
		if strings.HasPrefix(c, "install") || strings.HasPrefix(c, "remove") {
			t.Errorf("%q ran without the confirm", c)
		}
	}
	if st, body := b.post("/api/plugins/mail/install", map[string]any{"confirm": true, "digest": "d1", "settings": map[string]string{"address": "a@b.c"}, "secrets": map[string]string{"password": "p"}}); st != http.StatusAccepted {
		t.Fatalf("install: %d %s", st, body)
	}
	if len(fp.reqs) != 1 || fp.reqs[0].ID != "mail" || fp.reqs[0].Digest != "d1" || fp.reqs[0].Secrets["password"] != "p" {
		t.Errorf("install request = %+v", fp.reqs)
	}
	b.post("/api/plugins/mail/enable", nil)
	b.post("/api/plugins/mail/disable", nil)
	if st, _ := b.post("/api/plugins/mail/remove", map[string]any{"confirm": true, "delete_data": true}); st != http.StatusOK {
		t.Errorf("remove: %d", st)
	}
	want := []string{"install mail", "enable mail", "disable mail", "remove mail true"}
	if strings.Join(fp.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v, want %v", fp.calls, want)
	}

	// Only plain ids: never a path.
	for _, id := range []string{"..", "a%2Fb", "%2E%2E%2Fetc", "Mail", "a_b", "-x"} {
		if st, _ := b.do("GET", "/api/plugins/"+id+"/preview", nil, nil); st != http.StatusBadRequest && st != http.StatusNotFound && st != http.StatusMovedPermanently {
			t.Errorf("preview of %q: %d, want a refusal", id, st)
		}
	}
	if len(fp.calls) != len(want) {
		t.Errorf("a bad id reached the plugin manager: %v", fp.calls)
	}

	var job JobView
	b.get("/api/jobs/j1", &job)
	if job.State != "done" {
		t.Errorf("job = %+v", job)
	}
	if st, _ := b.do("GET", "/api/jobs/zzz", nil, nil); st != http.StatusNotFound {
		t.Errorf("unknown job: %d", st)
	}
	var s StatusView
	b.get("/api/status", &s)
	if len(s.RestartNeeded) == 0 {
		t.Error("plugin changes did not ask for a restart")
	}
}

func TestPluginErrorsAreShown(t *testing.T) {
	fp := &fakePlugins{failure: fmt.Errorf("%w: it is not installed", ErrBadRequest)}
	r := newRig(t, func(o *rigOpts) { o.plugins = fp })
	b := r.browser()
	b.login()
	st, body := b.post("/api/plugins/mail/enable", nil)
	if st != http.StatusBadRequest || !strings.Contains(body, "it is not installed") {
		t.Errorf("%d %s", st, body)
	}
}

func TestNoPluginBackend(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	if st, _ := b.do("GET", "/api/plugins", nil, nil); st != http.StatusServiceUnavailable {
		t.Errorf("no plugins: %d, want 503", st)
	}
}

// ---------- the real manager, with a fake installer ----------

const mailManifest = `[plugin]
id = "mailer"
name = "Mailer"
version = "0.1.0"
description = "Reads and sends mail"
footman = ">=0.1"

[run]
command = ["./bin/mailer"]

[permissions]
network = ["mail.example.com"]
filesystem = { read = ["~/Mail"], write = [] }

[config.address]
type = "string"
required = true
prompt = "Your address"

[config.password]
type = "secret"
required = true
prompt = "App password"

[config.nickname]
type = "string"
description = "optional"

[[requires]]
name = "helper"
description = "a helper program"
check = { command = ["helper", "--version"] }

[[requires.install]]
os = "linux"
arch = "amd64"
url = "https://downloads.example.com/helper-1.0.tar.gz"
sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
binary = "helper"

[setup]
command = ["./bin/mailer", "setup"]
description = "tests the sign-in"

[[tools]]
name = "send"
permission = "outward"
`

// fakeInstaller stands in for the terminal installer: it asks its questions
// the way the real one does, through In and ReadSecret, and echoes the
// secret into its output so the page's redaction is tested.
type fakeInstaller struct {
	in         *bufio.Reader
	out        io.Writer
	readSecret func() (string, error)
	w          *fakeWorld
}

type fakeWorld struct {
	mu        sync.Mutex
	installs  []install.Options
	address   string
	secret    string
	hold      chan struct{} // when set, Install waits for it or for cancellation
	entered   chan struct{}
	changes   []string
	removeOpt install.RemoveOptions
}

func (f *fakeInstaller) Install(ctx context.Context, arg string, o install.Options) (*install.Result, error) {
	f.w.mu.Lock()
	f.w.installs = append(f.w.installs, o)
	f.w.mu.Unlock()
	line, err := f.in.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("no address: %w", err)
	}
	sec, err := f.readSecret()
	if err != nil {
		return nil, fmt.Errorf("no password: %w", err)
	}
	f.w.mu.Lock()
	f.w.address, f.w.secret = strings.TrimSpace(line), sec
	f.w.mu.Unlock()
	_, _ = fmt.Fprintf(f.out, "App password (typing is hidden): \nsetup saw %s\n", sec)
	if f.w.hold != nil {
		close(f.w.entered)
		select {
		case <-f.w.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &install.Result{ID: arg, Name: "Mailer", Enabled: true}, nil
}
func (f *fakeInstaller) Setup(context.Context, string) (*install.Result, error) {
	return &install.Result{ID: "mailer", Name: "Mailer"}, nil
}
func (f *fakeInstaller) Enable(_ context.Context, id string) error {
	f.w.changes = append(f.w.changes, "enable "+id)
	_, _ = fmt.Fprintf(f.out, "Mailer is switched on. Restart Footman so it can use it.\n")
	return nil
}
func (f *fakeInstaller) Disable(_ context.Context, id string) error {
	f.w.changes = append(f.w.changes, "disable "+id)
	return errors.New("boom")
}
func (f *fakeInstaller) Remove(_ context.Context, id string, o install.RemoveOptions) error {
	f.w.changes = append(f.w.changes, "remove "+id)
	f.w.removeOpt = o
	return nil
}
func (f *fakeInstaller) List() ([]install.Entry, error) {
	return []install.Entry{{ID: "mailer", Name: "Mailer", Version: "0.1.0", Description: "Reads and sends mail", State: "available"}}, nil
}

func newManager(t *testing.T) (*PluginManager, *fakeWorld) {
	t.Helper()
	dir := t.TempDir()
	pdir := filepath.Join(dir, "plugins", "mailer")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "footman.toml"), []byte(mailManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &fakeWorld{}
	m := &PluginManager{
		Base: install.Installer{
			DataDir: filepath.Join(dir, "data"), ConfigPath: filepath.Join(dir, "config.toml"),
			Secrets: &memSecrets{m: map[string]string{}}, PluginDirs: []string{filepath.Join(dir, "plugins")},
			GOOS: "linux", GOARCH: "amd64", CoreVersion: "0.1.0",
		},
		New: func(in *bufio.Reader, out io.Writer, rs func() (string, error)) Installer {
			return &fakeInstaller{in: in, out: out, readSecret: rs, w: w}
		},
	}
	return m, w
}

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Get(_ context.Context, k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[k]; ok {
		return v, nil
	}
	return "", errors.New("not found")
}
func (s *memSecrets) Set(_ context.Context, k, v string) error {
	s.mu.Lock()
	s.m[k] = v
	s.mu.Unlock()
	return nil
}
func (s *memSecrets) Delete(_ context.Context, k string) error {
	s.mu.Lock()
	delete(s.m, k)
	s.mu.Unlock()
	return nil
}

func TestPreviewShowsWhatWillHappen(t *testing.T) {
	m, _ := newManager(t)
	pv, err := m.Preview(context.Background(), "mailer")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Name != "Mailer" || pv.Installed || pv.State != "available" {
		t.Errorf("preview = %+v", pv.PluginView)
	}
	if len(pv.Downloads) != 1 || pv.Downloads[0].URL != "https://downloads.example.com/helper-1.0.tar.gz" ||
		pv.Downloads[0].SHA256 != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" || !pv.Downloads[0].Fetchable {
		t.Errorf("downloads = %+v", pv.Downloads)
	}
	text := strings.Join(pv.Summary, "\n")
	for _, want := range []string{"mail.example.com", "~/Mail", "App password", "tests the sign-in", "send"} {
		if !strings.Contains(text, want) {
			t.Errorf("summary lacks %q:\n%s", want, text)
		}
	}
	if !pv.TerminalSetup || pv.Digest == "" {
		t.Errorf("terminal setup = %v, digest = %q", pv.TerminalSetup, pv.Digest)
	}
	// Only the questions the installer asks: required ones.
	if len(pv.Settings) != 2 || pv.Settings[0].Key != "address" || pv.Settings[1].Key != "password" || pv.Settings[1].Type != "secret" {
		t.Errorf("settings = %+v", pv.Settings)
	}
	if len(pv.Missing) != 2 {
		t.Errorf("missing = %v", pv.Missing)
	}
	again, _ := m.Preview(context.Background(), "mailer")
	if again.Digest != pv.Digest {
		t.Error("the digest changes between identical previews")
	}
	// Only plugins that came with Footman, never a path.
	for _, id := range []string{"nope", "../mailer", "/tmp"} {
		if _, err := m.Preview(context.Background(), id); !errors.Is(err, ErrBadRequest) {
			t.Errorf("Preview(%q) = %v, want a bad request", id, err)
		}
	}
}

func waitJob(t *testing.T, m *PluginManager, id string) JobView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := m.Job(id); ok && j.State != "running" {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the job did not finish")
	return JobView{}
}

func TestInstallFeedsTheFormToTheInstallerAndNeverEchoesTheSecret(t *testing.T) {
	m, w := newManager(t)
	ctx := context.Background()
	pv, _ := m.Preview(ctx, "mailer")
	const secret = "s3cret-app-password"

	good := PluginRequest{ID: "mailer", Confirm: true, Digest: pv.Digest,
		Settings: map[string]string{"address": "me@example.com"}, Secrets: map[string]string{"password": secret}}

	// What was shown is what is approved.
	bad := good
	bad.Digest = "something-else"
	if _, err := m.Install(ctx, bad); !errors.Is(err, ErrBadRequest) {
		t.Errorf("wrong digest: %v, want a bad request", err)
	}
	for name, mut := range map[string]func(*PluginRequest){
		"missing address":  func(r *PluginRequest) { r.Settings = nil },
		"missing password": func(r *PluginRequest) { r.Secrets = nil },
		"multi-line":       func(r *PluginRequest) { r.Settings = map[string]string{"address": "a\nb"} },
		"unknown setting":  func(r *PluginRequest) { r.Settings = map[string]string{"address": "a@b.c", "evil": "x"} },
		"unknown secret":   func(r *PluginRequest) { r.Secrets = map[string]string{"password": "x", "evil": "y"} },
	} {
		req := good
		mut(&req)
		if _, err := m.Install(ctx, req); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v, want a bad request", name, err)
		}
	}
	if len(w.installs) != 0 {
		t.Fatalf("the installer ran for a refused request: %+v", w.installs)
	}

	id, err := m.Install(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, m, id)
	if j.State != "done" {
		t.Fatalf("job = %+v", j)
	}
	if w.address != "me@example.com" || w.secret != secret {
		t.Errorf("the installer got address %q and secret %q", w.address, w.secret)
	}
	if len(w.installs) != 1 || !w.installs[0].Yes || w.installs[0].ApprovedBy != "settings page" {
		t.Errorf("install options = %+v", w.installs)
	}
	if strings.Contains(j.Log, secret) || strings.Contains(j.Error, secret) || strings.Contains(j.Message, secret) {
		t.Errorf("the secret is in the job: %+v", j)
	}
	if !strings.Contains(j.Log, "setup saw ***") {
		t.Errorf("log = %q, want the secret replaced", j.Log)
	}
	// Nor in anything the page can read afterwards.
	list, err := m.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v", list), secret) {
		t.Error("the secret is in the plugin list")
	}
}

func TestInstallOverHTTPNeverReturnsTheSecret(t *testing.T) {
	m, _ := newManager(t)
	r := newRig(t, func(o *rigOpts) { o.plugins = m })
	b := r.browser()
	b.login()
	const secret = "hunter2-hunter2"

	var pv PluginPreview
	b.get("/api/plugins/mailer/preview", &pv)
	st, body := b.post("/api/plugins/mailer/install", map[string]any{"confirm": true, "digest": pv.Digest,
		"settings": map[string]string{"address": "me@example.com"}, "secrets": map[string]string{"password": secret}})
	if st != http.StatusAccepted {
		t.Fatalf("install: %d %s", st, body)
	}
	if strings.Contains(body, secret) {
		t.Error("the install response echoes the secret")
	}
	var started struct{ Job string }
	if err := json.Unmarshal([]byte(body), &started); err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, m, started.Job)
	_, jobBody := b.do("GET", "/api/jobs/"+started.Job, nil, nil)
	_, listBody := b.do("GET", "/api/plugins", nil, nil)
	_, prevBody := b.do("GET", "/api/plugins/mailer/preview", nil, nil)
	for name, text := range map[string]string{"job": jobBody, "list": listBody, "preview": prevBody, "log": j.Log} {
		if strings.Contains(text, secret) {
			t.Errorf("the %s response contains the secret: %s", name, text)
		}
	}
}

func TestInstallJobCanBeCancelledAndOnlyOneRunsAtATime(t *testing.T) {
	m, w := newManager(t)
	w.hold, w.entered = make(chan struct{}), make(chan struct{})
	ctx := context.Background()
	pv, _ := m.Preview(ctx, "mailer")
	req := PluginRequest{ID: "mailer", Confirm: true, Digest: pv.Digest,
		Settings: map[string]string{"address": "me@example.com"}, Secrets: map[string]string{"password": "pw-pw-pw"}}
	id, err := m.Install(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	<-w.entered
	if _, err := m.Install(ctx, req); !errors.Is(err, ErrBadRequest) {
		t.Errorf("a second job while one runs: %v, want refused", err)
	}
	if _, err := m.Enable(ctx, "mailer"); !errors.Is(err, ErrBadRequest) {
		t.Errorf("a change while a job runs: %v, want refused", err)
	}
	if !m.Cancel(id) {
		t.Fatal("cancel did not find the running job")
	}
	if j := waitJob(t, m, id); j.State != "failed" {
		t.Errorf("cancelled job = %+v", j)
	}
	if m.Cancel(id) {
		t.Error("a finished job was cancelled")
	}
	if m.Cancel("nope") {
		t.Error("an unknown job was cancelled")
	}
}

func TestQuickChanges(t *testing.T) {
	m, w := newManager(t)
	ctx := context.Background()
	msg, err := m.Enable(ctx, "mailer")
	if err != nil || !strings.Contains(msg, "switched on") {
		t.Errorf("Enable = %q, %v", msg, err)
	}
	if _, err := m.Disable(ctx, "mailer"); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Disable error = %v", err)
	}
	// Removing never asks: the data question is answered from the request.
	if _, err := m.Remove(ctx, "mailer", false); err != nil || !w.removeOpt.KeepData || w.removeOpt.DeleteData {
		t.Errorf("Remove keeping data: %v %+v", err, w.removeOpt)
	}
	if _, err := m.Remove(ctx, "mailer", true); err != nil || w.removeOpt.KeepData || !w.removeOpt.DeleteData {
		t.Errorf("Remove deleting data: %v %+v", err, w.removeOpt)
	}
}

func TestListFillsInWhatEachPluginAsks(t *testing.T) {
	m, _ := newManager(t)
	list, err := m.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	p := list[0]
	if p.ID != "mailer" || p.State != "available" || p.Installed || len(p.Permissions) == 0 || len(p.Tools) != 1 || !strings.Contains(p.Tools[0], "outward") {
		t.Errorf("plugin = %+v", p)
	}
}
