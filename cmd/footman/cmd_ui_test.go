//go:build unix

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	platformfake "github.com/irobinson010/footman/internal/platform/fake"
)

// The daemon serves the settings page on 127.0.0.1, `footman ui` gives a
// one-time link to it, and the link signs in once.
func TestUICommandAndTheSettingsPage(t *testing.T) {
	d := startDaemon(t)

	code, link, errOut := d.cli(t, "ui", "--print", "plugins")
	link = strings.TrimSpace(link)
	if code != 0 {
		t.Fatalf("ui --print = %d: %s", code, errOut)
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.Contains(u.Fragment, "login=") || !strings.Contains(u.Fragment, "page=plugins") {
		t.Fatalf("link = %q (%v)", link, err)
	}
	frag, _ := url.ParseQuery(u.Fragment)

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	base := u.Scheme + "://" + u.Host
	post := func(path, body string, hdr map[string]string) (int, string) {
		req, _ := http.NewRequest("POST", base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	get := func(path string) (int, string) {
		resp, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if st, _ := get("/api/status"); st != http.StatusUnauthorized {
		t.Errorf("status before login: %d, want 401", st)
	}
	if st, body := post("/api/login", `{"code":"`+frag.Get("login")+`"}`, nil); st != http.StatusOK {
		t.Fatalf("login: %d %s", st, body)
	}
	if st, _ := post("/api/login", `{"code":"`+frag.Get("login")+`"}`, nil); st != http.StatusUnauthorized {
		t.Errorf("the link worked twice: %d", st)
	}
	st, body := get("/api/status")
	if st != http.StatusOK {
		t.Fatalf("status: %d %s", st, body)
	}
	var s struct{ Version, State string }
	if err := json.Unmarshal([]byte(body), &s); err != nil || s.State == "" {
		t.Errorf("status = %s (%v)", body, err)
	}
	if !strings.Contains(d.log.String(), "settings page on http://127.0.0.1:") {
		t.Errorf("the daemon did not log where the page is:\n%s", d.log.String())
	}

	if code, _, _ := d.cli(t, "ui", "nonsense"); code != 2 {
		t.Errorf("ui nonsense = %d, want 2", code)
	}
}

func TestUICommandOpensTheLink(t *testing.T) {
	d := startDaemon(t)
	var opened []string
	old := openInBrowser
	openInBrowser = func(_ context.Context, u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openInBrowser = old })
	code, out, errOut := d.cli(t, "ui")
	if code != 0 || len(opened) != 1 || !strings.HasPrefix(opened[0], "http://127.0.0.1:") {
		t.Fatalf("ui = %d %q %q; opened %v", code, out, errOut, opened)
	}
	if strings.Contains(out, "login=") {
		t.Errorf("the one-time code was printed although the browser opened:\n%s", out)
	}
}

// "Open settings" by voice opens the page through the platform launcher with
// a one-time link, without the AI and without asking.
func TestOpenSettingsByVoice(t *testing.T) {
	d := startDaemon(t)
	for _, say := range []string{"open settings", "show plugins"} {
		if code, _, errOut := d.cli(t, "say", say); code != 0 {
			t.Fatalf("say %q: %s", say, errOut)
		}
	}
	var urls []string
	for _, o := range d.platform.Launcher().(*platformfake.Launcher).Opened() {
		if o.Kind == "url" {
			urls = append(urls, o.Target)
		}
	}
	if len(urls) != 2 || !strings.HasPrefix(urls[0], "http://127.0.0.1:") || !strings.Contains(urls[0], "#login=") ||
		!strings.Contains(urls[0], "page=settings") || !strings.Contains(urls[1], "page=plugins") {
		t.Errorf("opened %v", urls)
	}
	// Each link is its own code.
	a, _ := url.Parse(urls[0])
	b, _ := url.Parse(urls[1])
	qa, _ := url.ParseQuery(a.Fragment)
	qb, _ := url.ParseQuery(b.Fragment)
	if qa.Get("login") == qb.Get("login") {
		t.Error("two links share a login code")
	}
}

func TestSettingsPageOff(t *testing.T) {
	d := startDaemonWith(t, func(o *daemonOptions) {
		// A config with the page switched off.
		writeFile(t, o.configPath, "version = 1\n\n[ui]\nweb = false\n")
	})
	if code, _, errOut := d.cli(t, "ui", "--print"); code == 0 || !strings.Contains(errOut, "ui.web") {
		t.Errorf("ui with the page off = %d %q, want a failure naming ui.web", code, errOut)
	}
	if strings.Contains(d.log.String(), "settings page on") {
		t.Error("the page started although ui.web is false")
	}
}
