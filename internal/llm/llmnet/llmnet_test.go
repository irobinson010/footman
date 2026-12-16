package llmnet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLocalAddresses(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1":          true,
		"127.8.9.10":         true,
		"::1":                true,
		"0.0.0.0":            true,
		"10.1.2.3":           true,
		"172.16.0.9":         true,
		"192.168.1.20":       true,
		"169.254.10.1":       true,
		"fd12:3456::1":       true,
		"fe80::1":            true,
		"::ffff:192.168.0.5": true,
		"100.64.1.1":         false, // carrier-grade NAT, used by VPNs
		"8.8.8.8":            false,
		"192.0.2.1":          false,
		"2001:db8::1":        false,
		"172.32.0.1":         false,
	} {
		if got := IsLocalAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("IsLocalAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestHostIsLocal(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":           true,
		"LOCALHOST:11434":     true,
		"ollama.localhost":    true,
		"127.0.0.1:8080":      true,
		"[::1]:1234":          true,
		"192.168.1.7:11434":   true,
		"localhost.":          true,
		"gpu-box.lan:11434":   false, // needs a lookup
		"api.openai.com":      false,
		"203.0.113.9":         false,
		"localhost.evil.test": false,
	} {
		if got := HostIsLocal(host); got != want {
			t.Errorf("HostIsLocal(%q) = %v, want %v", host, got, want)
		}
	}
	if URLIsLocal("::not a url") || !URLIsLocal("http://localhost:11434") || URLIsLocal("https://openrouter.ai/api/v1") {
		t.Error("URLIsLocal")
	}
}

func TestLocalOnly(t *testing.T) {
	if LocalOnly(ModeCloud) || LocalOnly("") || !LocalOnly(ModeOffline) || !LocalOnly(ModeLocalFirst) || !LocalOnly("something-new") {
		t.Error("LocalOnly")
	}
}

func TestGuardRefusesBeforeConnecting(t *testing.T) {
	c := NewClient(func() string { return ModeOffline })
	req, err := http.NewRequest(http.MethodGet, "http://203.0.113.9:8080/v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	var nl *NotLocalError
	if !errors.As(err, &nl) || nl.Addr != "203.0.113.9:8080" || !strings.Contains(err.Error(), "ai.mode is offline") {
		t.Errorf("error = %v", err)
	}
	if control := localOnlyControl(ModeOffline); control("tcp", "192.168.0.4:11434", nil) != nil || control("tcp", "8.8.8.8:443", nil) == nil {
		t.Error("the connect-time check")
	}
}

func TestModeSwitchUsesItsOwnConnections(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer srv.Close()
	var mode atomic.Value
	mode.Store(ModeCloud)
	c := NewClient(func() string { return mode.Load().(string) })
	for _, m := range []string{ModeCloud, ModeOffline, ModeCloud} {
		mode.Store(m)
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", m, err)
		}
		_ = resp.Body.Close()
	}
	if len(c.clients) != 2 || c.client(ModeOffline) == c.client(ModeCloud) {
		t.Errorf("clients = %v", c.clients)
	}
}

func TestSendRetries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []int
		want     int // requests
		ok       bool
	}{
		{"503 then ok", []int{503, 200}, 2, true},
		{"429 twice then ok", []int{429, 429, 200}, 3, true},
		{"gives up", []int{502, 502, 502, 502}, 3, false},
		{"500 is not retried", []int{500, 200}, 1, false},
		{"400 is not retried", []int{400, 200}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(n.Add(1)) - 1
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.statuses[i])
				_, _ = io.WriteString(w, `{"error":"nope"}`)
			}))
			defer srv.Close()
			c := NewClient(nil)
			resp, err := c.Send(context.Background(), func(ctx context.Context) (*http.Request, error) {
				return http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("{}"))
			}, "", nil)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if (err == nil) != tc.ok || int(n.Load()) != tc.want {
				t.Errorf("err = %v after %d requests", err, n.Load())
			}
			var se *StatusError
			if !tc.ok && (!errors.As(err, &se) || se.Message != `{"error":"nope"}`) {
				t.Errorf("error = %#v", err)
			}
		})
	}
}

func TestRefusedConnectionIsNotRetried(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	builds := 0
	resp, err := NewClient(nil).Send(context.Background(), func(ctx context.Context) (*http.Request, error) {
		builds++
		return http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	}, "", nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || builds != 1 {
		t.Errorf("err = %v after %d attempts", err, builds)
	}
}

func TestReadErrorKeepsTheKeyOut(t *testing.T) {
	const key = "sk-live-0123456789"
	mk := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	}
	r401 := mk(http.StatusUnauthorized, "Incorrect API key provided: "+key)
	e := ReadError(r401, key, nil)
	_ = r401.Body.Close()
	if e.Message != "" || !e.Auth() || e.Error() != "HTTP 401" {
		t.Errorf("401 = %q", e.Error())
	}
	r400 := mk(http.StatusBadRequest, "bad\n\tkey "+key+" \u202eevil")
	e = ReadError(r400, key, nil)
	_ = r400.Body.Close()
	if e.Message != "bad key [key] evil" {
		t.Errorf("message = %q", e.Message)
	}
	long := strings.Repeat("é", 400)
	if m := Clean(long, ""); len(m) > maxErrorMessage+len("…") || !strings.HasSuffix(m, "…") {
		t.Errorf("long message cut to %d bytes", len(m))
	}
}

func TestLines(t *testing.T) {
	l := NewLines(strings.NewReader("one\r\n\ntwo\nlast"))
	var got []string
	for {
		b, err := l.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(b))
	}
	if strings.Join(got, "|") != "one||two|last" {
		t.Errorf("lines = %q", got)
	}
	big := NewLines(strings.NewReader(strings.Repeat("x", MaxLine+10) + "\n"))
	if _, err := big.Next(); !errors.Is(err, ErrLineTooLong) {
		t.Errorf("long line: %v", err)
	}
}

func TestKeyCache(t *testing.T) {
	calls := 0
	k := Key{Resolve: func(context.Context) (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("locked")
		}
		return " sk-1 \n", nil
	}}
	if _, err := k.Get(context.Background()); err == nil {
		t.Fatal("no error from a failed lookup")
	}
	for range 2 {
		if got, err := k.Get(context.Background()); err != nil || got != "sk-1" {
			t.Fatalf("Get = %q, %v", got, err)
		}
	}
	k.Drop()
	if _, err := k.Get(context.Background()); err != nil || calls != 3 {
		t.Errorf("after Drop: %v, %d lookups", err, calls)
	}
	var none Key
	if got, err := none.Get(context.Background()); got != "" || err != nil {
		t.Errorf("no resolver: %q, %v", got, err)
	}
}

func TestThinkFilter(t *testing.T) {
	for _, tc := range []struct {
		pieces []string
		want   string
	}{
		{[]string{"Hello", " there"}, "Hello there"},
		{[]string{"<think>a</think>Hi"}, "Hi"},
		{[]string{"\n<th", "ink>x", "y</thi", "nk>\n", "Done"}, "Done"},
		{[]string{"<thi"}, "<thi"},            // only looked like a tag
		{[]string{"<think>never closed"}, ""}, // unfinished reasoning
		{[]string{"Say <think> literally"}, "Say <think> literally"},
		{[]string{"<b>bold</b>"}, "<b>bold</b>"},
	} {
		f := NewThinkFilter("")
		var got strings.Builder
		for _, p := range tc.pieces {
			got.WriteString(f.Feed(p))
		}
		got.WriteString(f.Flush())
		if got.String() != tc.want {
			t.Errorf("%q: got %q, want %q", tc.pieces, got.String(), tc.want)
		}
	}
}

func TestThinkFilterModes(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		pieces []string
		want   string
	}{
		// The chat template supplied <think>: the reply opens with the
		// reasoning and only closes the tag.
		{ReasoningStrip, []string{"Let me th", "ink.</th", "ink>\n\nIt is noon."}, "It is noon."},
		{ReasoningStrip, []string{"<think>a</think>Hi"}, "Hi"},
		{ReasoningStrip, []string{"cut off before the end"}, ""},
		{ReasoningStrip, []string{"r</think>Use <think> tags"}, "Use <think> tags"},
		// Auto cannot tell, so the same reply is spoken whole.
		{ReasoningAuto, []string{"Let me think.</think>It is noon."}, "Let me think.</think>It is noon."},
		{"unknown", []string{"<think>a</think>Hi"}, "Hi"},
		{ReasoningNone, []string{"<think>a</think>Hi"}, "<think>a</think>Hi"},
	} {
		f := NewThinkFilter(tc.mode)
		var got strings.Builder
		for _, p := range tc.pieces {
			got.WriteString(f.Feed(p))
		}
		got.WriteString(f.Flush())
		if got.String() != tc.want {
			t.Errorf("%s %q: got %q, want %q", tc.mode, tc.pieces, got.String(), tc.want)
		}
	}
}

func TestThinkFilterStripSpeaksAsSoonAsReasoningEnds(t *testing.T) {
	f := NewThinkFilter(ReasoningStrip)
	if got := f.Feed("reasoning"); got != "" {
		t.Errorf("reasoning passed: %q", got)
	}
	if got := f.Feed("</think>Yes"); got != "Yes" {
		t.Errorf("after the tag: %q, want %q at once", got, "Yes")
	}
	if got := f.Feed(", sir."); got != ", sir." {
		t.Errorf("then: %q", got)
	}
}
