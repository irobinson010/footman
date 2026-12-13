package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// Source is a plugin folder found or fetched for `footman plugin install`.
type Source struct {
	// Dir holds footman.toml.
	Dir string
	// Kind is KindFirstParty (found by id in a plugins folder shipped with
	// Footman), KindPath (a folder the user named), KindURL (an archive
	// downloaded from an https address), KindGit (a repository at a
	// commit) or KindMCP (a manifest Footman made for an existing MCP
	// server, ADR-0084).
	Kind string
	// Origin is where it came from, as the record keeps it: the folder,
	// the archive's address, the repository's address, or the MCP
	// server's runner and package ("npx:@scope/name@1.2.3").
	Origin string
	// SHA256 is the archive's hash (KindURL); Commit the commit (KindGit),
	// and Submodules whether its submodules were fetched.
	SHA256     string
	Commit     string
	Submodules bool

	// fetched: it came from the network, so it is never built here.
	fetched bool
	// lines say, in the approval, where it comes from.
	lines []string
	// afterYes runs once the owner approved, before the plugin is put in
	// place (fetching git submodules).
	afterYes func(ctx context.Context) error
	// cleanup removes what fetching left behind.
	cleanup func()
	// mcp is what was installed for an MCP server.
	mcp *MCPRecord
}

// Close removes what fetching the source left behind.
func (s Source) Close() {
	if s.cleanup != nil {
		s.cleanup()
	}
}

// FirstPartyDirs lists the plugins folders that may hold first-party
// plugins: a "plugins" folder in each start folder and in each of its
// parents (up to six levels), so a `footman` run from a source checkout's
// bin/ folder or from inside the checkout finds the plugins/ folder next to
// it. Released builds will add their own folder here (ADR-0056).
func FirstPartyDirs(starts ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range starts {
		if s == "" {
			continue
		}
		d, err := filepath.Abs(s)
		if err != nil {
			continue
		}
		for range 6 {
			cand := filepath.Join(d, "plugins")
			if st, err := os.Stat(cand); err == nil && st.IsDir() && !seen[cand] {
				seen[cand] = true
				out = append(out, cand)
			}
			parent := filepath.Dir(d)
			if parent == d {
				break
			}
			d = parent
		}
	}
	return out
}

// Resolve finds the plugin arg names: a plugin id (looked up in dirs, the
// first-party plugins folders) or a path to a plugin folder or its
// footman.toml.
func Resolve(arg string, dirs []string) (Source, error) {
	if arg == "" {
		return Source{}, errors.New("say which plugin: a name such as `signal`, or the path of a plugin folder")
	}
	if !idPattern.MatchString(arg) || strings.ContainsAny(arg, `/\`) {
		p := arg
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return Source{}, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return Source{}, fmt.Errorf("%s: %w", arg, err)
		}
		if !st.IsDir() {
			if filepath.Base(abs) != manifest.FileName {
				return Source{}, fmt.Errorf("%s is not a plugin folder or a %s file", arg, manifest.FileName)
			}
			abs = filepath.Dir(abs)
		}
		if _, err := os.Stat(filepath.Join(abs, manifest.FileName)); err != nil {
			return Source{}, fmt.Errorf("%s has no %s", abs, manifest.FileName)
		}
		return Source{Dir: abs, Kind: KindPath, Origin: abs}, nil
	}
	// A bare word that is also a folder in the current directory is still an
	// id: a path needs a slash or a dot, so a name never changes meaning
	// because of where the user is.
	for _, d := range dirs {
		cand := filepath.Join(d, arg)
		if _, err := os.Stat(filepath.Join(cand, manifest.FileName)); err == nil {
			return Source{Dir: cand, Kind: KindFirstParty, Origin: cand}, nil
		}
	}
	avail := Available(dirs)
	msg := fmt.Sprintf("there is no plugin called %q here", arg)
	if len(avail) > 0 {
		var ids []string
		for _, a := range avail {
			ids = append(ids, a.ID)
		}
		msg += " (available: " + strings.Join(ids, ", ") + ")"
	}
	return Source{}, errors.New(msg + "; to install one from a folder, give its path, such as ./my-plugin")
}

// Available is a first-party plugin that can be installed.
type AvailablePlugin struct {
	ID, Name, Description, Dir string
}

// Available lists the plugins in the first-party folders.
func Available(dirs []string) []AvailablePlugin {
	var out []AvailablePlugin
	seen := map[string]bool{}
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() || seen[e.Name()] {
				continue
			}
			man, _, err := manifest.Load(filepath.Join(d, e.Name()))
			if err != nil || man.Plugin.ID != e.Name() {
				continue
			}
			seen[e.Name()] = true
			out = append(out, AvailablePlugin{ID: man.Plugin.ID, Name: man.Plugin.Name, Description: man.Plugin.Description, Dir: filepath.Join(d, e.Name())})
		}
	}
	return out
}

// skipInCopy: what is not copied into the installed plugin. Go source and
// module files are not needed once the program is built, and tests and
// test data are never needed.
func skipInCopy(rel string, d fs.DirEntry) bool {
	name := d.Name()
	if d.IsDir() {
		return name == ".git" || name == "testdata"
	}
	return strings.HasSuffix(name, ".go") || name == "go.mod" || name == "go.sum"
}

// copyTree copies the regular files and folders of src into dst. Links are
// never followed or copied. Files keep an owner-only executable bit.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if rel == "." {
			return os.MkdirAll(dst, 0o700)
		}
		if skipInCopy(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o700)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			mode := os.FileMode(0o600)
			if info.Mode()&0o111 != 0 {
				mode = 0o700
			}
			return copyFileMode(path, target, mode)
		}
		return nil // links and special files are left behind
	})
}

// hasGoSource reports whether dir holds Go source for a program.
func hasGoSource(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

// moduleRoot walks up from dir to the folder holding go.mod.
func moduleRoot(dir string) (string, bool) {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, true
		}
		p := filepath.Dir(d)
		if p == d {
			return "", false
		}
		d = p
	}
}

// goBuild builds the Go package in srcDir into out.
func goBuild(ctx context.Context, srcDir, out string) error {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return errNoGo
	}
	root, ok := moduleRoot(srcDir)
	if !ok {
		return errors.New("the plugin's Go source is not inside a Go module, so it cannot be built here")
	}
	rel, err := filepath.Rel(root, srcDir)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, goBin, "build", "-o", out, "./"+filepath.ToSlash(rel)) //nolint:gosec // go build of the plugin being installed
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		tail := strings.TrimSpace(buf.String())
		if len(tail) > 1500 {
			tail = "..." + tail[len(tail)-1500:]
		}
		return fmt.Errorf("building the plugin failed: %w\n%s", err, tail)
	}
	return nil
}

var errNoGo = errors.New("the Go toolchain is not installed")

// stageApp copies the plugin into stage and makes sure its program exists:
// built from Go source when there is source and a Go toolchain, else the
// prebuilt file that comes with it.
//
// A plugin fetched from the network (noBuild) is never built: running a
// compiler on code nobody has looked at yet, with the owner's rights and the
// network, is not something an approval of the plugin's permissions covers
// (ADR-0084). It must carry its program.
func stageApp(ctx context.Context, src string, man *manifest.Manifest, stage string, build func(ctx context.Context, srcDir, out string) error, warn io.Writer, noBuild bool) (built bool, err error) {
	if err := os.RemoveAll(stage); err != nil {
		return false, err
	}
	if err := copyTree(src, stage); err != nil {
		return false, fmt.Errorf("copy the plugin: %w", err)
	}
	prog := programPath(man)
	if prog == "" {
		return false, nil // a program found on PATH, such as uvx or npx
	}
	out := filepath.Join(stage, filepath.FromSlash(prog))
	if noBuild {
		if st, err := os.Stat(out); err != nil || st.IsDir() {
			return false, fmt.Errorf("the plugin's program %s is not in what was downloaded. Footman does not build a plugin it fetched from the internet: "+
				"use a release that has the program built for this computer, or build it yourself and install the folder", prog)
		}
		return false, nil
	}
	if hasGoSource(src) {
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return false, err
		}
		err := build(ctx, src, out)
		switch {
		case err == nil:
			return true, os.Chmod(out, 0o700)
		case errors.Is(err, errNoGo):
			if _, serr := os.Stat(out); serr == nil {
				_, _ = fmt.Fprintln(warn, "Go is not installed, so I am using the program that was already built.")
				return false, nil
			}
			return false, errors.New("this plugin has to be built from its source, and Go is not installed. " +
				"Install Go from https://go.dev/dl/ and run this again, or get a Footman release that comes with the plugin already built")
		default:
			return false, err
		}
	}
	if st, err := os.Stat(out); err != nil || st.IsDir() {
		return false, fmt.Errorf("the plugin's program %s is missing", prog)
	}
	return false, nil
}
