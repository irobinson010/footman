package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// An existing MCP server, published for npx (npm) or uvx (PyPI), installed
// as a plugin (ADR-0084). Footman does once, at install, what npx and uvx do
// at every start: it installs the exact package into the plugin's own deps
// folder, with npm or uv, in the sandbox with the network and nothing else
// of the owner's. At run time the server is started from there, with no
// package runner, no cache and no network unless the owner gave it the
// network. Its manifest is made here: the tools come from the server's own
// tools/list, each at a level that does not take the server's word.

const (
	runnerNPX = "npx"
	runnerUVX = "uvx"
)

// mcpSpec is an existing MCP server named on the command line:
// mcp:npx:<package>[@version] or mcp:uvx:<package>[==version].
type mcpSpec struct {
	Runner  string
	Package string
	// Version is an exact version, or empty for the newest (which is then
	// pinned).
	Version string
	// Args are the server's own arguments, a leading ~/ made the owner's
	// home folder (the server's HOME is its data folder).
	Args []string
}

var (
	npmNameRe      = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	npmVersionRe   = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	pypiNameRe     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
	pypiVersionRe  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*([abc]|rc|\.post|\.dev)?[0-9]*$`)
	toolNameOK     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
	pypiSeparators = regexp.MustCompile(`[-_.]+`)
)

// registryName is where a runner's packages come from, for the owner.
func registryName(runner string) string {
	if runner == runnerUVX {
		return "PyPI"
	}
	return "npm"
}

// parseMCP reads an mcp: argument and the server's arguments.
func parseMCP(arg string, args []string, home string) (mcpSpec, error) {
	rest := arg[len("mcp:"):]
	runner, pkg, _ := strings.Cut(rest, ":")
	spec := mcpSpec{Runner: strings.ToLower(runner)}
	switch spec.Runner {
	case runnerNPX:
		if j := strings.LastIndex(pkg, "@"); j > 0 {
			pkg, spec.Version = pkg[:j], pkg[j+1:]
		}
		if !npmNameRe.MatchString(pkg) || len(pkg) > 214 {
			return mcpSpec{}, fmt.Errorf("%q is not an npm package name", pkg)
		}
		if spec.Version != "" && !npmVersionRe.MatchString(spec.Version) {
			return mcpSpec{}, fmt.Errorf("%q is not an exact version: give one such as 1.2.3, or none for the newest (Footman then pins it)", spec.Version)
		}
	case runnerUVX:
		if p, v, ok := strings.Cut(pkg, "=="); ok {
			pkg, spec.Version = p, v
		} else if p, v, ok := strings.Cut(pkg, "@"); ok {
			pkg, spec.Version = p, v
		}
		if !pypiNameRe.MatchString(pkg) || len(pkg) > 128 {
			return mcpSpec{}, fmt.Errorf("%q is not a Python package name", pkg)
		}
		if spec.Version != "" && !pypiVersionRe.MatchString(spec.Version) {
			return mcpSpec{}, fmt.Errorf("%q is not an exact version: give one such as 1.2.3, or none for the newest (Footman then pins it)", spec.Version)
		}
	default:
		return mcpSpec{}, errors.New("an MCP server is named mcp:npx:<npm package> or mcp:uvx:<Python package>, such as mcp:npx:@modelcontextprotocol/server-filesystem")
	}
	spec.Package = pkg
	for _, a := range args {
		if strings.IndexFunc(a, unicode.IsControl) >= 0 {
			return mcpSpec{}, fmt.Errorf("the argument %q has a control character", a)
		}
		if strings.HasPrefix(a, "~/") && home != "" {
			a = filepath.Join(home, a[2:])
		}
		spec.Args = append(spec.Args, a)
	}
	return spec, nil
}

// origin is the spec as the record keeps it, at the installed version.
func (s mcpSpec) origin(version string) string {
	if s.Runner == runnerUVX {
		return s.Runner + ":" + s.Package + "==" + version
	}
	return s.Runner + ":" + s.Package + "@" + version
}

// mcpID makes a plugin id from a package name: "mcp-" and the name without
// the usual "mcp-server-" or "-mcp" around it, so
// @modelcontextprotocol/server-filesystem is mcp-filesystem and
// mcp-server-time is mcp-time. The prefix keeps it apart from the plugins
// that come with Footman.
func mcpID(pkg string) string {
	name := strings.ToLower(pkg[strings.LastIndex(pkg, "/")+1:])
	name = strings.NewReplacer("_", "-", ".", "-", "~", "-").Replace(name)
	for _, p := range []string{"mcp-server-", "server-", "mcp-"} {
		name = strings.TrimPrefix(name, p)
	}
	for _, sfx := range []string{"-mcp-server", "-server", "-mcp"} {
		name = strings.TrimSuffix(name, sfx)
	}
	var b strings.Builder
	for _, r := range name {
		if r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	name = strings.Trim(b.String(), "-")
	if name == "mcp" || name == "server" {
		name = ""
	}
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	id := "mcp-" + name
	if len(id) > 32 {
		id = strings.TrimRight(id[:32], "-")
	}
	if name == "" || !idPattern.MatchString(id) {
		return "mcp-server"
	}
	return id
}

// folderGrant turns a folder into a [permissions.filesystem] entry: "~/..."
// inside the owner's home folder, else the absolute path. It must be one the
// sandbox can grant (manifest.CheckPath).
func folderGrant(p, home string) (string, error) {
	if strings.HasPrefix(p, "~/") && home != "" {
		p = filepath.Join(home, p[2:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	g := filepath.ToSlash(abs)
	if home != "" {
		if rel, err := filepath.Rel(abs, home); err == nil && !strings.HasPrefix(rel, "..") {
			return "", errors.New("it holds your whole home folder; name the folders inside it that the server needs")
		}
		if rel, err := filepath.Rel(home, abs); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			g = "~/" + filepath.ToSlash(rel)
		}
	}
	if err := manifest.CheckPath(g); err != nil {
		return "", err
	}
	return g, nil
}

// folderArgs are the server's arguments that name an existing folder:
// "/path" or "--flag=/path".
func folderArgs(args []string) []string {
	var out []string
	for _, a := range args {
		if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "-") {
			a = v
		}
		if !filepath.IsAbs(a) {
			continue
		}
		if st, err := os.Stat(a); err == nil && st.IsDir() && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// mcpNetwork is the internet access the owner gives the server.
func (i *Installer) mcpNetwork(o Options) ([]string, error) {
	if o.Network != nil {
		for _, h := range o.Network {
			if strings.TrimSpace(h) == "" || strings.ContainsAny(h, " \t/") {
				return nil, fmt.Errorf("%q is not a host, host:port or \"any\"", h)
			}
		}
		return o.Network, nil
	}
	if o.Yes {
		return []string{}, nil
	}
	yes, err := i.ask("Does it need the internet? A server that looks things up online does; one that works on your files does not.", false)
	if err != nil {
		return nil, err
	}
	if yes {
		return []string{"any"}, nil
	}
	return []string{}, nil
}

// mcpFolders are the folders the owner gives the server: the ones given
// with --read and --write, and, when asked, the folders among its
// arguments.
func (i *Installer) mcpFolders(spec mcpSpec, o Options, home string) (read, write []string, err error) {
	for _, list := range []struct {
		in  []string
		out *[]string
	}{{o.Read, &read}, {o.Write, &write}} {
		for _, p := range list.in {
			g, err := folderGrant(p, home)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", p, err)
			}
			if !slices.Contains(*list.out, g) {
				*list.out = append(*list.out, g)
			}
		}
	}
	if o.Yes {
		return read, write, nil
	}
	for _, p := range folderArgs(spec.Args) {
		g, err := folderGrant(p, home)
		if err != nil {
			i.printf("It is given %s, which no plugin can be given (%v), so it will not see it.\n", p, err)
			continue
		}
		if slices.Contains(read, g) || slices.Contains(write, g) {
			continue
		}
		see, err := i.ask(fmt.Sprintf("It is given the folder %s. Let it see the files in it?", g), true)
		if err != nil {
			return nil, nil, err
		}
		if !see {
			continue
		}
		change, err := i.ask(fmt.Sprintf("Let it also change and delete files in %s?", g), false)
		if err != nil {
			return nil, nil, err
		}
		if change {
			write = append(write, g)
		} else {
			read = append(read, g)
		}
	}
	return read, write, nil
}

// pkgInstall is a package installed into a plugin's deps folder.
type pkgInstall struct {
	// Dir is the folder inside deps/ it went into.
	Dir     string
	Version string
	// Command starts the server, without its arguments.
	Command    []string
	LockSHA256 string
}

// stepEnv is the environment of npm or uv at install: its own HOME inside
// the new folder (so the owner's ~/.npmrc, uv.toml and caches are not
// read), the PATH, and what reaching the network through a proxy needs.
func (i *Installer) stepEnv(home string) []string {
	env := []string{"HOME=" + home, "PATH=" + i.searchPath()}
	for _, k := range []string{"LANG", "LC_ALL", "TZ", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
		"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// stepManifest is what the install step of id is sandboxed as: the network
// and nothing but its own new folder.
func stepManifest(id string) *manifest.Manifest {
	return &manifest.Manifest{
		Plugin:      manifest.Plugin{ID: id, Name: id, Version: "0"},
		Permissions: manifest.Permissions{Network: []string{"any"}, Sandbox: "auto"},
	}
}

// stepWhere says, for the owner, where the install step runs.
func (i *Installer) stepWhere(ctx context.Context, id string) (string, error) {
	d, err := i.Sandbox.Decide(ctx, stepManifest(id))
	if err != nil {
		return "", fmt.Errorf("the package cannot be installed: %w", err)
	}
	if d.Sandboxed {
		return "in the sandbox, where it sees nothing of yours but that folder", nil
	}
	return "without the sandbox (" + d.Why + "), so with your rights", nil
}

// runStep runs npm or uv for an install: in the sandbox when it works, with
// the network, and with only dir (the new folder in deps/) writable.
func (i *Installer) runStep(ctx context.Context, id string, argv, env []string, dir string) error {
	man := stepManifest(id)
	d, err := i.Sandbox.Decide(ctx, man)
	if err != nil {
		return err
	}
	if d.Sandboxed {
		if argv, err = i.Sandbox.Command(ctx, sandbox.Target{Manifest: man, Command: argv, AppDir: dir, DataDir: dir}); err != nil {
			return err
		}
		env = append(env, sandbox.EnvVar+"=bwrap")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // npm or uv, installing the package the owner named
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		tail := strings.TrimSpace(out.String())
		if len(tail) > 1500 {
			tail = "..." + tail[len(tail)-1500:]
		}
		tail = printable(tail)
		return fmt.Errorf("%s failed: %w\n%s", filepath.Base(argv[0]), err, tail)
	}
	return nil
}

// installPackage installs the server's package into a new folder of deps.
func (i *Installer) installPackage(ctx context.Context, id string, spec mcpSpec, deps string) (*pkgInstall, error) {
	if err := ensurePrivateDir(deps); err != nil {
		return nil, err
	}
	if spec.Runner == runnerUVX {
		return i.installUV(ctx, id, spec, deps)
	}
	return i.installNPM(ctx, id, spec, deps)
}

// absProgram finds name on the search PATH as an absolute path.
func (i *Installer) absProgram(name string) string {
	p := findProgram(name, "", i.searchPath())
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func (i *Installer) installNPM(ctx context.Context, id string, spec mcpSpec, deps string) (*pkgInstall, error) {
	node, npm := i.absProgram("node"), i.absProgram("npm")
	if node == "" || npm == "" {
		return nil, errors.New("this server needs Node.js (node and npm), which was not found. Install Node.js (your distribution's nodejs and npm packages, or nodejs.org), then run this again")
	}
	dir, err := os.MkdirTemp(deps, "npm-")
	if err != nil {
		return nil, err
	}
	home := filepath.Join(dir, ".home")
	cache := filepath.Join(dir, ".cache")
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, err
	}
	want := spec.Package
	if spec.Version != "" {
		want += "@" + spec.Version
	}
	// npm is a script for node; run node with it, so the sandbox shows
	// node's own install folder (where npm lives) and nothing more.
	argv := []string{npm}
	if real, err := filepath.EvalSymlinks(npm); err == nil && strings.HasSuffix(real, ".js") {
		argv = []string{node, real}
	}
	argv = append(argv, "install", "--prefix", dir, "--cache", cache,
		"--ignore-scripts", "--no-audit", "--no-fund", "--no-update-notifier",
		"--omit=dev", "--save-exact", "--loglevel=error", want)
	env := append(i.stepEnv(home), "npm_config_update_notifier=false")
	if err := i.runStep(ctx, id, argv, env, dir); err != nil {
		return &pkgInstall{Dir: dir}, err
	}
	_ = os.RemoveAll(cache)
	_ = os.RemoveAll(home)

	pkgDir := filepath.Join(dir, "node_modules", filepath.FromSlash(spec.Package))
	b, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return &pkgInstall{Dir: dir}, fmt.Errorf("npm did not install %s: %w", spec.Package, err)
	}
	var pj struct {
		Name    string          `json:"name"`
		Version string          `json:"version"`
		Bin     json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(b, &pj); err != nil {
		return &pkgInstall{Dir: dir}, fmt.Errorf("%s's package.json: %w", spec.Package, err)
	}
	if pj.Name != spec.Package || !npmVersionRe.MatchString(pj.Version) || (spec.Version != "" && pj.Version != spec.Version) {
		return &pkgInstall{Dir: dir}, fmt.Errorf("npm installed %s %s, not the %s asked for", pj.Name, pj.Version, want)
	}
	bin, err := npmBin(spec.Package, pj.Bin)
	if err != nil {
		return &pkgInstall{Dir: dir}, err
	}
	rel, err := entryPath(bin)
	if err != nil || rel == "" {
		return &pkgInstall{Dir: dir}, fmt.Errorf("%s names its program %q, which is outside the package", spec.Package, bin)
	}
	prog := filepath.Join(pkgDir, filepath.FromSlash(rel))
	if st, err := os.Stat(prog); err != nil || !st.Mode().IsRegular() {
		return &pkgInstall{Dir: dir}, fmt.Errorf("%s's program %s is missing", spec.Package, bin)
	}
	inst := &pkgInstall{Dir: dir, Version: pj.Version, Command: []string{"node", prog}}
	if sum, err := hashFile(filepath.Join(dir, "package-lock.json")); err == nil {
		inst.LockSHA256 = sum
	}
	// node is found through deps/ like any program a plugin needs
	// (ADR-0056), so the server runs whatever PATH the daemon has, and the
	// sandbox shows node's file.
	if err := linkProgram(deps, "node", node); err != nil {
		return inst, err
	}
	return inst, nil
}

// npmBin picks the program of a package.json "bin": the only one, or the
// one named like the package.
func npmBin(pkg string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", fmt.Errorf("%s has no program to run (no \"bin\" in its package.json), so it is not a server npx can start", pkg)
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return one, nil
	}
	var many map[string]string
	if err := json.Unmarshal(raw, &many); err != nil || len(many) == 0 {
		return "", fmt.Errorf("%s's package.json has a \"bin\" Footman cannot read", pkg)
	}
	if len(many) == 1 {
		for _, v := range many {
			return v, nil
		}
	}
	short := pkg[strings.LastIndex(pkg, "/")+1:]
	if v, ok := many[short]; ok {
		return v, nil
	}
	var names []string
	for k := range many {
		names = append(names, k)
	}
	slices.Sort(names)
	return "", fmt.Errorf("%s has several programs (%s), and Footman cannot tell which one is the server", pkg, strings.Join(names, ", "))
}

func (i *Installer) installUV(ctx context.Context, id string, spec mcpSpec, deps string) (*pkgInstall, error) {
	uv := i.absProgram("uv")
	if uv == "" {
		return nil, errors.New("this server needs uv, which was not found. Install uv (see https://docs.astral.sh/uv/), then run this again")
	}
	dir, err := os.MkdirTemp(deps, "uv-")
	if err != nil {
		return nil, err
	}
	home := filepath.Join(dir, ".home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, err
	}
	env := append(i.stepEnv(home),
		"UV_TOOL_DIR="+filepath.Join(dir, "tools"),
		"UV_TOOL_BIN_DIR="+filepath.Join(dir, "bin"),
		"UV_CACHE_DIR="+filepath.Join(dir, ".cache"),
		"UV_PYTHON_INSTALL_DIR="+filepath.Join(dir, "python"),
		"UV_NO_CONFIG=1",
		"UV_NO_PROGRESS=1",
	)
	want := spec.Package
	if spec.Version != "" {
		want += "==" + spec.Version
	}
	// --no-build takes only built wheels: building a source package runs
	// its build scripts, which nobody approved.
	if err := i.runStep(ctx, id, []string{uv, "tool", "install", "--no-build", want}, env, dir); err != nil {
		return &pkgInstall{Dir: dir}, err
	}
	_ = os.RemoveAll(filepath.Join(dir, ".cache"))
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, uv, "tool", "list", "--show-paths") //nolint:gosec // uv listing what it just installed
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return &pkgInstall{Dir: dir}, fmt.Errorf("uv tool list: %w", err)
	}
	_ = os.RemoveAll(home)
	version, prog, err := parseUVList(out.String(), spec.Package, dir)
	if err != nil {
		return &pkgInstall{Dir: dir}, err
	}
	if spec.Version != "" && version != spec.Version {
		return &pkgInstall{Dir: dir}, fmt.Errorf("uv installed %s %s, not the %s asked for", spec.Package, version, want)
	}
	return &pkgInstall{Dir: dir, Version: version, Command: []string{prog}}, nil
}

// pypiNormal is a Python package name in its normal form (PEP 503).
func pypiNormal(s string) string {
	return pypiSeparators.ReplaceAllString(strings.ToLower(s), "-")
}

// parseUVList reads `uv tool list --show-paths`:
//
//	mcp-server-time v0.6.2 (/.../tools/mcp-server-time)
//	- mcp-server-time (/.../bin/mcp-server-time)
//
// and returns the package's version and the program to run, which must be
// inside dir.
func parseUVList(out, pkg, dir string) (version, prog string, err error) {
	want := pypiNormal(pkg)
	found := false
	entries := map[string]string{}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "- ") && found:
			f := strings.Fields(strings.TrimPrefix(line, "- "))
			if len(f) >= 2 && strings.HasPrefix(f[1], "(") {
				p := strings.TrimSuffix(strings.TrimPrefix(strings.Join(f[1:], " "), "("), ")")
				entries[f[0]] = p
				names = append(names, f[0])
			}
		case strings.HasPrefix(line, "- "), line == "":
		default:
			f := strings.Fields(line)
			found = len(f) >= 2 && pypiNormal(f[0]) == want
			if found {
				version = strings.TrimPrefix(f[1], "v")
			}
		}
	}
	if version == "" {
		return "", "", fmt.Errorf("uv did not install %s", pkg)
	}
	switch {
	case entries[pkg] != "":
		prog = entries[pkg]
	case entries[want] != "":
		prog = entries[want]
	case len(entries) == 1:
		prog = entries[names[0]]
	case len(entries) == 0:
		return "", "", fmt.Errorf("%s has no program to run, so it is not a server uvx can start", pkg)
	default:
		slices.Sort(names)
		return "", "", fmt.Errorf("%s has several programs (%s), and Footman cannot tell which one is the server", pkg, strings.Join(names, ", "))
	}
	if rel, err := filepath.Rel(dir, prog); err != nil || !filepath.IsAbs(prog) || strings.HasPrefix(rel, "..") {
		return "", "", fmt.Errorf("uv put %s's program outside the plugin's folder (%s)", pkg, prog)
	}
	return version, prog, nil
}

// mcpManifest is the footman.toml Footman makes for an existing MCP server.
type mcpManifest struct {
	ID          string
	Spec        mcpSpec
	Inst        *pkgInstall
	Network     []string
	Read, Write []string
	Tools       []manifest.Tool
}

func tomlString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSpace(b.String())
}

func tomlList(l []string) string {
	q := make([]string, len(l))
	for k, s := range l {
		q[k] = tomlString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// text writes the manifest. JSON's string escapes are all valid in TOML.
func (m mcpManifest) text() []byte {
	var b strings.Builder
	w := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format, args...) }
	w("# Made by `footman plugin install mcp:%s:%s` for an existing MCP server\n", m.Spec.Runner, m.Spec.Package)
	w("# (ADR-0084). Footman checks it against your approval, so do not edit it:\n")
	w("# install the server again to change what it may do.\n\n")
	w("[plugin]\n")
	w("id = %s\n", tomlString(m.ID))
	w("name = %s\n", tomlString(m.Spec.Package))
	w("version = %s\n", tomlString(m.Inst.Version))
	w("description = %s\n\n", tomlString(fmt.Sprintf("The MCP server %s %s, from %s", m.Spec.Package, m.Inst.Version, registryName(m.Spec.Runner))))
	w("[run]\n")
	w("command = %s\n\n", tomlList(append(slices.Clone(m.Inst.Command), m.Spec.Args...)))
	w("[permissions]\n")
	w("network = %s\n", tomlList(m.Network))
	w("filesystem = { read = %s, write = %s }\n", tomlList(m.Read), tomlList(m.Write))
	w("listed_tools_only = true\n")
	for _, t := range m.Tools {
		w("\n[[tools]]\nname = %s\npermission = %s\n", tomlString(t.Name), tomlString(t.Permission.String()))
	}
	return []byte(b.String())
}

// chooseLevels gives each tool the server listed its level. A tool starts at
// Act; destructiveHint makes it Destructive and openWorldHint Outward. A
// server's claim that a tool only reads (readOnlyHint) is believed only when
// the owner says so; otherwise the tool stays where it was.
func (i *Installer) chooseLevels(listed []host.ListedTool, o Options) (tools []manifest.Tool, trusted, doubted []string, err error) {
	type cand struct {
		tool   manifest.Tool
		claims bool
		why    string
	}
	var cands []cand
	seen := map[string]bool{}
	for _, t := range listed {
		if !toolNameOK.MatchString(t.Name) {
			i.printf("Leaving out the tool %q: Footman takes tool names of 1 to 48 letters, digits, - and _.\n", t.Name)
			continue
		}
		if seen[t.Name] {
			i.printf("Leaving out the tool %q listed a second time.\n", t.Name)
			continue
		}
		seen[t.Name] = true
		h := t.Hints()
		c := cand{tool: manifest.Tool{Name: t.Name, Permission: plugins.Act}, why: "it says nothing that would make it safer or riskier"}
		switch {
		case h.Destructive:
			c.tool.Permission, c.why = plugins.Destructive, "it says it can delete or overwrite"
		case h.OpenWorld:
			c.tool.Permission, c.why = plugins.Outward, "it says it reaches outside this computer"
		case h.ReadOnly:
			c.why = "it says it only reads"
		}
		// Only a tool that would otherwise run at Act can be believed into
		// Read: one that says it reaches outside this computer stays
		// Outward even if it also says it only reads, since what it sends
		// out (a query, an address) is how data leaves (ADR-0058).
		c.claims = h.ReadOnly && c.tool.Permission == plugins.Act
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return nil, nil, nil, errors.New("the server lists no tools Footman can use")
	}
	i.printf("\nIt has %d tool(s). Footman does not take a server's word that a tool is safe, so each starts here:\n", len(cands))
	var claims []string
	for _, c := range cands {
		i.printf("  %s: %s (%s)\n", c.tool.Name, levelWords[c.tool.Permission], c.why)
		if c.claims {
			claims = append(claims, c.tool.Name)
		}
	}
	believe := false
	switch {
	case len(claims) == 0:
	case o.TrustReadOnly:
		believe = true
	case !o.Yes:
		i.printf("\n")
		believe, err = i.ask(fmt.Sprintf("%d of them say they only read: %s. Do you believe that, so they run without asking? "+
			"If you are not sure, say no: they then follow your policy for actions, like the rest.", len(claims), strings.Join(claims, ", ")), false)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	for _, c := range cands {
		if c.claims && believe {
			c.tool.Permission = plugins.Read
			trusted = append(trusted, c.tool.Name)
		} else if c.claims {
			doubted = append(doubted, c.tool.Name)
		}
		tools = append(tools, c.tool)
	}
	return tools, trusted, doubted, nil
}

// probeMCP starts the server once, as it will run (in the sandbox, with the
// permissions the owner chose, from a manifest that lists no tools yet),
// and returns the tools it lists.
func (i *Installer) probeMCP(ctx context.Context, id string, manText []byte) ([]host.ListedTool, error) {
	root := filepath.Join(i.stateDir(), id)
	probe, err := os.MkdirTemp(root, ".probe-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(probe) }()
	if err := os.Mkdir(filepath.Join(probe, id), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(probe, id, manifest.FileName), manText, 0o600); err != nil {
		return nil, err
	}
	// The server's stderr arrives on the host's own goroutines, and it is
	// the package's text: it is shown with its control characters escaped.
	var logMu sync.Mutex
	var logs []string
	h, err := host.New(host.Config{
		DevDir: probe, Enabled: []string{id}, StateDir: i.stateDir(), CoreVersion: i.CoreVersion, Sandbox: i.Sandbox,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			if len(logs) < 8 {
				logs = append(logs, printable(fmt.Sprintf(format, args...)))
			}
		},
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = h.Close() }()
	lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := h.Load(lctx); err != nil {
		logMu.Lock()
		said := strings.Join(logs, "; ")
		logMu.Unlock()
		if said != "" {
			return nil, fmt.Errorf("%w (%s)", err, said)
		}
		return nil, err
	}
	// The cache it wrote is for the manifest with no tools; the install
	// writes its own.
	_ = os.Remove(filepath.Join(root, "tools.json"))
	listed, ok := h.Listed(id)
	if !ok {
		return nil, errors.New("the server did not load")
	}
	return listed, nil
}

// installMCP is `footman plugin install mcp:npx:<package> -- <args>` (and
// mcp:uvx:...): it asks what the server may reach, installs the package
// into the plugin's own folder, starts it once to list its tools, makes its
// manifest, and installs that like any plugin, with the owner's approval.
func (i *Installer) installMCP(ctx context.Context, arg string, o Options) (*Result, error) {
	home, _ := os.UserHomeDir()
	spec, err := parseMCP(arg, o.Args, home)
	if err != nil {
		return nil, err
	}
	id := o.ID
	if id == "" {
		id = mcpID(spec.Package)
	}
	if !idPattern.MatchString(id) || len(id) > 32 {
		return nil, fmt.Errorf("%q is not a plugin name: lowercase letters, digits and hyphens, starting with a letter (at most 32)", id)
	}
	prev, err := LoadRecord(i.stateDir(), id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := checkUpdate(prev, KindMCP); err != nil {
		return nil, err
	}
	// The same package name on npm and on PyPI is two different servers,
	// by different people: an update must come from the same runner too.
	if prev != nil && (prev.MCP == nil || prev.MCP.Runner != spec.Runner || prev.MCP.Package != spec.Package) {
		was := "another MCP server"
		if prev.MCP != nil {
			was = "the MCP server " + prev.MCP.Runner + ":" + prev.MCP.Package
		}
		return nil, fmt.Errorf("%s is already installed for %s; give this one another name with --id, or remove that one first (footman plugin remove %s)", id, was, id)
	}

	version := spec.Version
	if version == "" {
		version = "the newest version, which is then kept"
	}
	i.printf("\n%s: the MCP server %s (%s) from %s, for %s.\n", id, spec.Package, version, registryName(spec.Runner), spec.Runner)
	if len(spec.Args) > 0 {
		i.printf("It is started with: %s\n", strings.Join(spec.Args, " "))
	}
	i.printf("\n")
	network, err := i.mcpNetwork(o)
	if err != nil {
		return nil, noTerminal(err)
	}
	read, write, err := i.mcpFolders(spec, o, home)
	if err != nil {
		return nil, noTerminal(err)
	}
	where, err := i.stepWhere(ctx, id)
	if err != nil {
		return nil, err
	}
	tool := "npm, without running any install scripts"
	if spec.Runner == runnerUVX {
		tool = "uv, taking only prebuilt packages (nothing is built)"
	}
	i.printf("\nBefore you decide on its tools, Footman:\n")
	i.printf("  1. downloads it with %s, into the plugin's own folder. This step has the internet and runs %s.\n", tool, where)
	i.printf("  2. starts it once, as it will run, to ask which tools it has. %s\n", reachWords(network, read, write))
	if !o.Yes {
		yes, err := i.ask("Go on?", false)
		if err != nil {
			return nil, noTerminal(err)
		}
		if !yes {
			i.printf("Nothing was installed.\n")
			return nil, ErrDeclined
		}
	}

	root := filepath.Join(i.stateDir(), id)
	deps := host.DepsDir(i.stateDir(), id)
	data := host.DataDir(i.stateDir(), id)
	_, statErr := os.Stat(data)
	dataExisted := statErr == nil
	if err := ensurePrivateDir(root); err != nil {
		return nil, err
	}
	fresh := prev == nil
	var inst *pkgInstall
	ok := false
	defer func() {
		if ok {
			return
		}
		if inst != nil && inst.Dir != "" {
			_ = os.RemoveAll(inst.Dir)
		}
		if fresh {
			_ = os.RemoveAll(deps)
			_ = os.Remove(filepath.Join(root, "tools.json"))
			if !dataExisted {
				_ = os.RemoveAll(data)
			}
			_ = os.Remove(root) // only when empty
		}
	}()

	i.printf("\nInstalling %s...\n", spec.Package)
	inst, err = i.installPackage(ctx, id, spec, deps)
	if err != nil {
		return nil, err
	}
	i.printf("Installed %s %s.\n", spec.Package, inst.Version)
	gen := mcpManifest{ID: id, Spec: spec, Inst: inst, Network: network, Read: read, Write: write}
	i.printf("Starting it once to see its tools...\n")
	listed, err := i.probeMCP(ctx, id, gen.text())
	if err != nil {
		return nil, fmt.Errorf("the server did not start: %w", err)
	}
	var trusted, doubted []string
	gen.Tools, trusted, doubted, err = i.chooseLevels(listed, o)
	if err != nil {
		return nil, noTerminal(err)
	}

	work, err := i.fetchDir()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(work, manifest.FileName), gen.text(), 0o600); err != nil {
		_ = os.RemoveAll(work)
		return nil, err
	}
	rec := &MCPRecord{
		Runner: spec.Runner, Package: spec.Package, Version: inst.Version, Dir: filepath.Base(inst.Dir),
		Args: spec.Args, LockSHA256: inst.LockSHA256, TrustedReadOnly: trusted,
	}
	how := "Node.js"
	if spec.Runner == runnerUVX {
		how = "its own Python environment"
	}
	lines := []string{fmt.Sprintf("  - It is the MCP server %s %s from %s, kept in the plugin's own folder and started from there with %s: nothing is downloaded when it starts.",
		spec.Package, inst.Version, registryName(spec.Runner), how)}
	if len(spec.Args) > 0 {
		lines = append(lines, "  - It is started with: "+strings.Join(spec.Args, " "))
	}
	if len(trusted) > 0 {
		lines = append(lines, "  - You believe these only read, as they say: "+strings.Join(trusted, ", ")+".")
	}
	if len(doubted) > 0 {
		lines = append(lines, "  - These say they only read, and you did not take their word for it: "+strings.Join(doubted, ", ")+".")
	}
	src := Source{
		Dir: work, Kind: KindMCP, Origin: spec.origin(inst.Version), fetched: true, lines: lines, mcp: rec,
		cleanup: func() { _ = os.RemoveAll(work) },
	}
	defer src.Close()
	res, err := i.installSource(ctx, src, o)
	if r, rerr := LoadRecord(i.stateDir(), id); rerr == nil && r.MCP != nil && r.MCP.Dir == rec.Dir {
		ok = true // installed, even if a later step failed
		removeOtherInstalls(deps, rec.Dir)
	}
	return res, err
}

// removeOtherInstalls removes the folders an earlier install of the server
// left in deps/, keeping keep.
func removeOtherInstalls(deps, keep string) {
	ents, err := os.ReadDir(deps)
	if err != nil {
		return
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() && n != keep && (strings.HasPrefix(n, "npm-") || strings.HasPrefix(n, "uv-")) {
			_ = os.RemoveAll(filepath.Join(deps, n))
		}
	}
}

// printable escapes what a downloaded package printed so it cannot move the
// cursor, recolour or retitle the owner's terminal: every control or
// formatting character but a newline or a tab is shown as \u escape.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			_, _ = fmt.Fprintf(&b, "\\u%04x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// noTerminal says how to answer without a terminal.
func noTerminal(err error) error {
	if errors.Is(err, ErrNoInput) {
		return errors.New("there is no terminal to ask in, so nothing was installed (add --yes, with --network, --read and --write, to answer without being asked)")
	}
	return err
}

// reachWords says what the server can reach, for the owner.
func reachWords(network, read, write []string) string {
	var parts []string
	switch {
	case len(network) == 0:
		parts = append(parts, "It has no internet")
	case hasAny(network):
		parts = append(parts, "It has the internet")
	default:
		parts = append(parts, "It has the internet (you named "+strings.Join(network, ", ")+")")
	}
	switch {
	case len(read) == 0 && len(write) == 0:
		parts = append(parts, "sees only its own folder.")
	default:
		w := "sees its own folder"
		if len(read) > 0 {
			w += ", reads " + strings.Join(read, ", ")
		}
		if len(write) > 0 {
			w += ", reads and changes " + strings.Join(write, ", ")
		}
		parts = append(parts, w+".")
	}
	return strings.Join(parts, " and ")
}
