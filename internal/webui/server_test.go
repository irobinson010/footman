package webui

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
)

// routesNeedingASession is every API route, with a body for the POSTs.
var routesNeedingASession = []struct {
	method, path string
	body         any
}{
	{"GET", "/api/session", nil},
	{"GET", "/api/status", nil},
	{"POST", "/api/listening", map[string]any{"wake": true}},
	{"POST", "/api/restart", map[string]any{"confirm": true}},
	{"GET", "/api/actions", nil},
	{"GET", "/api/permissions", nil},
	{"POST", "/api/permissions/override", map[string]any{"plugin": "mail", "level": "act", "policy": "deny", "confirm_sensitive": true}},
	{"POST", "/api/confirm", map[string]any{"id": "1", "allow": true}},
	{"GET", "/api/settings", nil},
	{"POST", "/api/settings", map[string]any{"key": "user.name", "value": "Kate"}},
	{"GET", "/api/plugins", nil},
	{"GET", "/api/plugins/mail/preview", nil},
	{"POST", "/api/plugins/mail/install", map[string]any{"confirm": true}},
	{"POST", "/api/plugins/mail/setup", map[string]any{"confirm": true}},
	{"POST", "/api/plugins/mail/enable", nil},
	{"POST", "/api/plugins/mail/disable", nil},
	{"POST", "/api/plugins/mail/remove", map[string]any{"confirm": true}},
	{"GET", "/api/jobs/j1", nil},
	{"POST", "/api/jobs/j1/cancel", nil},
}

func TestEveryAPIRouteNeedsASession(t *testing.T) {
	r := newRig(t)
	b := r.browser() // never logs in
	for _, rt := range routesNeedingASession {
		st, body := b.do(rt.method, rt.path, rt.body, nil)
		if st != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d %s, want 401", rt.method, rt.path, st, body)
		}
	}
	// A forged or tampered cookie is no better than none.
	for _, v := range []string{"", "v1.9999999999.deadbeef", "garbage", "v1.1.x"} {
		st, _ := b.do("GET", "/api/status", nil, map[string]string{"Cookie": sessionCookie + "=" + v})
		if st != http.StatusUnauthorized {
			t.Errorf("cookie %q: %d, want 401", v, st)
		}
	}
	// The page itself is public (it has to load to log in) but holds no data.
	st, body := b.do("GET", "/", nil, nil)
	if st != http.StatusOK || !strings.Contains(body, "Footman") {
		t.Errorf("GET /: %d %.80s", st, body)
	}
}

func TestListensOnLoopbackOnly(t *testing.T) {
	r := newRig(t)
	l, err := r.srv.Listen() // a second listener, on a free port
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	for _, a := range []net.Addr{l.Addr()} {
		tcp := a.(*net.TCPAddr)
		if !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) {
			t.Errorf("listening on %v, want 127.0.0.1 only", a)
		}
	}
	if strings.HasPrefix(r.base, "http://0.0.0.0") || !strings.HasPrefix(r.base, "http://127.0.0.1:") {
		t.Errorf("base %q", r.base)
	}
}

func TestLoginCodeIsSingleUseAndExpires(t *testing.T) {
	r := newRig(t)
	link, err := r.srv.Link("plugins")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, r.base+"/#login=") || !strings.Contains(link, "page=plugins") {
		t.Errorf("link = %q", link)
	}
	code := codeOf(t, link)

	b := r.browser()
	if st, body := b.post("/api/login", map[string]string{"code": code}); st != http.StatusOK {
		t.Fatalf("first use: %d %s", st, body)
	}
	if st, _ := b.post("/api/login", map[string]string{"code": code}); st != http.StatusUnauthorized {
		t.Errorf("second use: %d, want 401", st)
	}
	for _, bad := range []string{"", "nope", strings.Repeat("a", 48)} {
		if st, _ := b.post("/api/login", map[string]string{"code": bad}); st != http.StatusUnauthorized {
			t.Errorf("code %q: %d, want 401", bad, st)
		}
	}
	link, _ = r.srv.Link("")
	r.advance(codeTTL + time.Second)
	if st, _ := r.browser().post("/api/login", map[string]string{"code": codeOf(t, link)}); st != http.StatusUnauthorized {
		t.Errorf("expired code: %d, want 401", st)
	}
	if _, err := r.srv.Link("nonsense"); err == nil {
		t.Error("Link accepted an unknown section")
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	r := newRig(t)
	link, _ := r.srv.Link("")
	req, _ := http.NewRequest("POST", r.base+"/api/login", strings.NewReader(`{"code":"`+codeOf(t, link)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var found bool
	for _, c := range resp.Cookies() {
		if c.Name != sessionCookie {
			continue
		}
		found = true
		if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge <= 0 {
			t.Errorf("cookie = %+v, want HttpOnly, SameSite=Strict, Path=/ and a lifetime", c)
		}
		if strings.Contains(resp.Header.Get("Set-Cookie"), "Domain") {
			t.Error("the cookie names a domain")
		}
	}
	if !found {
		t.Fatal("no session cookie")
	}
}

func TestSessionExpires(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	if st, _ := b.do("GET", "/api/status", nil, nil); st != http.StatusOK {
		t.Fatalf("status: %d", st)
	}
	r.advance(sessionTTL + time.Minute)
	if st, _ := b.do("GET", "/api/status", nil, nil); st != http.StatusUnauthorized {
		t.Errorf("after the session's lifetime: %d, want 401", st)
	}
}

func TestHostHeaderIsChecked(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	port := strconv.Itoa(r.port)
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1.evil.example:" + port, "192.168.1.5:" + port, "[::1]:" + port, "127.0.0.1:1"} {
		for _, p := range []string{"/", "/api/status"} {
			if st, _ := b.do("GET", p, nil, map[string]string{"Host": host}); st != http.StatusForbidden {
				t.Errorf("GET %s with Host %q: %d, want 403 (DNS rebinding)", p, host, st)
			}
		}
	}
	// (The client keys its cookies by the Host header, so the cookie is sent
	// by hand for another name.)
	cookie := ""
	for _, c := range b.c.Jar.Cookies(mustURL(t, r.base)) {
		cookie = c.Name + "=" + c.Value
	}
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "LOCALHOST:" + port} {
		if st, _ := b.do("GET", "/api/status", nil, map[string]string{"Host": host, "Cookie": cookie}); st != http.StatusOK {
			t.Errorf("Host %q: %d, want 200", host, st)
		}
	}
}

func TestCrossOriginRequestsAreRefused(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	body := map[string]any{"wake": true}
	port := strconv.Itoa(r.port)
	for _, origin := range []string{"http://evil.example", "http://evil.example:" + port, "null", "https://127.0.0.1:" + port, "http://127.0.0.1.evil.example:" + port, "http://127.0.0.1:1"} {
		if st, _ := b.do("POST", "/api/listening", body, map[string]string{"Origin": origin}); st != http.StatusForbidden {
			t.Errorf("POST with Origin %q: %d, want 403", origin, st)
		}
		if st, _ := b.do("GET", "/api/status", nil, map[string]string{"Origin": origin}); st != http.StatusForbidden {
			t.Errorf("GET with Origin %q: %d, want 403", origin, st)
		}
	}
	for _, origin := range []string{r.base, "http://localhost:" + port} {
		if st, body := b.do("POST", "/api/listening", body, map[string]string{"Origin": origin}); st != http.StatusOK {
			t.Errorf("POST with Origin %q: %d %s, want 200", origin, st, body)
		}
	}
	for _, site := range []string{"cross-site", "same-site"} {
		if st, _ := b.do("GET", "/api/status", nil, map[string]string{"Sec-Fetch-Site": site}); st != http.StatusForbidden {
			t.Errorf("Sec-Fetch-Site %q: %d, want 403", site, st)
		}
	}
	for _, site := range []string{"same-origin", "none"} {
		if st, _ := b.do("GET", "/api/status", nil, map[string]string{"Sec-Fetch-Site": site}); st != http.StatusOK {
			t.Errorf("Sec-Fetch-Site %q: %d, want 200", site, st)
		}
	}
}

func TestStateChangesNeedCSRFAndJSON(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	body := map[string]any{"quiet": true}
	if st, _ := b.do("POST", "/api/listening", body, map[string]string{"X-CSRF-Token": "-"}); st != http.StatusForbidden {
		t.Errorf("no CSRF token: %d, want 403", st)
	}
	if st, _ := b.do("POST", "/api/listening", body, map[string]string{"X-CSRF-Token": "0123456789abcdef"}); st != http.StatusForbidden {
		t.Errorf("wrong CSRF token: %d, want 403", st)
	}
	// A form post (what a cross-site <form> can send) is refused before
	// anything else, even with everything else right.
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data", "-"} {
		if st, _ := b.do("POST", "/api/listening", body, map[string]string{"Content-Type": ct}); st != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type %q: %d, want 415", ct, st)
		}
	}
	if st, out := b.do("POST", "/api/listening", body, nil); st != http.StatusOK {
		t.Errorf("a proper request: %d %s", st, out)
	}
	// Reads need no token.
	if st, _ := b.do("GET", "/api/status", nil, map[string]string{"X-CSRF-Token": "-"}); st != http.StatusOK {
		t.Errorf("GET status: %d", st)
	}
}

func TestSecurityHeaders(t *testing.T) {
	r := newRig(t)
	resp, err := http.Get(r.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	h := resp.Header
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP %q allows inline code", csp)
	}
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Cache-Control": "no-store", "X-Frame-Options": "DENY"} {
		if got := h.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, f := range []string{"/app.js", "/app.css", "/qr.js"} {
		resp, err := http.Get(r.base + f)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: %d", f, resp.StatusCode)
		}
	}
}

func TestTokenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", TokenFile)
	k1, err := loadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != 32 {
		t.Fatalf("token is %d bytes", len(k1))
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("token file mode = %v (%v), want 0600", st.Mode().Perm(), err)
		}
		if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm()&0o077 != 0 {
			t.Errorf("token folder mode = %v, want private", st.Mode().Perm())
		}
		// A token someone loosened is made private again, and kept.
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k2, err := loadToken(path)
	if err != nil || string(k1) != string(k2) {
		t.Errorf("the token changed on reload: %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("a loose token file was left at %v", st.Mode().Perm())
		}
	}
	// Garbage is replaced, not trusted.
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	k3, err := loadToken(path)
	if err != nil || len(k3) != 32 || string(k3) == string(k1) {
		t.Errorf("garbage token: %v %x", err, k3)
	}
}

func TestSessionSurvivesARestartButNotANewToken(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	cookie := ""
	for _, c := range b.c.Jar.Cookies(mustURL(t, r.base)) {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("no cookie")
	}
	tokenPath := filepath.Join(r.dir, "data", TokenFile)
	same, err := New(Options{RPC: r.rpc, TokenPath: tokenPath, Now: func() time.Time { return r.now }})
	if err != nil {
		t.Fatal(err)
	}
	if !same.auth.validSession(cookie) {
		t.Error("a restart signed the person out")
	}
	other, err := New(Options{RPC: r.rpc, TokenPath: filepath.Join(r.dir, "other", TokenFile), Now: func() time.Time { return r.now }})
	if err != nil {
		t.Fatal(err)
	}
	if other.auth.validSession(cookie) {
		t.Error("another install's token accepted this session")
	}
}

func TestStatusAndListening(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var s StatusView
	b.get("/api/status", &s)
	if s.Version != "test" || s.Persona != "ashford" || s.Engines["platform"] != "fake" {
		t.Errorf("status = %+v", s)
	}
	if s.Screen.Setting != "off" || s.Screen.Enable != "footman a11y enable" || s.Screen.Text != "off" {
		t.Errorf("screen control = %+v", s.Screen)
	}
	if s.Muted {
		t.Error("muted before any stop")
	}

	// A stop mutes the microphone; the page's "turn listening on" reopens it.
	if err := r.rpc.Call(context.Background(), "system.stop_everything", nil, nil); err != nil {
		t.Fatal(err)
	}
	b.get("/api/status", &s)
	if !s.Muted || s.Microphone != string(core.MicMuted) && s.Microphone != string(core.MicOff) {
		t.Fatalf("after a stop: muted=%v microphone=%q", s.Muted, s.Microphone)
	}
	if st, body := b.post("/api/listening", map[string]any{"wake": true}); st != http.StatusOK {
		t.Fatalf("listening on: %d %s", st, body)
	}
	b.get("/api/status", &s)
	if s.Muted {
		t.Error("turning listening on did not unmute after the stop")
	}
	var res api.ListeningResult
	if st, body := b.post("/api/listening", map[string]any{"quiet": true}); st != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil || !res.Quiet {
		t.Errorf("quiet on: %d %s", st, body)
	}
	b.get("/api/status", &s)
	if !s.Quiet {
		t.Error("quiet mode did not turn on")
	}
	if st, _ := b.post("/api/listening", map[string]any{"bogus": true}); st != http.StatusBadRequest {
		t.Errorf("unknown field: %d, want 400", st)
	}
}

func TestActionsAreReadOnlyAndBounded(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	var res api.ActionsResult
	b.get("/api/actions?limit=2", &res)
	if len(res.Actions) != 2 || res.Actions[0].ID != 3 {
		t.Errorf("actions = %+v", res.Actions)
	}
	for _, q := range []string{"limit=0", "limit=-1", "limit=abc", "limit=100000"} {
		if st, _ := b.do("GET", "/api/actions?"+q, nil, nil); st != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, st)
		}
	}
	// There is no route that writes to the log.
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if st, _ := b.do(m, "/api/actions", map[string]any{}, nil); st == http.StatusOK {
			t.Errorf("%s /api/actions succeeded", m)
		}
	}
	r2 := newRig(t, func(o *rigOpts) { o.noActLog = true })
	b2 := r2.browser()
	b2.login()
	if st, _ := b2.do("GET", "/api/actions", nil, nil); st != http.StatusServiceUnavailable {
		t.Errorf("no action log: %d, want 503", st)
	}
}

func TestRestart(t *testing.T) {
	calls := 0
	r := newRig(t, func(o *rigOpts) { o.restart = func(context.Context) error { calls++; return nil } })
	b := r.browser()
	b.login()
	if st, _ := b.post("/api/restart", map[string]any{}); st != http.StatusBadRequest || calls != 0 {
		t.Errorf("restart without confirm: %d, %d calls", st, calls)
	}
	if st, _ := b.post("/api/restart", map[string]any{"confirm": true}); st != http.StatusAccepted || calls != 1 {
		t.Errorf("restart: %d, %d calls", st, calls)
	}
	var sess struct{ Restart bool }
	b.get("/api/session", &sess)
	if !sess.Restart {
		t.Error("the session does not offer a restart")
	}

	r2 := newRig(t)
	b2 := r2.browser()
	b2.login()
	if st, _ := b2.post("/api/restart", map[string]any{"confirm": true}); st != http.StatusNotImplemented {
		t.Errorf("no restart hook: %d, want 501", st)
	}
}

func TestPendingConfirmationsAreAnsweredWithAClick(t *testing.T) {
	r := newRig(t)
	r.confirms.pending = []permissions.Pending{
		{ID: "7", Kind: "tool", Level: "outward", Title: "Send to Ann?", Detail: "Send to Ann: hello", ClickOnly: true},
	}
	b := r.browser()
	b.login()
	var v PermissionsView
	b.get("/api/permissions", &v)
	if len(v.Pending) != 1 || v.Pending[0].ID != "7" {
		t.Fatalf("pending = %+v", v.Pending)
	}
	if st, _ := b.post("/api/confirm", map[string]any{"id": "7"}); st != http.StatusBadRequest {
		t.Errorf("confirm without allow: %d, want 400", st)
	}
	if st, body := b.post("/api/confirm", map[string]any{"id": "7", "allow": false}); st != http.StatusOK {
		t.Fatalf("deny: %d %s", st, body)
	}
	if allowed, ok := r.confirms.answered["7"]; !ok || allowed {
		t.Errorf("answered = %v, want 7 denied", r.confirms.answered)
	}
	if st, _ := b.post("/api/confirm", map[string]any{"id": "7", "allow": true}); st != http.StatusNotFound {
		t.Errorf("answering twice: %d, want 404", st)
	}
	b.get("/api/permissions", &v)
	if len(v.Pending) != 0 {
		t.Errorf("still pending: %+v", v.Pending)
	}
}
