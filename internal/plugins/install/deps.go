package install

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// Limits on what a requirement may download and unpack, so a wrong URL or a
// hostile archive cannot fill the disk.
const (
	DefaultMaxDownload = 1 << 30 // 1 GiB
	DefaultMaxProgram  = 2 << 30 // 2 GiB, unpacked
)

// ErrChecksum is returned when a download is not the file the manifest pinned.
var ErrChecksum = errors.New("the download does not match the checksum pinned in the plugin, so it was thrown away")

// Fetcher downloads and unpacks the programs a plugin requires. The zero
// value works.
type Fetcher struct {
	// Client defaults to a client that only follows redirects to https.
	Client *http.Client
	// Progress is called while a download runs; total is 0 when unknown.
	Progress    func(name string, done, total int64)
	MaxDownload int64
	MaxProgram  int64
}

func (f *Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{CheckRedirect: httpsOnly}
}

func httpsOnly(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing a redirect to %s", req.URL.Scheme)
	}
	return nil
}

// Fetch downloads src, checks its SHA-256 against the pinned value and puts
// the program at depsDir/<name>. The deps folder is private (0700) and so
// is the program. Nothing is written outside depsDir, and a failed or
// mismatched download leaves nothing behind.
func (f *Fetcher) Fetch(ctx context.Context, name string, src manifest.Source, depsDir string) error {
	if err := ensurePrivateDir(depsDir); err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(depsDir), ".fetch-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()

	dl := filepath.Join(work, "download")
	if err := f.download(ctx, name, src, dl); err != nil {
		return err
	}
	out := filepath.Join(work, "program")
	limit := f.MaxProgram
	if limit <= 0 {
		limit = DefaultMaxProgram
	}
	switch src.ResolvedFormat() {
	case "binary":
		err = copyFileMode(dl, out, 0o700)
	case "tar.gz":
		err = extractTar(dl, src.Binary, out, limit)
	case "zip":
		err = extractZip(dl, src.Binary, out, limit)
	default:
		err = fmt.Errorf("unknown archive format %q", src.Format)
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(out, 0o700); err != nil {
		return err
	}
	return os.Rename(out, filepath.Join(depsDir, name))
}

func (f *Fetcher) download(ctx context.Context, name string, src manifest.Source, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "footman-plugin-install")
	resp, err := f.client().Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: the server answered %s", name, resp.Status)
	}
	limit := f.MaxDownload
	if limit <= 0 {
		limit = DefaultMaxDownload
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("download %s: the file is %d bytes, more than the %d allowed", name, resp.ContentLength, limit)
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	pr := &progressWriter{name: name, total: resp.ContentLength, fn: f.Progress}
	n, copyErr := io.Copy(io.MultiWriter(out, h, pr), io.LimitReader(resp.Body, limit+1))
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("download %s: %w", name, copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limit {
		return fmt.Errorf("download %s: more than the %d bytes allowed", name, limit)
	}
	pr.finish()
	if got := hex.EncodeToString(h.Sum(nil)); got != src.SHA256 {
		return &checksumError{name: name, got: got, want: src.SHA256}
	}
	return nil
}

// checksumError is ErrChecksum with the hash that came.
type checksumError struct{ name, got, want string }

func (e *checksumError) Error() string { return fmt.Sprintf("%v (%s)", ErrChecksum, e.name) }

func (e *checksumError) Is(target error) bool { return target == ErrChecksum }

// progressWriter reports at most about twenty times a second, and once at
// the end.
type progressWriter struct {
	name        string
	total, done int64
	last        time.Time
	fn          func(name string, done, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.fn != nil && time.Since(p.last) > 50*time.Millisecond {
		p.last = time.Now()
		p.fn(p.name, p.done, p.total)
	}
	return len(b), nil
}

func (p *progressWriter) finish() {
	if p.fn != nil {
		p.fn(p.name, p.done, p.done)
	}
}

// safeName reports whether an archive entry name stays inside the archive:
// relative, with no ".." part.
func safeName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || filepath.IsAbs(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

func cleanEntry(name string) string {
	return strings.TrimPrefix(path.Clean(name), "./")
}

// extractTar copies the one regular file called want out of a .tar.gz into
// dest. Nothing else in the archive is ever written. An entry with an
// unsafe name, and a wanted entry that is a link, refuse the whole archive.
func extractTar(archive, want, dest string, limit int64) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("not a .tar.gz archive: %w", err)
	}
	tr := tar.NewReader(zr)
	want = cleanEntry(want)
	found := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		if !safeName(h.Name) {
			return fmt.Errorf("the archive has an unsafe path %q, so it was refused", h.Name)
		}
		if cleanEntry(h.Name) != want {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%q in the archive is not a plain file (it is a link or folder), so it was refused", h.Name)
		}
		if h.Size > limit {
			return fmt.Errorf("%q is %d bytes unpacked, more than the %d allowed", h.Name, h.Size, limit)
		}
		if err := writeLimited(dest, tr, limit); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("the archive has no %q", want)
	}
	return nil
}

func extractZip(archive, want, dest string, limit int64) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("not a .zip archive: %w", err)
	}
	defer func() { _ = zr.Close() }()
	want = cleanEntry(want)
	found := false
	for _, e := range zr.File {
		if !safeName(e.Name) {
			return fmt.Errorf("the archive has an unsafe path %q, so it was refused", e.Name)
		}
		if cleanEntry(e.Name) != want {
			continue
		}
		if !e.Mode().IsRegular() {
			return fmt.Errorf("%q in the archive is not a plain file (it is a link or folder), so it was refused", e.Name)
		}
		if e.UncompressedSize64 > uint64(limit) {
			return fmt.Errorf("%q is %d bytes unpacked, more than the %d allowed", e.Name, e.UncompressedSize64, limit)
		}
		rc, err := e.Open()
		if err != nil {
			return err
		}
		err = writeLimited(dest, rc, limit)
		_ = rc.Close()
		if err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("the archive has no %q", want)
	}
	return nil
}

// writeLimited writes r to a new file at dest, failing when r has more than
// limit bytes (a header can lie about the size).
func writeLimited(dest string, r io.Reader, limit int64) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(r, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("the file is larger than the %d bytes allowed", limit)
	}
	return err
}

func copyFileMode(src, dest string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// ensurePrivateDir makes dir (and its parents) and sets it to 0700.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// CheckResult says what a requirement's check found.
type CheckResult struct {
	// Found: the program exists and ran.
	Found bool
	// OK: it is also new enough.
	OK      bool
	Path    string
	Version string
	// Problem is a plain sentence when OK is false.
	Problem string
}

// Checker runs a requirement's check. Run is a seam for tests; the zero
// value runs the real program.
type Checker struct {
	// Run runs argv[0] (an absolute path) with the arguments and returns its
	// combined output. Nil runs the program for real, with a 20 second limit.
	Run func(ctx context.Context, argv []string, env []string) ([]byte, error)
}

// Check looks for the requirement first in depsDir, then on the PATH in
// searchPath, runs its check command and compares the version.
func (c Checker) Check(ctx context.Context, req manifest.Requirement, depsDir, searchPath string) CheckResult {
	exe := findProgram(req.Name, depsDir, searchPath)
	if exe == "" {
		return CheckResult{Problem: req.Name + " is not installed"}
	}
	argv := append([]string{exe}, req.Check.Command[1:]...)
	env := []string{"PATH=" + host.PathWithDeps(depsDir, searchPath)}
	for _, k := range []string{"HOME", "LANG", "LC_ALL", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	run := c.Run
	if run == nil {
		run = runOutput
	}
	out, err := run(ctx, argv, env)
	res := CheckResult{Path: exe}
	if err != nil && len(out) == 0 {
		res.Problem = fmt.Sprintf("%s is there but did not run (%v)", req.Name, err)
		return res
	}
	res.Found = true
	if req.Check.VersionRegex == "" {
		if err != nil {
			res.Problem = fmt.Sprintf("%s reported a problem when checked (%v)", req.Name, err)
			return res
		}
		res.OK = true
		return res
	}
	m := regexp.MustCompile(req.Check.VersionRegex).FindSubmatch(out)
	if m == nil {
		res.Problem = req.Name + " ran, but its version could not be read"
		return res
	}
	res.Version = string(m[1])
	if req.Check.MinVersion != "" && !manifest.VersionAtLeast(res.Version, req.Check.MinVersion) {
		res.Problem = fmt.Sprintf("%s %s is too old (need %s or newer)", req.Name, res.Version, req.Check.MinVersion)
		return res
	}
	res.OK = true
	return res
}

func runOutput(ctx context.Context, argv, env []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the plugin's declared check
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if len(out) > 64<<10 {
		out = out[:64<<10]
	}
	return out, err
}

// findProgram looks for name in depsDir, then in the folders of searchPath.
func findProgram(name, depsDir, searchPath string) string {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = append(exts, ".exe", ".cmd", ".bat")
	}
	dirs := []string{depsDir}
	dirs = append(dirs, filepath.SplitList(searchPath)...)
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, e := range exts {
			p := filepath.Join(d, name+e)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && (runtime.GOOS == "windows" || st.Mode()&0o111 != 0) {
				return p
			}
		}
	}
	return ""
}

// linkProgram makes depsDir/<name> point at an already installed program, so
// the plugin finds it whatever PATH the daemon was started with. Where links
// are not possible it does nothing: the program is on PATH anyway.
func linkProgram(depsDir, name, target string) error {
	if err := ensurePrivateDir(depsDir); err != nil {
		return err
	}
	dest := filepath.Join(depsDir, name)
	if target == dest {
		return nil
	}
	_ = os.Remove(dest)
	if err := os.Symlink(target, dest); err != nil {
		return nil //nolint:nilerr // links are a convenience
	}
	return nil
}
