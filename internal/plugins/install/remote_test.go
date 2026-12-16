package install

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

// remoteManifest is a plugin whose program is the test binary (see
// main_test.go), so an archive or a repository needs to carry only the
// manifest.
func remoteManifest(id, version string) string {
	return fmt.Sprintf(`[plugin]
id = %q
name = "Notes"
version = %q
description = "Notes by voice"

[run]
command = %s

[[tools]]
name = "echo"
permission = "read"
`, id, version, tomlList(testplugin.Command()))
}

// remoteWorld is an installer with a data folder, a config file, a fake
// keychain and a TLS server standing in for a release site.
type remoteWorld struct {
	t    *testing.T
	ins  *Installer
	out  *bytes.Buffer
	data string
	srv  *httptest.Server
	body []byte
	hits int
}

func newRemoteWorld(t *testing.T) *remoteWorld {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}
	w := &remoteWorld{t: t, out: &bytes.Buffer{}, data: t.TempDir()}
	w.srv = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hits++
		_, _ = rw.Write(w.body)
	}))
	t.Cleanup(w.srv.Close)
	w.ins = &Installer{
		DataDir: w.data, ConfigPath: filepath.Join(t.TempDir(), "config.toml"), Secrets: keychain(t), CoreVersion: "0.1.0",
		Out: w.out, Err: w.out, Stdin: strings.NewReader(""), In: bufio.NewReader(strings.NewReader("")),
		Fetcher:    &Fetcher{Client: w.srv.Client()},
		SearchPath: os.Getenv("PATH"),
		GOOS:       runtime.GOOS, GOARCH: runtime.GOARCH,
	}
	return w
}

func (w *remoteWorld) state() string { return filepath.Join(w.data, "plugins") }

func (w *remoteWorld) install(arg, input string, o Options) (*Result, error) {
	w.t.Helper()
	w.ins.In = bufio.NewReader(strings.NewReader(input))
	return w.ins.Install(context.Background(), arg, o)
}

// leftovers lists what is in the plugins folder, so a test can check a
// refused install left nothing.
func (w *remoteWorld) leftovers() []string {
	w.t.Helper()
	ents, err := os.ReadDir(w.state())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestKindOf(t *testing.T) {
	for arg, want := range map[string]string{
		"signal":                              "",
		"./my-plugin":                         "",
		"mcp:npx:@modelcontextprotocol/x":     KindMCP,
		"MCP:uvx:mcp-server-time":             KindMCP,
		"git+https://example.com/kate/p":      KindGit,
		"https://example.com/kate/p.git@abc":  KindGit,
		"https://example.com/kate/p.git#abc":  KindGit,
		"https://example.com/kate/p.git":      KindGit,
		"https://example.com/p-1.0.tar.gz#x":  KindURL,
		"http://example.com/p-1.0.zip":        KindURL,
		"https://example.com/@kate/p.tar.gz":  KindURL,
		"file:///srv/plugins/p.git@0123abcd0": KindGit,
	} {
		if got := kindOf(arg); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", arg, got, want)
		}
	}
}

func TestParseArchiveURL(t *testing.T) {
	good := strings.Repeat("ab", 32)
	other := strings.Repeat("cd", 32)
	cases := []struct {
		raw, flag string
		want      archiveSpec
		err       string
	}{
		{raw: "https://example.com/p-1.0.tar.gz#sha256=" + good, want: archiveSpec{URL: "https://example.com/p-1.0.tar.gz", SHA256: good, Format: "tar.gz"}},
		{raw: "https://example.com/p.tgz#sha256=" + strings.ToUpper(good), want: archiveSpec{URL: "https://example.com/p.tgz", SHA256: good, Format: "tar.gz"}},
		{raw: "https://example.com/p.zip", flag: good, want: archiveSpec{URL: "https://example.com/p.zip", SHA256: good, Format: "zip"}},
		{raw: "https://example.com/p.zip#sha256=" + good, flag: good, want: archiveSpec{URL: "https://example.com/p.zip", SHA256: good, Format: "zip"}},
		{raw: "https://example.com/p.zip", err: "needs its SHA-256"},
		{raw: "https://example.com/p.zip#sha256=" + good, flag: other, err: "are different"},
		{raw: "https://example.com/p.zip#sha256=abc", err: "not a SHA-256"},
		{raw: "https://example.com/p.zip#md5=abc", err: "sha256=<64 hex digits>"},
		{raw: "http://example.com/p.zip#sha256=" + good, err: "only over https"},
		{raw: "https://kate:secret@example.com/p.zip#sha256=" + good, err: "user name or password"},
		{raw: "https://example.com/p.exe#sha256=" + good, err: "does not end in .tar.gz"},
	}
	for _, c := range cases {
		got, err := parseArchiveURL(c.raw, c.flag)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("parseArchiveURL(%q, %q) err = %v, want %q", c.raw, c.flag, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("parseArchiveURL(%q, %q) = %+v, %v; want %+v", c.raw, c.flag, got, err, c.want)
		}
	}
}

func TestParseGitURL(t *testing.T) {
	commit := strings.Repeat("0123456789", 4)
	ins := &Installer{}
	cases := []struct {
		raw, flag string
		file      bool
		want      gitSpec
		err       string
	}{
		{raw: "git+https://example.com/kate/notes.git@" + commit, want: gitSpec{URL: "https://example.com/kate/notes.git", Commit: commit}},
		{raw: "https://example.com/kate/notes.git#" + strings.ToUpper(commit), want: gitSpec{URL: "https://example.com/kate/notes.git", Commit: commit}},
		{raw: "git+https://example.com/kate/notes", flag: commit, want: gitSpec{URL: "https://example.com/kate/notes", Commit: commit}},
		{raw: "git+https://example.com/kate/notes.git", err: "needs the commit"},
		{raw: "git+https://example.com/kate/notes.git@main", err: "not a full commit id"},
		{raw: "git+https://example.com/kate/notes.git@v1.0.0", err: "not a full commit id"},
		{raw: "git+https://example.com/kate/notes.git@0123456", err: "not a full commit id"},
		{raw: "git+https://example.com/kate/notes.git@" + commit, flag: strings.Repeat("f", 40), err: "are different"},
		{raw: "git+https://example.com/kate/notes.git@" + commit + "#" + commit, err: "not both"},
		{raw: "git+http://example.com/kate/notes.git@" + commit, err: "only over https"},
		{raw: "git+ssh://git@example.com/kate/notes.git@" + commit, err: "only over https"},
		{raw: "git+file:///srv/notes.git@" + commit, err: "only over https"},
		{raw: "git+file:///srv/notes.git@" + commit, file: true, want: gitSpec{URL: "file:///srv/notes.git", Commit: commit}},
		{raw: "git+https://kate:token@example.com/kate/notes.git@" + commit, err: "user name or password"},
	}
	for _, c := range cases {
		ins.allowFileGit = c.file
		got, err := ins.parseGitURL(c.raw, c.flag)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("parseGitURL(%q, %q) err = %v, want %q", c.raw, c.flag, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("parseGitURL(%q, %q) = %+v, %v; want %+v", c.raw, c.flag, got, err, c.want)
		}
	}
}

func TestInstallFromAnArchiveAddress(t *testing.T) {
	w := newRemoteWorld(t)
	w.body = makeTreeTarGz(t,
		tentry{name: "notes-1.0/", kind: '5'},
		file("notes-1.0/footman.toml", remoteManifest("notes", "1.0.0")),
		file("notes-1.0/README.md", "docs"),
	)
	addr := w.srv.URL + "/releases/notes-1.0.tar.gz"
	res, err := w.install(addr+"#sha256="+sum(w.body), "y\n", Options{})
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if !res.Enabled || res.ID != "notes" {
		t.Errorf("result = %+v", res)
	}
	mustContain(t, w.out.String(), "Downloading the plugin from 127.0.0.1",
		"It comes from "+addr+", and the download's SHA-256 is "+sum(w.body)+", as you gave it.",
		"Do you want to install Notes? [y/N]", "Notes is installed and switched on.")
	rec, err := LoadRecord(w.state(), "notes")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Source != KindURL || rec.SourceDir != addr || rec.SourceSHA256 != sum(w.body) || !rec.SetupDone {
		t.Errorf("record = %+v", rec)
	}
	if !strings.Contains(strings.Join(rec.Approval.Summary, "\n"), "It comes from "+addr) {
		t.Errorf("the approval does not say where it came from: %q", rec.Approval.Summary)
	}
	if _, err := os.Stat(filepath.Join(host.AppDir(w.state(), "notes"), "README.md")); err != nil {
		t.Errorf("the archive's files are not in place: %v", err)
	}
	if got := w.leftovers(); strings.Join(got, ",") != "notes" {
		t.Errorf("the plugins folder holds %v; the download was not cleaned up", got)
	}

	// The same hash given with --sha256 works too, and is an update.
	if _, err := w.install(addr, "y\n", Options{SHA256: sum(w.body)}); err != nil {
		t.Fatalf("update: %v\n%s", err, w.out)
	}
}

func TestInstallFromAnArchiveAddressNeedsItsHash(t *testing.T) {
	w := newRemoteWorld(t)
	w.body = makeTreeTarGz(t, file("footman.toml", remoteManifest("notes", "1.0.0")))
	_, err := w.install(w.srv.URL+"/notes.tar.gz", "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "needs its SHA-256") {
		t.Fatalf("err = %v", err)
	}
	if w.hits != 0 {
		t.Errorf("something was downloaded without a hash")
	}
}

func TestInstallFromAnArchiveAddressRefusesAMismatch(t *testing.T) {
	w := newRemoteWorld(t)
	w.body = makeTreeTarGz(t, file("footman.toml", remoteManifest("notes", "1.0.0")))
	wrong := strings.Repeat("0", 64)
	_, err := w.install(w.srv.URL+"/notes.tar.gz#sha256="+wrong, "y\n", Options{})
	if !errors.Is(err, ErrChecksum) || !strings.Contains(err.Error(), "its SHA-256 is "+sum(w.body)) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(w.out.String(), "Do you want to install") {
		t.Errorf("the owner was asked about a download that did not match")
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a refused download left %v", got)
	}
}

func TestInstallFromAnArchiveAddressRefusesAHostileArchive(t *testing.T) {
	w := newRemoteWorld(t)
	w.body = makeTreeTarGz(t, file("footman.toml", remoteManifest("notes", "1.0.0")), file("../../escape", "x"))
	_, err := w.install(w.srv.URL+"/notes.tar.gz#sha256="+sum(w.body), "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), `".." part`) {
		t.Fatalf("err = %v", err)
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a refused archive left %v", got)
	}
}

func TestInstallFromAnArchiveAddressDoesNotBuild(t *testing.T) {
	w := newRemoteWorld(t)
	text := strings.Replace(remoteManifest("notes", "1.0.0"), "command = "+tomlList(testplugin.Command()), `command = ["./bin/notes"]`, 1)
	w.body = makeTreeTarGz(t, file("footman.toml", text), file("main.go", "package main\n"))
	built := false
	w.ins.Build = func(context.Context, string, string) error { built = true; return nil }
	_, err := w.install(w.srv.URL+"/notes.tar.gz#sha256="+sum(w.body), "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "does not build a plugin it fetched") {
		t.Fatalf("err = %v", err)
	}
	if built {
		t.Error("code fetched from the internet was built")
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a failed install left %v", got)
	}
}

func TestInstallRefusesToReplaceAPluginFromElsewhere(t *testing.T) {
	w := newRemoteWorld(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "footman.toml"), []byte(remoteManifest("notes", "1.0.0")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.install(dir, "y\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	w.body = makeTreeTarGz(t, file("footman.toml", remoteManifest("notes", "2.0.0")))
	_, err := w.install(w.srv.URL+"/notes.tar.gz#sha256="+sum(w.body), "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "remove that one first") {
		t.Fatalf("err = %v", err)
	}
	if rec, err := LoadRecord(w.state(), "notes"); err != nil || rec.Version != "1.0.0" || rec.Source != KindPath {
		t.Errorf("the installed plugin changed: %+v %v", rec, err)
	}
}

// gitRepo makes a bare repository with one commit holding files, and
// returns its file:// address and the commit.
func gitRepo(t *testing.T, files map[string]string, links map[string]string) (addr, commit string) {
	t.Helper()
	return gitRepoFormat(t, "", files, links)
}

// gitRepoFormat is gitRepo with the repository's object format ("sha1",
// "sha256", or "" for git's default).
func gitRepoFormat(t *testing.T, format string, files map[string]string, links map[string]string) (addr, commit string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	base := t.TempDir()
	work := filepath.Join(base, "work")
	bare := filepath.Join(base, "repo.git")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Kate", "-c", "user.email=kate@example.com", "-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	initArgs := []string{"init", "-q"}
	if format != "" {
		initArgs = append(initArgs, "--object-format="+format)
	}
	run(base, append(initArgs, work)...)
	for rel, body := range files {
		p := filepath.Join(work, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, target := range links {
		if err := os.Symlink(target, filepath.Join(work, rel)); err != nil {
			t.Fatal(err)
		}
	}
	run(work, "add", "-A")
	run(work, "commit", "-q", "-m", "first")
	commit = run(work, "rev-parse", "HEAD")
	// A later commit on the branch, which must not be what is installed.
	if err := os.WriteFile(filepath.Join(work, "later.txt"), []byte("later"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", "-A")
	run(work, "commit", "-q", "-m", "second")
	run(base, "clone", "-q", "--bare", work, bare)
	return "file://" + bare, commit
}

func TestInstallFromGit(t *testing.T) {
	addr, commit := gitRepo(t, map[string]string{"footman.toml": remoteManifest("notes", "1.0.0"), "README.md": "docs"},
		map[string]string{"escape": "/etc/passwd"})
	w := newRemoteWorld(t)
	w.ins.allowFileGit = true

	// The owner's own git settings are not used: a hook in them must not
	// run.
	home := t.TempDir()
	marker := filepath.Join(home, "hook-ran")
	hooks := filepath.Join(home, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\thooksPath = "+hooks+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	res, err := w.install("git+"+addr+"@"+commit, "y\n", Options{})
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if res.ID != "notes" {
		t.Errorf("result = %+v", res)
	}
	mustContain(t, w.out.String(), "Fetching commit "+commit, "It comes from the git repository "+addr+", at commit "+commit+".")
	rec, err := LoadRecord(w.state(), "notes")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Source != KindGit || rec.SourceDir != addr || rec.Commit != commit {
		t.Errorf("record = %+v", rec)
	}
	app := host.AppDir(w.state(), "notes")
	if _, err := os.Stat(filepath.Join(app, "later.txt")); err == nil {
		t.Error("a later commit was installed, not the one approved")
	}
	if fi, err := os.Lstat(filepath.Join(app, "escape")); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		t.Error("a link from the repository was made")
	}
	if _, err := os.Stat(filepath.Join(app, ".git")); err == nil {
		t.Error("the repository's .git folder was copied")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a git hook from the owner's settings ran")
	}
	if got := w.leftovers(); strings.Join(got, ",") != "notes" {
		t.Errorf("the plugins folder holds %v; the clone was not cleaned up", got)
	}
}

func TestInstallFromGitRefusesABranchAndAMissingCommit(t *testing.T) {
	addr, _ := gitRepo(t, map[string]string{"footman.toml": remoteManifest("notes", "1.0.0")}, nil)
	w := newRemoteWorld(t)
	w.ins.allowFileGit = true
	if _, err := w.install("git+"+addr+"@main", "y\n", Options{}); err == nil || !strings.Contains(err.Error(), "not a full commit id") {
		t.Fatalf("a branch: err = %v", err)
	}
	if _, err := w.install("git+"+addr, "y\n", Options{}); err == nil || !strings.Contains(err.Error(), "needs the commit") {
		t.Fatalf("no commit: err = %v", err)
	}
	_, err := w.install("git+"+addr+"@"+strings.Repeat("e", 40), "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "could not fetch commit") {
		t.Fatalf("an unknown commit: err = %v", err)
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a refused install left %v", got)
	}
	// file:// is for tests only.
	w.ins.allowFileGit = false
	if _, err := w.install("git+"+addr+"@"+strings.Repeat("e", 40), "y\n", Options{}); err == nil || !strings.Contains(err.Error(), "only over https") {
		t.Fatalf("file://: err = %v", err)
	}
}

func TestInstallFromGitFetchesSubmodulesOnlyWhenAsked(t *testing.T) {
	subAddr, _ := gitRepo(t, map[string]string{"helper.txt": "from the submodule"}, nil)
	addr, _ := gitRepo(t, map[string]string{"footman.toml": remoteManifest("notes", "1.0.0")}, nil)
	// Add the submodule to the main repository with a new commit.
	base := t.TempDir()
	work := filepath.Join(base, "work")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Kate", "-c", "user.email=kate@example.com", "-c", "protocol.file.allow=always"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(base, "clone", "-q", addr, work)
	run(work, "submodule", "add", "-q", subAddr, "vendor/helper")
	run(work, "commit", "-q", "-m", "add a submodule")
	run(work, "push", "-q", "origin", "HEAD:main")
	commit := run(work, "rev-parse", "HEAD")

	w := newRemoteWorld(t)
	w.ins.allowFileGit = true
	if _, err := w.install("git+"+addr+"@"+commit, "y\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "It has git submodules, which are not fetched: vendor/helper from "+subAddr+" at ", "--submodules")
	helper := filepath.Join(host.AppDir(w.state(), "notes"), "vendor", "helper", "helper.txt")
	if _, err := os.Stat(helper); err == nil {
		t.Fatal("a submodule was fetched without being asked for")
	}

	w.out.Reset()
	if _, err := w.install("git+"+addr+"@"+commit, "y\n", Options{Submodules: true}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(), "which Footman fetches too, at the commits the repository pins: vendor/helper")
	if b, err := os.ReadFile(helper); err != nil || string(b) != "from the submodule" {
		t.Fatalf("the submodule was not fetched: %q %v", b, err)
	}
	rec, err := LoadRecord(w.state(), "notes")
	if err != nil || !rec.Submodules {
		t.Errorf("record = %+v, %v", rec, err)
	}
}

func TestInstallFromAGitSHA256Repository(t *testing.T) {
	addr, commit := gitRepoFormat(t, "sha256", map[string]string{"footman.toml": remoteManifest("notes", "1.0.0")}, nil)
	if len(commit) != 64 {
		t.Fatalf("commit %q is not a SHA-256 id", commit)
	}
	w := newRemoteWorld(t)
	w.ins.allowFileGit = true
	if _, err := w.install("git+"+addr+"@"+commit, "y\n", Options{}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	rec, err := LoadRecord(w.state(), "notes")
	if err != nil || rec.Commit != commit {
		t.Errorf("record = %+v, %v", rec, err)
	}
}

func TestInstallFromGitStopsAFetchOverTheCap(t *testing.T) {
	// Random bytes do not compress, so the fetched pack is at least this
	// big.
	big := make([]byte, 256<<10)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	addr, commit := gitRepo(t, map[string]string{"footman.toml": remoteManifest("notes", "1.0.0"), "big.bin": string(big)}, nil)
	w := newRemoteWorld(t)
	w.ins.allowFileGit = true
	w.ins.fetchLimit = 64 << 10
	_, err := w.install("git+"+addr+"@"+commit, "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "larger than the 65536 bytes a plugin's download may be") {
		t.Fatalf("err = %v", err)
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a refused fetch left %v", got)
	}
}

func TestInstallFromGitStopsACheckoutOverTheCap(t *testing.T) {
	// Zeros compress to almost nothing, so the fetch is small and the
	// checkout is not.
	addr, commit := gitRepo(t, map[string]string{"footman.toml": remoteManifest("notes", "1.0.0"), "zeros.bin": strings.Repeat("\x00", 1<<20)}, nil)
	w := newRemoteWorld(t)
	w.ins.allowFileGit = true
	w.ins.fetchLimit = 64 << 10
	w.ins.limits = treeLimits{Bytes: 64 << 10}
	_, err := w.install("git+"+addr+"@"+commit, "y\n", Options{})
	if err == nil || !strings.Contains(err.Error(), "unpacks to more than the 131072 bytes allowed") {
		t.Fatalf("err = %v", err)
	}
}

func TestDirSize(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, n := range map[string]int{"x": 10, "a/y": 20, "a/b/z": 30} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := dirSize(dir); got != 60 {
		t.Errorf("dirSize = %d, want 60", got)
	}
	if got := dirSize(filepath.Join(dir, "missing")); got != 0 {
		t.Errorf("dirSize of a missing folder = %d", got)
	}
}

// A submodule's address is held to the same rules as the plugin's own: https
// only, no credentials in it, and a relative one stays on the parent's host.
func TestSubmoduleURLHoldsToHTTPS(t *testing.T) {
	ins := &Installer{}
	for _, c := range []struct {
		parent, raw, want string
		ok                bool
	}{
		{"https://example.com/org/repo", "https://example.com/org/lib", "https://example.com/org/lib", true},
		{"https://example.com/org/repo", "../lib", "https://example.com/org/lib", true},
		{"https://example.com/org/repo", "./vendor/lib", "https://example.com/org/repo/vendor/lib", true},
		{"https://example.com/org/repo", "http://example.com/org/lib", "", false},
		{"https://example.com/org/repo", "git://example.com/org/lib", "", false},
		{"https://example.com/org/repo", "ssh://git@example.com/org/lib", "", false},
		{"https://example.com/org/repo", "file:///etc", "", false}, // only tests may allow file://
		{"https://example.com/org/repo", "https://user:pw@example.com/org/lib", "", false},
	} {
		got, err := ins.submoduleURL(c.parent, c.raw)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("submoduleURL(%q, %q) = %q, %v; want %q (ok %v)", c.parent, c.raw, got, err, c.want, c.ok)
		}
	}
	ins.allowFileGit = true
	if _, err := ins.submoduleURL("file:///repo", "file:///repo/lib"); err != nil {
		t.Errorf("file:// refused in tests: %v", err)
	}
}
