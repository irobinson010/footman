package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The kinds of source a plugin is installed from (Record.Source).
const (
	KindFirstParty = "first-party"
	KindPath       = "path"
	KindURL        = "url"
	KindGit        = "git"
	KindMCP        = "mcp"
)

var (
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// commitRe is a full commit id: SHA-1 or SHA-256.
	commitRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// kindOf says what install argument arg names: an MCP server ("mcp:"), a git
// repository ("git+..." or an address ending in .git), an archive at an
// https address, or else a first-party plugin or a folder.
func kindOf(arg string) string {
	lower := strings.ToLower(arg)
	switch {
	case strings.HasPrefix(lower, "mcp:"):
		return KindMCP
	case strings.HasPrefix(lower, "git+"):
		return KindGit
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "file://"):
		p := lower
		if i := strings.IndexAny(p, "#?"); i >= 0 {
			p = p[:i]
		}
		if i := strings.LastIndex(p, "@"); i > strings.LastIndex(p, "/") {
			p = p[:i]
		}
		if strings.HasSuffix(strings.TrimSuffix(p, "/"), ".git") {
			return KindGit
		}
		return KindURL
	}
	return ""
}

// archiveSpec is an https address of a plugin archive with its pinned hash.
type archiveSpec struct {
	URL    string // without the fragment
	SHA256 string
	Format string // "tar.gz" or "zip"
}

// parseArchiveURL reads `https://.../plugin.tar.gz#sha256=<hex>`. The hash
// may instead come from --sha256 (flagSum); one of them is required, and
// when both are given they must agree.
func parseArchiveURL(raw, flagSum string) (archiveSpec, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return archiveSpec{}, fmt.Errorf("%q is not an address: %w", raw, err)
	}
	if u.Scheme != "https" {
		return archiveSpec{}, fmt.Errorf("plugins are downloaded only over https, and %q is %s", raw, u.Scheme)
	}
	if u.Host == "" {
		return archiveSpec{}, fmt.Errorf("%q has no host", raw)
	}
	if u.User != nil {
		return archiveSpec{}, errors.New("the address has a user name or password in it; Footman would keep it in the install record, so it is refused")
	}
	var fromURL string
	if f := u.Fragment; f != "" {
		v, ok := strings.CutPrefix(f, "sha256=")
		if !ok {
			return archiveSpec{}, fmt.Errorf("the part after # must be sha256=<64 hex digits>, not %q", f)
		}
		fromURL = strings.ToLower(v)
	}
	flagSum = strings.ToLower(strings.TrimSpace(flagSum))
	sum := fromURL
	switch {
	case fromURL != "" && flagSum != "" && fromURL != flagSum:
		return archiveSpec{}, errors.New("the SHA-256 after # in the address and the one given with --sha256 are different")
	case sum == "":
		sum = flagSum
	}
	if sum == "" {
		return archiveSpec{}, errors.New("a plugin from an address needs its SHA-256, so Footman can tell it got exactly the file you meant: " +
			"add #sha256=<64 hex digits> to the address, or --sha256 <64 hex digits>. The plugin's author publishes it with the release")
	}
	if !hexSHA256.MatchString(sum) {
		return archiveSpec{}, fmt.Errorf("%q is not a SHA-256 (64 hex digits)", sum)
	}
	u.Fragment, u.RawFragment = "", ""
	spec := archiveSpec{URL: u.String(), SHA256: sum}
	switch p := strings.ToLower(u.Path); {
	case strings.HasSuffix(p, ".tar.gz"), strings.HasSuffix(p, ".tgz"):
		spec.Format = "tar.gz"
	case strings.HasSuffix(p, ".zip"):
		spec.Format = "zip"
	default:
		return archiveSpec{}, fmt.Errorf("%s does not end in .tar.gz, .tgz or .zip; Footman installs plugins from those archives", path.Base(u.Path))
	}
	return spec, nil
}

// fetchDir makes a private working folder for one fetch, inside the plugins
// folder (which the install receipt records), so nothing is left in a shared
// temporary folder.
func (i *Installer) fetchDir() (string, error) {
	if err := ensurePrivateDir(i.stateDir()); err != nil {
		return "", err
	}
	return os.MkdirTemp(i.stateDir(), ".fetch-")
}

// fetchArchive downloads a plugin archive, checks its hash and unpacks it.
func (i *Installer) fetchArchive(ctx context.Context, raw string, o Options) (Source, error) {
	spec, err := parseArchiveURL(raw, o.SHA256)
	if err != nil {
		return Source{}, err
	}
	work, err := i.fetchDir()
	if err != nil {
		return Source{}, err
	}
	cleanup := func() { _ = os.RemoveAll(work) }
	f := Fetcher{}
	if i.Fetcher != nil {
		f = *i.Fetcher
	}
	if f.MaxDownload <= 0 {
		f.MaxDownload = DefaultMaxArchive
	}
	f.Progress = i.progress()
	i.printf("Downloading the plugin from %s...\n", hostOf(spec.URL))
	dl := filepath.Join(work, "download")
	err = f.download(ctx, path.Base(spec.URL), manifest.Source{URL: spec.URL, SHA256: spec.SHA256}, dl)
	i.endProgress()
	var ce *checksumError
	if errors.As(err, &ce) {
		cleanup()
		return Source{}, fmt.Errorf("%w: its SHA-256 is %s, not the %s you gave. Nothing was installed", ErrChecksum, ce.got, spec.SHA256)
	}
	if err != nil {
		cleanup()
		return Source{}, err
	}
	res, err := extractTree(dl, spec.Format, filepath.Join(work, "tree"), i.limits)
	if err != nil {
		cleanup()
		return Source{}, fmt.Errorf("the plugin's archive could not be used: %w", err)
	}
	if res.Links > 0 {
		i.printf("Left out %d link(s) in the archive: a plugin's folder holds only files and folders.\n", res.Links)
	}
	dir, err := pluginRoot(filepath.Join(work, "tree"))
	if err != nil {
		cleanup()
		return Source{}, fmt.Errorf("the archive from %s: %w", hostOf(spec.URL), err)
	}
	return Source{
		Dir: dir, Kind: KindURL, Origin: spec.URL, SHA256: spec.SHA256, fetched: true, cleanup: cleanup,
		lines: []string{fmt.Sprintf("  - It comes from %s, and the download's SHA-256 is %s, as you gave it.", spec.URL, spec.SHA256)},
	}, nil
}

// gitSpec is a git repository at one commit.
type gitSpec struct {
	URL    string
	Commit string
}

// parseGitURL reads `git+https://host/owner/repo.git@<commit>` (or
// `#<commit>`, or --commit). Only a full commit id is taken: a branch or a
// tag can be moved to other code after the owner approved it.
func (i *Installer) parseGitURL(raw, flagCommit string) (gitSpec, error) {
	raw = strings.TrimPrefix(raw, "git+")
	u, err := url.Parse(raw)
	if err != nil {
		return gitSpec{}, fmt.Errorf("%q is not an address: %w", raw, err)
	}
	if u.Scheme != "https" && (u.Scheme != "file" || !i.allowFileGit) {
		return gitSpec{}, fmt.Errorf("plugins are fetched from git only over https, and %q is %s", raw, u.Scheme)
	}
	if u.Scheme == "https" && u.Host == "" {
		return gitSpec{}, fmt.Errorf("%q has no host", raw)
	}
	if u.User != nil {
		return gitSpec{}, errors.New("the address has a user name or password in it; Footman would keep it in the install record, so it is refused")
	}
	if u.RawQuery != "" {
		return gitSpec{}, fmt.Errorf("%q has a query (?...), which a git address does not", raw)
	}
	ref := u.Fragment
	if i := strings.LastIndex(u.Path, "@"); i > strings.LastIndex(u.Path, "/") {
		if ref != "" {
			return gitSpec{}, errors.New("give the commit once: after @ or after #, not both")
		}
		ref = u.Path[i+1:]
		u.Path = u.Path[:i]
		u.RawPath = ""
	}
	u.Fragment, u.RawFragment = "", ""
	ref = strings.ToLower(ref)
	flagCommit = strings.ToLower(strings.TrimSpace(flagCommit))
	switch {
	case ref != "" && flagCommit != "" && ref != flagCommit:
		return gitSpec{}, errors.New("the commit in the address and the one given with --commit are different")
	case ref == "":
		ref = flagCommit
	}
	if ref == "" {
		return gitSpec{}, fmt.Errorf("a plugin from git needs the commit to install, so what you approve cannot change afterwards: "+
			"add @<commit> to the address, or --commit <commit>. `git ls-remote %s` shows the commit of each branch and tag", u.String())
	}
	if !commitRe.MatchString(ref) {
		return gitSpec{}, fmt.Errorf("%q is not a full commit id. A branch, a tag or a short id can be moved to other code after you approve it, "+
			"so give the whole commit id, 40 characters (64 for a SHA-256 repository); `git ls-remote %s` shows it", ref, u.String())
	}
	return gitSpec{URL: u.String(), Commit: ref}, nil
}

// gitBase are the options every git command of an install gets: no hooks,
// no file system monitor, links checked out as plain files, only the
// allowed protocols, no submodules unless asked for one by one, and every
// object checked as it comes. GIT_CONFIG_GLOBAL and GIT_CONFIG_NOSYSTEM keep
// the owner's own git settings (aliases, filters, credential helpers,
// rewritten addresses) out of it.
func (i *Installer) gitBase() []string {
	args := []string{
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.symlinks=false",
		"-c", "core.autocrlf=false",
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "submodule.recurse=false",
		"-c", "fetch.recurseSubmodules=false",
		"-c", "transfer.fsckObjects=true",
		"-c", "init.defaultBranch=main",
		"-c", "advice.detachedHead=false",
	}
	if i.allowFileGit {
		args = append(args, "-c", "protocol.file.allow=always")
	}
	return args
}

// gitEnv is git's whole environment: what it needs to reach the network
// through a proxy, and nothing that prompts.
func gitEnv(home string) []string {
	env := []string{
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"SSH_ASKPASS=",
	}
	for _, k := range []string{"PATH", "LANG", "LC_ALL", "TZ", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
		"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// gitTimeout bounds one git command of an install.
const gitTimeout = 10 * time.Minute

// gitWaitDelay is how long a stopped git's output is waited for.
const gitWaitDelay = 2 * time.Second

// git runs one git command in dir and returns its standard output.
func (i *Installer) git(ctx context.Context, home, dir string, args ...string) (string, error) {
	bin := findProgram("git", "", i.searchPath())
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("git"); err != nil {
			return "", errors.New("installing from git needs the git program, which was not found")
		}
	}
	full := append(i.gitBase(), args...)
	// A server that trickles a repository forever does not hold the
	// install up for ever.
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, full...) //nolint:gosec // git, with hooks and the owner's config switched off
	cmd.Dir = dir
	cmd.Env = gitEnv(home)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	// Stopping git stops its helpers too, and a helper left holding git's
	// output open does not keep Run waiting.
	ownGroup(cmd)
	cmd.WaitDelay = gitWaitDelay
	err := cmd.Run()
	killGroup(cmd) // nothing git started outlives it
	if err != nil {
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > 800 {
			msg = msg[:800] + "..."
		}
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, printable(msg))
	}
	return out.String(), nil
}

// DefaultMaxFetch caps what one git fetch of an install may write to disk
// (ADR-0084), the same as an archive download: git itself has no limit.
const DefaultMaxFetch = DefaultMaxArchive

// fetchPoll is how often the size of a fetch in progress is checked.
const fetchPoll = 100 * time.Millisecond

// errTooBig marks a git command stopped for filling its folder past a cap.
var errTooBig = errors.New("too big")

// gitCapped runs one git command in dir like git, and stops it once the
// files under dir add up to more than limit bytes. The size is checked while
// it runs and again when it ends, so a fast command over the cap is refused
// too.
func (i *Installer) gitCapped(ctx context.Context, home, dir string, limit int64, args ...string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var over atomic.Bool
	stop, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		t := time.NewTicker(fetchPoll)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if dirSize(dir) > limit {
					over.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	out, err := i.git(ctx, home, dir, args...)
	close(stop)
	<-watched
	if over.Load() || dirSize(dir) > limit {
		return "", errTooBig
	}
	return out, err
}

// dirSize adds up the sizes of the regular files under dir. Files that come
// and go while git works (its temporary packs) are skipped.
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // a file that went away counts nothing
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// maxFetch is the cap on one fetch.
func (i *Installer) maxFetch() int64 {
	if i.fetchLimit > 0 {
		return i.fetchLimit
	}
	return DefaultMaxFetch
}

// gitCheckout fetches one commit, and only it, into a new repository at
// dir, and checks it out. A 64-character commit is a SHA-256 repository's,
// which needs a repository made for that object format. The fetch may write
// at most maxFetch bytes, and the checkout the unpacking limit on top.
func (i *Installer) gitCheckout(ctx context.Context, home, dir, repoURL, commit string) error {
	initArgs := []string{"init", "-q"}
	if len(commit) == 64 {
		initArgs = append(initArgs, "--object-format=sha256")
	}
	if _, err := i.git(ctx, home, filepath.Dir(dir), append(initArgs, dir)...); err != nil {
		return err
	}
	limit := i.maxFetch()
	_, err := i.gitCapped(ctx, home, dir, limit, "fetch", "-q", "--depth", "1", "--no-tags", "--no-recurse-submodules", repoURL, commit)
	if errors.Is(err, errTooBig) {
		return fmt.Errorf("the repository at %s is larger than the %s a plugin's download may be, so the fetch was stopped and nothing was installed", repoURL, sizeText(limit))
	}
	if err != nil {
		return fmt.Errorf("could not fetch commit %s from %s (%w)", commit, repoURL, err)
	}
	limit += i.limits.withDefaults().Bytes
	_, err = i.gitCapped(ctx, home, dir, limit, "checkout", "-q", "--detach", "FETCH_HEAD")
	if errors.Is(err, errTooBig) {
		return fmt.Errorf("commit %s from %s unpacks to more than the %s allowed, so it was stopped and nothing was installed", commit, repoURL, sizeText(limit))
	}
	if err != nil {
		return err
	}
	head, err := i.git(ctx, home, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(head) != commit {
		return fmt.Errorf("git checked out %s, not the commit %s that was asked for", strings.TrimSpace(head), commit)
	}
	return nil
}

// submodule is one entry of a repository's .gitmodules, at the commit the
// repository pins.
type submodule struct {
	Path, URL, Commit string
}

// submodules reads .gitmodules and the commit each submodule is pinned at.
// An entry with an unsafe path or an address that is not allowed is an
// error: the owner is told before anything is approved.
func (i *Installer) submodules(ctx context.Context, home, dir, parentURL string) ([]submodule, error) {
	if _, err := os.Lstat(filepath.Join(dir, ".gitmodules")); err != nil {
		return nil, nil //nolint:nilerr // no submodules
	}
	out, err := i.git(ctx, home, dir, "config", "-f", ".gitmodules", "--get-regexp", `^submodule\..*\.(path|url)$`)
	if err != nil {
		return nil, fmt.Errorf("read .gitmodules: %w", err)
	}
	type entry struct{ path, url string }
	byName := map[string]*entry{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		key, val, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		key = strings.TrimPrefix(key, "submodule.")
		name, field := key, ""
		if j := strings.LastIndex(key, "."); j >= 0 {
			name, field = key[:j], key[j+1:]
		}
		e := byName[name]
		if e == nil {
			e = &entry{}
			byName[name] = e
		}
		switch field {
		case "path":
			e.path = val
		case "url":
			e.url = val
		}
	}
	var subs []submodule
	for name, e := range byName {
		rel, err := entryPath(e.path)
		if err != nil || rel == "" {
			return nil, fmt.Errorf("the submodule %q has an unsafe path %q", name, e.path)
		}
		u, err := i.submoduleURL(parentURL, e.url)
		if err != nil {
			return nil, fmt.Errorf("the submodule %s: %w", rel, err)
		}
		tree, err := i.git(ctx, home, dir, "ls-tree", "HEAD", "--", rel)
		if err != nil {
			return nil, err
		}
		f := strings.Fields(tree)
		if len(f) < 3 || f[0] != "160000" || !commitRe.MatchString(f[2]) {
			continue // listed in .gitmodules but not part of this commit
		}
		subs = append(subs, submodule{Path: rel, URL: u, Commit: f[2]})
	}
	sort.Slice(subs, func(a, b int) bool { return subs[a].Path < subs[b].Path })
	return subs, nil
}

// submoduleURL resolves a submodule's address, which may be relative to the
// repository's own, and holds it to the same protocols.
func (i *Installer) submoduleURL(parent, raw string) (string, error) {
	if strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") {
		p, err := url.Parse(parent)
		if err != nil {
			return "", err
		}
		p.Path = path.Join(p.Path, raw)
		return p.String(), nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && (u.Scheme != "file" || !i.allowFileGit)) || u.User != nil {
		return "", fmt.Errorf("its address %q is not an https address", raw)
	}
	return u.String(), nil
}

// fetchGit clones a repository at one commit, without running anything from
// it, and lists its submodules for the approval.
func (i *Installer) fetchGit(ctx context.Context, raw string, o Options) (Source, error) {
	spec, err := i.parseGitURL(raw, o.Commit)
	if err != nil {
		return Source{}, err
	}
	work, err := i.fetchDir()
	if err != nil {
		return Source{}, err
	}
	cleanup := func() { _ = os.RemoveAll(work) }
	home := filepath.Join(work, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		cleanup()
		return Source{}, err
	}
	repo := filepath.Join(work, "repo")
	i.printf("Fetching commit %s from %s...\n", spec.Commit, spec.URL)
	if err := i.gitCheckout(ctx, home, repo, spec.URL, spec.Commit); err != nil {
		cleanup()
		return Source{}, err
	}
	subs, err := i.submodules(ctx, home, repo, spec.URL)
	if err != nil {
		cleanup()
		return Source{}, err
	}
	if err := checkTreeSize(repo, i.limits.withDefaults()); err != nil {
		cleanup()
		return Source{}, err
	}
	dir, err := pluginRoot(repo)
	if err != nil {
		cleanup()
		return Source{}, fmt.Errorf("the repository at %s: %w", spec.Commit, err)
	}
	src := Source{
		Dir: dir, Kind: KindGit, Origin: spec.URL, Commit: spec.Commit, fetched: true, cleanup: cleanup,
		lines: []string{fmt.Sprintf("  - It comes from the git repository %s, at commit %s.", spec.URL, spec.Commit)},
	}
	if len(subs) > 0 {
		var names []string
		for _, s := range subs {
			names = append(names, fmt.Sprintf("%s from %s at %s", s.Path, s.URL, s.Commit))
		}
		if o.Submodules {
			src.lines = append(src.lines, "  - It has git submodules, which Footman fetches too, at the commits the repository pins: "+strings.Join(names, "; ")+".")
			src.Submodules = true
			src.afterYes = func(ctx context.Context) error {
				for _, s := range subs {
					at := filepath.Join(repo, filepath.FromSlash(s.Path))
					if fi, err := os.Lstat(at); err == nil && !fi.IsDir() {
						return fmt.Errorf("the submodule %s is not a folder in the repository", s.Path)
					}
					if err := os.RemoveAll(at); err != nil {
						return err
					}
					i.printf("Fetching the submodule %s...\n", s.Path)
					if err := i.gitCheckout(ctx, home, at, s.URL, s.Commit); err != nil {
						return fmt.Errorf("the submodule %s: %w", s.Path, err)
					}
				}
				return checkTreeSize(repo, i.limits.withDefaults())
			}
		} else {
			src.lines = append(src.lines, "  - It has git submodules, which are not fetched: "+strings.Join(names, "; ")+
				". To fetch them too, install again with --submodules.")
		}
	}
	return src, nil
}

// checkTreeSize refuses a checked-out tree over the unpacking limits.
func checkTreeSize(dir string, lim treeLimits) error {
	var total int64
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		n++
		if n > lim.Entries {
			return fmt.Errorf("the repository has more than %d files", lim.Entries)
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
			if total > lim.Bytes {
				return fmt.Errorf("the repository is larger than the %d bytes allowed", lim.Bytes)
			}
		}
		return nil
	})
	return err
}

// sizeText says a size limit in words: whole MiB when it is at least one,
// else bytes.
func sizeText(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}
