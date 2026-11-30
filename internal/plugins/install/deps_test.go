package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// No test here touches the real network: every download comes from an
// httptest server on the loopback address.

type tarEntry struct {
	name     string
	body     string
	typeflag byte
	link     string
}

func makeTarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		if e.typeflag == 0 {
			e.typeflag = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: 0o755, Linkname: e.link}
		if e.typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeZip(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(0o755)
		if e.typeflag == tar.TypeSymlink {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		body := e.body
		if e.typeflag == tar.TypeSymlink {
			body = e.link
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// serve returns a TLS server answering GET /file with body, and a Fetcher
// that trusts it.
func serve(t *testing.T, body []byte) (*httptest.Server, *Fetcher) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &Fetcher{Client: srv.Client()}
}

// depsIn returns <plugin folder>/deps in a fresh temp folder.
func depsIn(t *testing.T) string { return filepath.Join(t.TempDir(), "plug", "deps") }

func noLeftovers(t *testing.T, deps string) {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Dir(deps))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".fetch-") {
			t.Errorf("a temporary folder was left behind: %s", e.Name())
		}
	}
}

func TestFetchTarGz(t *testing.T) {
	arch := makeTarGz(t,
		tarEntry{name: "README", body: "hi"},
		tarEntry{name: "./bin/tool", body: "#!/bin/sh\necho tool 1.2.3\n"},
	)
	srv, f := serve(t, arch)
	var lastDone, lastTotal int64
	f.Progress = func(_ string, done, total int64) { lastDone, lastTotal = done, total }
	deps := depsIn(t)
	src := manifest.Source{OS: "linux", Arch: "amd64", URL: srv.URL + "/file", SHA256: sum(arch), Format: "tar.gz", Binary: "bin/tool"}
	if err := f.Fetch(context.Background(), "tool", src, deps); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(deps, "tool"))
	if err != nil || string(got) != "#!/bin/sh\necho tool 1.2.3\n" {
		t.Fatalf("program = %q, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{deps: 0o700, filepath.Join(deps, "tool"): 0o700} {
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
				t.Errorf("%s mode = %v (%v), want %v", p, st.Mode().Perm(), err, want)
			}
		}
	}
	if lastDone == 0 || lastDone != lastTotal {
		t.Errorf("progress ended at %d of %d", lastDone, lastTotal)
	}
	ents, _ := os.ReadDir(deps)
	if len(ents) != 1 {
		t.Errorf("deps holds %d things, want just the program (the rest of the archive is not unpacked)", len(ents))
	}
	noLeftovers(t, deps)
}

func TestFetchRefusesAWrongChecksum(t *testing.T) {
	arch := makeTarGz(t, tarEntry{name: "tool", body: "evil"})
	srv, f := serve(t, arch)
	deps := depsIn(t)
	src := manifest.Source{URL: srv.URL + "/file", SHA256: sum([]byte("what the manifest pinned")), Format: "tar.gz", Binary: "tool"}
	err := f.Fetch(context.Background(), "tool", src, deps)
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("error = %v, want ErrChecksum", err)
	}
	if _, err := os.Stat(filepath.Join(deps, "tool")); err == nil {
		t.Error("a download that failed its checksum was installed")
	}
	noLeftovers(t, deps)
}

func TestFetchKeepsAnExistingProgramWhenTheNewOneIsRefused(t *testing.T) {
	srv, f := serve(t, []byte("new"))
	deps := depsIn(t)
	if err := os.MkdirAll(deps, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deps, "tool"), []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	src := manifest.Source{URL: srv.URL + "/file", SHA256: sum([]byte("other")), Format: "binary"}
	if err := f.Fetch(context.Background(), "tool", src, deps); !errors.Is(err, ErrChecksum) {
		t.Fatalf("error = %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(deps, "tool")); string(b) != "old" {
		t.Errorf("the working program was replaced: %q", b)
	}
}

func TestFetchBinaryFormat(t *testing.T) {
	body := []byte("#!/bin/sh\necho hi\n")
	srv, f := serve(t, body)
	deps := depsIn(t)
	src := manifest.Source{URL: srv.URL + "/file", SHA256: sum(body), Format: "binary"}
	if err := f.Fetch(context.Background(), "tool", src, deps); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(deps, "tool")); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o700) {
		t.Errorf("program: %v %v", st, err)
	}
}

func TestFetchZip(t *testing.T) {
	arch := makeZip(t, tarEntry{name: "dir/tool.exe", body: "MZ"})
	srv, f := serve(t, arch)
	deps := depsIn(t)
	src := manifest.Source{URL: srv.URL + "/file", SHA256: sum(arch), Format: "zip", Binary: "dir/tool.exe"}
	if err := f.Fetch(context.Background(), "tool", src, deps); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(deps, "tool")); string(b) != "MZ" {
		t.Errorf("program = %q", b)
	}
}

func TestFetchRefusesUnsafeArchives(t *testing.T) {
	tests := []struct {
		name string
		body func(t *testing.T) []byte
		fmt_ string
		want string
	}{
		{"tar path traversal", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "../escaped", body: "x"}, tarEntry{name: "tool", body: "ok"})
		}, "tar.gz", "unsafe path"},
		{"tar absolute path", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "/tmp/escaped", body: "x"}, tarEntry{name: "tool", body: "ok"})
		}, "tar.gz", "unsafe path"},
		{"tar nested traversal", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "a/../../escaped", body: "x"}, tarEntry{name: "tool", body: "ok"})
		}, "tar.gz", "unsafe path"},
		{"tar symlink as the program", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "tool", typeflag: tar.TypeSymlink, link: "/etc/passwd"})
		}, "tar.gz", "not a plain file"},
		{"tar hard link as the program", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "tool", typeflag: tar.TypeLink, link: "/etc/passwd"})
		}, "tar.gz", "not a plain file"},
		{"tar folder as the program", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "tool", typeflag: tar.TypeDir})
		}, "tar.gz", "not a plain file"},
		{"tar without the program", func(t *testing.T) []byte {
			return makeTarGz(t, tarEntry{name: "other", body: "x"})
		}, "tar.gz", `no "tool"`},
		{"zip path traversal", func(t *testing.T) []byte {
			return makeZip(t, tarEntry{name: "../escaped", body: "x"}, tarEntry{name: "tool", body: "ok"})
		}, "zip", "unsafe path"},
		{"zip symlink as the program", func(t *testing.T) []byte {
			return makeZip(t, tarEntry{name: "tool", typeflag: tar.TypeSymlink, link: "/etc/passwd"})
		}, "zip", "not a plain file"},
		{"not an archive", func(t *testing.T) []byte { return []byte("plain text") }, "tar.gz", "not a .tar.gz"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body(t)
			srv, f := serve(t, body)
			deps := depsIn(t)
			src := manifest.Source{URL: srv.URL + "/file", SHA256: sum(body), Format: tc.fmt_, Binary: "tool"}
			err := f.Fetch(context.Background(), "tool", src, deps)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to say %q", err, tc.want)
			}
			if _, err := os.Lstat(filepath.Join(deps, "tool")); err == nil {
				t.Error("something was installed from an unsafe archive")
			}
			// Nothing was written next to the deps folder either.
			parent := filepath.Dir(filepath.Dir(deps))
			for _, name := range []string{"escaped"} {
				if _, err := os.Lstat(filepath.Join(parent, name)); err == nil {
					t.Errorf("%s was written outside the deps folder", name)
				}
			}
			noLeftovers(t, deps)
		})
	}
}

func TestFetchLimits(t *testing.T) {
	arch := makeTarGz(t, tarEntry{name: "tool", body: strings.Repeat("x", 4096)})
	srv, f := serve(t, arch)
	src := manifest.Source{URL: srv.URL + "/file", SHA256: sum(arch), Format: "tar.gz", Binary: "tool"}

	f.MaxDownload = 100
	if err := f.Fetch(context.Background(), "tool", src, depsIn(t)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("download limit: error = %v", err)
	}
	f.MaxDownload, f.MaxProgram = 0, 1000
	deps := depsIn(t)
	if err := f.Fetch(context.Background(), "tool", src, deps); err == nil || !strings.Contains(err.Error(), "unpacked") {
		t.Errorf("unpacked limit: error = %v", err)
	}
	noLeftovers(t, deps)
}

func TestFetchServerErrors(t *testing.T) {
	srv, f := serve(t, nil)
	src := manifest.Source{URL: srv.URL + "/missing", SHA256: sum(nil), Format: "binary"}
	if err := f.Fetch(context.Background(), "tool", src, depsIn(t)); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("error = %v", err)
	}
}

func TestRedirectsMustStayOnHTTPS(t *testing.T) {
	u, _ := url.Parse("http://example.com/x")
	if err := httpsOnly(&http.Request{URL: u}, nil); err == nil {
		t.Error("a redirect to http was followed")
	}
	u, _ = url.Parse("https://example.com/x")
	if err := httpsOnly(&http.Request{URL: u}, nil); err != nil {
		t.Errorf("a redirect to https was refused: %v", err)
	}
}

func TestEnsurePrivateDirTightensAnOpenFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	d := filepath.Join(t.TempDir(), "deps")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(d); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(d); st.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

func TestCheck(t *testing.T) {
	req := manifest.Requirement{Name: "tool", Check: manifest.Check{
		Command: []string{"tool", "--version"}, VersionRegex: `tool (\d+\.\d+\.\d+)`, MinVersion: "1.2.0",
	}}
	dir := t.TempDir()
	deps := filepath.Join(dir, "deps")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{deps, bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exe := func(d string) string {
		p := filepath.Join(d, "tool")
		if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var ran []string
	out := "tool 1.4.2\n"
	c := Checker{Run: func(_ context.Context, argv, env []string) ([]byte, error) {
		ran = argv
		return []byte(out), nil
	}}

	res := c.Check(context.Background(), req, deps, bin)
	if res.Found || res.OK || !strings.Contains(res.Problem, "not installed") {
		t.Errorf("nothing there: %+v", res)
	}

	onPath := exe(bin)
	res = c.Check(context.Background(), req, deps, bin)
	if !res.OK || res.Version != "1.4.2" || res.Path != onPath || ran[0] != onPath || ran[1] != "--version" {
		t.Errorf("on PATH: %+v ran %v", res, ran)
	}

	inDeps := exe(deps)
	res = c.Check(context.Background(), req, deps, bin)
	if res.Path != inDeps {
		t.Errorf("the deps folder must win over PATH: %+v", res)
	}

	out = "tool 1.1.9\n"
	res = c.Check(context.Background(), req, deps, bin)
	if !res.Found || res.OK || !strings.Contains(res.Problem, "too old") || !strings.Contains(res.Problem, "1.2.0") {
		t.Errorf("too old: %+v", res)
	}
	out = "no version here\n"
	res = c.Check(context.Background(), req, deps, bin)
	if res.OK || !strings.Contains(res.Problem, "version could not be read") {
		t.Errorf("no version: %+v", res)
	}
	c.Run = func(context.Context, []string, []string) ([]byte, error) { return nil, errors.New("exec format error") }
	res = c.Check(context.Background(), req, deps, bin)
	if res.Found || res.OK || !strings.Contains(res.Problem, "did not run") {
		t.Errorf("broken program: %+v", res)
	}
}
