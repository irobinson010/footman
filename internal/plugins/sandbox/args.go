// Package sandbox runs plugins inside bubblewrap on Linux (design §29,
// ADR-0080). It turns a plugin's manifest into bwrap's arguments: the system
// folders read-only, the plugin's own folder read-only, its data folder
// read-write, the folders its manifest asks for with their declared mode, a
// private /tmp, every namespace unshared, and the network shared only when
// the manifest asks for it. It also finds out whether bubblewrap works on
// this computer, and says how to fix it when it does not.
//
// The environment is not part of the arguments: the host already builds a
// plugin's whole environment (ADR-0053), and bwrap passes it on unchanged,
// so a secret in it never appears on a command line.
//
// Per-host network filtering is not done here; it is planned as a local
// proxy.
package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// Hostname is the name a sandboxed plugin sees for the computer, so it never
// learns the real one.
const Hostname = "footman-plugin"

// Spec is everything the arguments are made from. Every folder is an absolute
// path as the host sees it; inside the sandbox each appears at the same path,
// so the plugin's environment (HOME, FOOTMAN_PLUGIN_DIR, ...) is unchanged.
type Spec struct {
	// Command is the program, as an absolute path, and its arguments.
	Command []string
	// AppDir is the plugin's own folder: read-only, and the working folder.
	AppDir string
	// DataDir is the plugin's data folder (its HOME): read-write. It must
	// exist.
	DataDir string
	// DepsDir holds the programs it requires (ADR-0056): read-only when it
	// exists. A link in it to a program elsewhere makes that program
	// visible too.
	DepsDir string
	// Home is the owner's home folder, what "~/" means in the manifest.
	Home string
	// Read and Write are the manifest's [permissions.filesystem] entries.
	Read, Write []string
	// Network shares the network namespace (the manifest asks for any host).
	Network bool
	// Protect lists Footman's own folders (data, config, cache). Where a
	// granted folder contains one, it is hidden behind an empty folder, so
	// a plugin never sees another plugin's data or Footman's state; a
	// granted folder inside one is refused.
	Protect []string
	// Identity is a folder holding the passwd and group files shown at
	// /etc/passwd and /etc/group (see WriteIdentity). Empty shows none.
	Identity string

	// Root is where host paths are looked up (tests): a link's target and
	// whether a path exists are read under Root, while the arguments name
	// the paths as the host sees them. Empty is the real root.
	Root string
}

// Plan is bwrap's arguments and what was left out.
type Plan struct {
	// Args are bwrap's arguments, ending with "--" and the command.
	Args []string
	// Notes say, in plain words, which granted paths do not exist and so
	// were left out.
	Notes []string
}

// systemDirs are the read-only system folders. On a merged-/usr system the
// top-level ones are links into /usr and are made as links.
var systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/nix/store"}

// etcFiles are the parts of /etc a program needs to resolve names, check TLS
// certificates, load shared libraries, tell the time and start a Java
// runtime. The rest of /etc is not shown.
var etcFiles = []string{
	"/etc/resolv.conf", "/etc/hosts", "/etc/host.conf", "/etc/nsswitch.conf", "/etc/gai.conf",
	"/etc/services", "/etc/protocols",
	"/etc/ssl", "/etc/pki", "/etc/ca-certificates", "/etc/ca-certificates.conf", "/etc/crypto-policies",
	"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d",
	"/etc/localtime", "/etc/timezone",
	"/etc/alternatives",
}

// etcJava reports whether an /etc entry is Java's configuration
// (/etc/java-17-openjdk and the like), which a JVM program such as
// signal-cli reads through links from /usr/lib/jvm.
func etcJava(name string) bool { return name == "java" || strings.HasPrefix(name, "java-") }

// Args builds bwrap's arguments for s. An error means the manifest asks for
// something the sandbox will not grant (a relative path, a ".." part, a
// folder that holds the whole home folder, a folder inside Footman's own,
// also when reached through a link); the plugin should not start.
func Args(s Spec) (Plan, error) {
	if len(s.Command) == 0 || !path.IsAbs(s.Command[0]) {
		return Plan{}, errors.New("sandbox: the command must start with an absolute path")
	}
	for _, d := range []string{s.AppDir, s.DataDir} {
		if !path.IsAbs(d) {
			return Plan{}, fmt.Errorf("sandbox: %q is not an absolute folder", d)
		}
	}
	grants, err := s.grants()
	if err != nil {
		return Plan{}, err
	}
	fsys := fsys{root: s.Root}
	b := &builder{fs: fsys, network: s.Network}

	b.add("--unshare-all")
	if s.Network {
		b.add("--share-net")
	}
	b.add("--die-with-parent", "--new-session", "--cap-drop", "ALL", "--hostname", Hostname)

	// The system, read-only.
	for _, d := range systemDirs {
		b.system(d)
	}
	b.add("--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	for _, f := range etcFiles {
		b.system(f)
	}
	if ents, err := fsys.readDir("/etc"); err == nil {
		for _, e := range ents {
			if etcJava(e.Name()) {
				b.system("/etc/" + e.Name())
			}
		}
	}
	if s.Identity != "" {
		b.add("--ro-bind", path.Join(s.Identity, "passwd"), "/etc/passwd")
		b.add("--ro-bind", path.Join(s.Identity, "group"), "/etc/group")
	}

	// What the manifest asks for, outer folders first so an inner one
	// with a different mode lands on top.
	// Links are followed first, so a link cannot reach what a plain path
	// may not.
	home, _ := fsys.resolve(s.Home)
	var protect []string
	for _, q := range s.Protect {
		if real, ok := fsys.resolve(q); ok {
			protect = append(protect, real)
		}
	}
	if s.Home != "" {
		b.home = home
	}
	b.protect = protect
	// Folders the plugin can write to: a link it leaves there must not
	// decide, at its next start, where another granted path leads.
	var writable []string
	if real, ok := fsys.resolve(s.DataDir); ok {
		writable = append(writable, real)
	}
	for _, g := range grants {
		if real, ok := fsys.resolve(g.path); ok && g.write {
			writable = append(writable, real)
		}
	}
	var plan Plan
	type mount struct{ at, real string }
	var granted []mount
	for _, g := range grants {
		real, links, ok := fsys.trace(g.path)
		for _, l := range links {
			for _, w := range writable {
				if within(l[0], w) {
					return Plan{}, fmt.Errorf("sandbox: %s goes through the link %s, in %s, which the plugin can write to, so the plugin could choose where it leads", g.path, l[0], w)
				}
			}
		}
		if !ok {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s does not exist, so the plugin cannot see it", g.path))
			continue
		}
		if s.Home != "" && within(home, real) {
			return Plan{}, fmt.Errorf("sandbox: %s leads to %s, which holds the whole home folder", g.path, real)
		}
		for _, q := range protect {
			if within(real, q) {
				return Plan{}, fmt.Errorf("sandbox: %s leads to %s, inside Footman's own folder %s, which no plugin may be given", g.path, real, q)
			}
		}
		op := "--ro-bind-try"
		if g.write {
			op = "--bind-try"
		}
		b.bind(op, real, g.path)
		granted = append(granted, mount{g.path, real})
		if real != g.path {
			// A program that follows the link finds the same folder.
			b.bind(op, real, real)
			granted = append(granted, mount{real, real})
		}
	}
	// Footman's own folders inside a granted one are hidden behind an
	// empty folder, wherever that folder appears.
	hidden := map[string]bool{}
	for _, q := range protect {
		for _, m := range granted {
			if !within(q, m.real) {
				continue
			}
			at := m.at + strings.TrimPrefix(q, m.real)
			if !hidden[at] {
				hidden[at] = true
				b.add("--tmpfs", at)
			}
		}
	}

	// The plugin's own folders, last, so nothing above hides them.
	b.bind("--ro-bind", s.AppDir, s.AppDir)
	if s.DepsDir != "" {
		if fi, err := fsys.stat(s.DepsDir); err == nil && fi.IsDir() {
			b.bind("--ro-bind", s.DepsDir, s.DepsDir)
			if ents, err := fsys.readDir(s.DepsDir); err == nil {
				for _, e := range ents {
					if e.Type()&fs.ModeSymlink != 0 {
						b.program(path.Join(s.DepsDir, e.Name()))
					}
				}
			}
		}
	}
	if !within(s.Command[0], s.AppDir) && (s.DepsDir == "" || !within(s.Command[0], s.DepsDir)) {
		b.program(s.Command[0])
	}
	b.add("--bind", s.DataDir, s.DataDir)

	b.add("--remount-ro", "/", "--chdir", s.AppDir, "--")
	b.add(s.Command...)
	plan.Args = b.args
	return plan, nil
}

type grant struct {
	path  string
	write bool
}

// grants checks and expands the manifest's paths, outer folders first.
func (s Spec) grants() ([]grant, error) {
	var out []grant
	for _, list := range []struct {
		paths []string
		write bool
	}{{s.Read, false}, {s.Write, true}} {
		for _, p := range list.paths {
			if err := manifest.CheckPath(p); err != nil {
				return nil, fmt.Errorf("sandbox: [permissions.filesystem]: %w", err)
			}
			full := p
			if strings.HasPrefix(p, "~/") {
				if !path.IsAbs(s.Home) {
					return nil, fmt.Errorf("sandbox: %q needs the home folder, which is not known", p)
				}
				full = path.Join(s.Home, p[2:])
			}
			full = path.Clean(full)
			if s.Home != "" && within(s.Home, full) {
				return nil, fmt.Errorf("sandbox: %q holds the whole home folder; a plugin must name the folders it needs", p)
			}
			out = append(out, grant{full, list.write})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return depth(out[i].path) < depth(out[j].path) })
	return slices.CompactFunc(out, func(a, b grant) bool { return a == b }), nil
}

func depth(p string) int { return strings.Count(p, "/") }

// within reports whether p is dir or inside it.
func within(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

// builder collects arguments, binding each source at most once.
type builder struct {
	fs    fsys
	args  []string
	bound []string
	// linked are the places --symlink has made a link.
	linked map[string]bool
	// network: the plugin has the network (Spec.Network).
	network bool
	// home and protect (resolved) are what a program outside the plugin
	// must not bring with it.
	home    string
	protect []string
}

func (b *builder) add(a ...string) { b.args = append(b.args, a...) }

func (b *builder) bind(op, src, dst string) {
	b.add(op, src, dst)
	b.bound = append(b.bound, dst)
}

// covered reports whether p is already visible through a system folder.
func (b *builder) covered(p string) bool {
	for _, d := range b.bound {
		if within(p, d) {
			return true
		}
	}
	return false
}

// system shows a system path read-only. A link is made as the same link,
// and its target is shown too when no system folder already holds it: a
// /etc/resolv.conf that points into /run gets that folder of /run, so a
// change of network is seen; anything else gets just the file.
func (b *builder) system(p string) {
	fi, err := b.fs.lstat(p)
	if err != nil {
		return
	}
	if fi.Mode()&fs.ModeSymlink == 0 {
		b.bind("--ro-bind", p, p)
		return
	}
	target, err := b.fs.readlink(p)
	if err != nil {
		return
	}
	b.symlink(target, p)
	real, ok := b.fs.resolve(p)
	if !ok || b.covered(real) {
		return
	}
	if strings.HasPrefix(real, "/run/") {
		// Only name lookups need a file under /run, and without the network
		// there are none. The folder can hold sockets, such as
		// systemd-resolved's io.systemd.Resolve, which would resolve names,
		// and so carry data out, for a plugin that has no network: such a
		// folder is never shown, only the file.
		if !b.network {
			return
		}
		if dir := path.Dir(real); !b.fs.hasSocket(dir) {
			b.bind("--ro-bind-try", dir, dir)
			return
		}
	}
	b.bind("--ro-bind-try", real, real)
}

// program makes a program outside the plugin's folders visible, read-only:
// the file a link points to and, for a program kept in a bin folder beside
// a lib folder (a Java program such as signal-cli), that lib folder. Its
// whole install folder is not shown, since a program in ~/.local/bin would
// otherwise bring ~/.local with it.
//
// Every link on the way to the file is made as the same link, so the path
// the plugin runs (a link in deps/ to ~/.local/bin/signal-cli, itself a link
// to where signal-cli was unpacked) leads to the file inside too. Only a
// regular file is shown, never a folder, and nothing in Footman's own
// folders or holding the home folder.
func (b *builder) program(p string) {
	real, links, ok := b.fs.trace(p)
	if !ok {
		return
	}
	if fi, err := b.fs.lstat(real); err != nil || !fi.Mode().IsRegular() || b.forbidden(real) {
		return
	}
	for _, l := range links {
		if !b.covered(l[0]) {
			b.symlink(l[1], l[0])
		}
	}
	if b.covered(real) {
		return
	}
	b.bind("--ro-bind-try", real, real)
	// The lib folder of the program's own install folder, not of a shared
	// one such as ~/bin's or ~/.local/bin's.
	if dir := path.Dir(real); path.Base(dir) == "bin" {
		top := path.Dir(dir)
		if b.home != "" && (top == b.home || top == path.Join(b.home, ".local")) {
			return
		}
		lib := path.Join(top, "lib")
		if fi, err := b.fs.lstat(lib); err == nil && fi.IsDir() && !b.covered(lib) && !b.forbidden(lib) {
			b.bind("--ro-bind-try", lib, lib)
		}
	}
}

// symlink makes the link at once only: a bubblewrap older than 0.8 fails on
// a second --symlink to the same place.
func (b *builder) symlink(target, at string) {
	if b.linked[at] {
		return
	}
	if b.linked == nil {
		b.linked = map[string]bool{}
	}
	b.linked[at] = true
	b.add("--symlink", target, at)
}

// forbidden reports whether p (a real path) holds the home folder, or is in
// or holds one of Footman's own folders.
func (b *builder) forbidden(p string) bool {
	if b.home != "" && within(b.home, p) {
		return true
	}
	for _, q := range b.protect {
		if within(p, q) || within(q, p) {
			return true
		}
	}
	return false
}

// fsys reads the host's file system under root.
type fsys struct{ root string }

func (f fsys) host(p string) string {
	if f.root == "" {
		return filepath.FromSlash(p)
	}
	return filepath.Join(f.root, filepath.FromSlash(p))
}

func (f fsys) lstat(p string) (fs.FileInfo, error) { return os.Lstat(f.host(p)) }

func (f fsys) readlink(p string) (string, error) { return os.Readlink(f.host(p)) }

func (f fsys) readDir(p string) ([]fs.DirEntry, error) { return os.ReadDir(f.host(p)) }

// hasSocket reports whether the folder p holds a socket, or cannot be read
// (and so might).
func (f fsys) hasSocket(p string) bool {
	ents, err := f.readDir(p)
	if err != nil {
		return true
	}
	for _, e := range ents {
		if e.Type()&fs.ModeSocket != 0 {
			return true
		}
	}
	return false
}

// stat follows links under root.
func (f fsys) stat(p string) (fs.FileInfo, error) {
	real, ok := f.resolve(p)
	if !ok {
		return nil, fs.ErrNotExist
	}
	return f.lstat(real)
}

// maxLinks is how many links resolve follows, as the kernel does.
const maxLinks = 40

// resolve follows the links in every part of p (an absolute path) the way
// the kernel would, with absolute targets read under root. It returns the
// real path and whether it exists.
func (f fsys) resolve(p string) (string, bool) {
	real, _, ok := f.trace(p)
	return real, ok
}

// trace is resolve that also returns the links it went through, each as its
// real path and its target as written.
func (f fsys) trace(p string) (string, [][2]string, bool) {
	var seen [][2]string
	parts := strings.Split(p, "/")
	cur := "/"
	links := 0
	for len(parts) > 0 {
		name := parts[0]
		parts = parts[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = path.Dir(cur)
			continue
		}
		next := path.Join(cur, name)
		fi, err := f.lstat(next)
		if err != nil {
			return path.Join(append([]string{next}, parts...)...), seen, false
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		if links++; links > maxLinks {
			return p, seen, false
		}
		target, err := f.readlink(next)
		if err != nil {
			return next, seen, false
		}
		seen = append(seen, [2]string{next, target})
		if path.IsAbs(target) {
			cur = "/"
		}
		parts = append(strings.Split(target, "/"), parts...)
	}
	return cur, seen, true
}
