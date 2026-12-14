package install

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

// Fake npm, uv and node, so the npx and uvx path runs with no package
// manager and no network. The "server" they install is the test binary
// (testplugin), started through a small script.

const fakeNPM = `#!/bin/sh
echo "$@" >> "LOG"
echo "HOME=$HOME" >> "LOG"
prefix=""; prev=""; spec=""
for a in "$@"; do
  if [ "$prev" = "--prefix" ]; then prefix="$a"; fi
  prev="$a"; spec="$a"
done
case "$spec" in
  @*/*@*) name="${spec%@*}"; ver="${spec##*@}" ;;
  @*) name="$spec"; ver="1.2.3" ;;
  *@*) name="${spec%@*}"; ver="${spec##*@}" ;;
  *) name="$spec"; ver="1.2.3" ;;
esac
dir="$prefix/node_modules/$name"
mkdir -p "$dir"
printf '{"name":"%s","version":"%s","bin":{"notes":"cli.js"}}' "$name" "$ver" > "$dir/package.json"
printf '#!/bin/sh\nexec "EXE" --testplugin "$@"\n' > "$dir/cli.js"
echo '{"lockfileVersion":3}' > "$prefix/package-lock.json"
mkdir -p "$prefix/.cache/_cacache"
`

const fakeUV = `#!/bin/sh
echo "$@" >> "LOG"
case "$1 $2" in
"tool install")
  for a in "$@"; do spec="$a"; done
  name="${spec%%==*}"; ver="0.6.2"
  case "$spec" in *==*) ver="${spec##*==}" ;; esac
  mkdir -p "$UV_TOOL_DIR/$name/bin" "$UV_TOOL_BIN_DIR" "$UV_CACHE_DIR"
  printf '#!/bin/sh\nexec "EXE" --testplugin "$@"\n' > "$UV_TOOL_DIR/$name/bin/$name"
  chmod 700 "$UV_TOOL_DIR/$name/bin/$name"
  ln -s "$UV_TOOL_DIR/$name/bin/$name" "$UV_TOOL_BIN_DIR/$name"
  echo "$ver" > "$UV_TOOL_DIR/$name/version"
  ;;
"tool list")
  for d in "$UV_TOOL_DIR"/*/; do
    name=$(basename "$d")
    echo "$name v$(cat "$d/version") ($d)"
    echo "- $name ($UV_TOOL_BIN_DIR/$name)"
  done
  ;;
esac
`

const fakeNode = "#!/bin/sh\nexec /bin/sh \"$@\"\n"

type mcpWorld struct {
	*remoteWorld
	bin  string // the fake programs
	log  string // what npm or uv was asked to do
	home string // the owner's home folder
	docs string // a folder in it
}

func newMCPWorld(t *testing.T, programs ...string) *mcpWorld {
	t.Helper()
	w := &mcpWorld{remoteWorld: newRemoteWorld(t), bin: t.TempDir(), home: t.TempDir()}
	w.log = filepath.Join(t.TempDir(), "log")
	w.docs = filepath.Join(w.home, "Documents")
	if err := os.MkdirAll(w.docs, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", w.home)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{"npm": fakeNPM, "uv": fakeUV, "node": fakeNode}
	for _, name := range programs {
		body := strings.NewReplacer("LOG", w.log, "EXE", exe).Replace(scripts[name])
		if err := os.WriteFile(filepath.Join(w.bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.ins.SearchPath = w.bin + string(os.PathListSeparator) + os.Getenv("PATH")
	return w
}

func (w *mcpWorld) logText() string {
	b, _ := os.ReadFile(w.log)
	return string(b)
}

func (w *mcpWorld) manifest(id string) *manifest.Manifest {
	w.t.Helper()
	man, _, err := manifest.Load(host.AppDir(w.state(), id))
	if err != nil {
		w.t.Fatal(err)
	}
	return man
}

func levels(man *manifest.Manifest) map[string]plugins.Permission {
	out := map[string]plugins.Permission{}
	for _, t := range man.Tools {
		out[t.Name] = t.Permission
	}
	return out
}

func TestInstallMCPServerFromNPX(t *testing.T) {
	w := newMCPWorld(t, "npm", "node")
	res, err := w.install("mcp:npx:@kate/notes-server", "", Options{Yes: true, Args: []string{"~/Documents"}, Read: []string{"~/Documents"}})
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if res.ID != "mcp-notes" || !res.Enabled {
		t.Errorf("result = %+v", res)
	}
	out := w.out.String()
	mustContain(t, out,
		"mcp-notes: the MCP server @kate/notes-server (the newest version, which is then kept) from npm",
		"downloads it with npm, without running any install scripts, into the plugin's own folder",
		"without the sandbox", "It has no internet and sees its own folder, reads ~/Documents.",
		"Installed @kate/notes-server 1.2.3.",
		"echo: changes things on this computer (it says it only reads)",
		"crash: can delete or overwrite things (it says it can delete or overwrite)",
		"It is the MCP server @kate/notes-server 1.2.3 from npm",
		"These say they only read, and you did not take their word for it: echo.",
		"Only the tools listed below reach Footman",
		"is installed and switched on")
	if strings.Contains(out, "Go on?") || strings.Contains(out, "Do you believe") {
		t.Errorf("--yes still asked:\n%s", out)
	}

	man := w.manifest("mcp-notes")
	deps := host.DepsDir(w.state(), "mcp-notes")
	if man.Run.Command[0] != "node" || !strings.HasPrefix(man.Run.Command[1], deps+string(filepath.Separator)+"npm-") ||
		man.Run.Command[2] != w.docs || len(man.Run.Command) != 3 {
		t.Errorf("command = %q", man.Run.Command)
	}
	if !man.Permissions.ListedToolsOnly || len(man.Permissions.Network) != 0 || !slices.Equal(man.Permissions.Filesystem.Read, []string{"~/Documents"}) {
		t.Errorf("permissions = %+v", man.Permissions)
	}
	lv := levels(man)
	if lv["echo"] != plugins.Act || lv["crash"] != plugins.Destructive || lv["sleep"] != plugins.Act || len(lv) != len(testplugin.Tools) {
		t.Errorf("levels = %v", lv)
	}

	rec, err := LoadRecord(w.state(), "mcp-notes")
	if err != nil {
		t.Fatal(err)
	}
	m := rec.MCP
	if rec.Source != KindMCP || rec.SourceDir != "npx:@kate/notes-server@1.2.3" || m == nil ||
		m.Package != "@kate/notes-server" || m.Version != "1.2.3" || m.LockSHA256 == "" || len(m.TrustedReadOnly) != 0 {
		t.Errorf("record = %+v, mcp = %+v", rec, m)
	}
	// npm ran with no install scripts, its own HOME and cache, inside the
	// plugin's folder; both are gone afterwards.
	log := w.logText()
	mustContain(t, log, "--ignore-scripts", "--prefix "+filepath.Join(deps, m.Dir), "HOME="+filepath.Join(deps, m.Dir, ".home"))
	for _, gone := range []string{".home", ".cache"} {
		if _, err := os.Stat(filepath.Join(deps, m.Dir, gone)); err == nil {
			t.Errorf("%s was left in the install", gone)
		}
	}
	if target, err := os.Readlink(filepath.Join(deps, "node")); err != nil || target != filepath.Join(w.bin, "node") {
		t.Errorf("deps/node = %q, %v", target, err)
	}

	// The daemon loads it as an approved plugin, at the levels chosen.
	h, err := host.New(host.Config{Installed: []string{"mcp-notes"}, StateDir: w.state(), CoreVersion: "0.1.0", Verify: Verifier(w.state())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]plugins.Permission{}
	for _, tl := range h.Tools() {
		got[tl.Spec().Name] = tl.Spec().Permission
	}
	if got["mcp-notes__echo"] != plugins.Act || got["mcp-notes__crash"] != plugins.Destructive {
		t.Errorf("tools = %v", got)
	}
	res2, err := h.Tools()[slices.IndexFunc(h.Tools(), func(tl plugins.Tool) bool { return tl.Spec().Name == "mcp-notes__echo" })].Run(context.Background(), json.RawMessage(`{"text":"hello Noah"}`))
	if err != nil || !strings.Contains(res2.Text, "hello Noah") {
		t.Errorf("echo = %+v, %v", res2, err)
	}

	// Removing it removes what npm installed.
	if err := w.ins.Remove(context.Background(), "mcp-notes", RemoveOptions{DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(deps); err == nil {
		t.Error("the server's packages were left behind")
	}
}

func TestInstallMCPServerAsksAndTrustsReadOnlyOnlyWhenTold(t *testing.T) {
	w := newMCPWorld(t, "npm", "node")
	// No internet; see ~/Documents; do not change it; go on; believe the
	// read-only claim; install.
	_, err := w.install("mcp:npx:@kate/notes-server@2.0.0", "n\ny\nn\ny\ny\ny\n", Options{Args: []string{w.docs}})
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	mustContain(t, w.out.String(),
		"Does it need the internet?",
		"It is given the folder ~/Documents. Let it see the files in it? [Y/n]",
		"Let it also change and delete files in ~/Documents? [y/N]",
		"Go on? [y/N]",
		"1 of them say they only read: echo. Do you believe that",
		"You believe these only read, as they say: echo.",
		"Do you want to install @kate/notes-server? [y/N]")
	man := w.manifest("mcp-notes")
	if lv := levels(man); lv["echo"] != plugins.Read || lv["crash"] != plugins.Destructive {
		t.Errorf("levels = %v", lv)
	}
	if !slices.Equal(man.Permissions.Filesystem.Read, []string{"~/Documents"}) || len(man.Permissions.Filesystem.Write) != 0 {
		t.Errorf("filesystem = %+v", man.Permissions.Filesystem)
	}
	rec, err := LoadRecord(w.state(), "mcp-notes")
	if err != nil || rec.MCP.Version != "2.0.0" || !slices.Equal(rec.MCP.TrustedReadOnly, []string{"echo"}) {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	if !strings.Contains(strings.Join(rec.Approval.Summary, "\n"), "You believe these only read, as they say: echo.") {
		t.Errorf("the approval does not keep the owner's choice: %q", rec.Approval.Summary)
	}

	// An update to another version replaces the old install.
	old := rec.MCP.Dir
	if _, err := w.install("mcp:npx:@kate/notes-server@2.1.0", "", Options{Yes: true, Args: []string{w.docs}, Read: []string{w.docs}}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	rec, err = LoadRecord(w.state(), "mcp-notes")
	if err != nil || rec.MCP.Version != "2.1.0" || rec.MCP.Dir == old {
		t.Fatalf("record = %+v, %v", rec.MCP, err)
	}
	if _, err := os.Stat(filepath.Join(host.DepsDir(w.state(), "mcp-notes"), old)); err == nil {
		t.Error("the earlier version was left behind")
	}
	if lv := levels(w.manifest("mcp-notes")); lv["echo"] != plugins.Act {
		t.Errorf("--yes kept an earlier trust: %v", lv)
	}
}

func TestInstallMCPServerDeclined(t *testing.T) {
	for _, c := range []struct{ name, input string }{
		{"before downloading", "n\nn\nn\n"},
		{"at the approval", "n\nn\ny\nn\nn\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newMCPWorld(t, "npm", "node")
			_, err := w.install("mcp:npx:@kate/notes-server", c.input, Options{Args: []string{w.docs}})
			if !errors.Is(err, ErrDeclined) {
				t.Fatalf("err = %v\n%s", err, w.out)
			}
			if got := w.leftovers(); len(got) != 0 {
				t.Errorf("a declined install left %v", got)
			}
			if c.name == "before downloading" && w.logText() != "" {
				t.Errorf("npm ran before the owner said yes: %s", w.logText())
			}
		})
	}
}

func TestInstallMCPServerWithNoTerminal(t *testing.T) {
	w := newMCPWorld(t, "npm", "node")
	_, err := w.install("mcp:npx:@kate/notes-server", "", Options{})
	if err == nil || !strings.Contains(err.Error(), "add --yes, with --network, --read and --write") {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallMCPServerFromUVX(t *testing.T) {
	w := newMCPWorld(t, "uv")
	res, err := w.install("mcp:uvx:mcp-server-notes==0.7.1", "", Options{Yes: true, Network: []string{"any"}, TrustReadOnly: true})
	if err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	if res.ID != "mcp-notes" {
		t.Errorf("result = %+v", res)
	}
	mustContain(t, w.out.String(), "from PyPI", "downloads it with uv, taking only prebuilt packages", "It has the internet")
	man := w.manifest("mcp-notes")
	deps := host.DepsDir(w.state(), "mcp-notes")
	if c := man.Run.Command; len(c) != 1 || !strings.HasPrefix(c[0], deps+string(filepath.Separator)+"uv-") || filepath.Base(c[0]) != "mcp-server-notes" {
		t.Errorf("command = %q", c)
	}
	if !slices.Equal(man.Permissions.Network, []string{"any"}) {
		t.Errorf("network = %q", man.Permissions.Network)
	}
	if lv := levels(man); lv["echo"] != plugins.Read {
		t.Errorf("--trust-read-only did not make echo a read: %v", lv)
	}
	mustContain(t, w.logText(), "tool install --no-build mcp-server-notes==0.7.1", "tool list --show-paths")
	rec, err := LoadRecord(w.state(), "mcp-notes")
	if err != nil || rec.SourceDir != "uvx:mcp-server-notes==0.7.1" || rec.MCP.Version != "0.7.1" {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	if _, err := os.Stat(filepath.Join(deps, rec.MCP.Dir, ".cache")); err == nil {
		t.Error("uv's cache was left in the install")
	}
}

func TestInstallMCPServerSaysWhatIsMissing(t *testing.T) {
	w := newMCPWorld(t)
	w.ins.SearchPath = w.bin
	if _, err := w.install("mcp:npx:@kate/notes-server", "", Options{Yes: true}); err == nil || !strings.Contains(err.Error(), "needs Node.js") {
		t.Errorf("npx: err = %v", err)
	}
	if _, err := w.install("mcp:uvx:mcp-server-notes", "", Options{Yes: true}); err == nil || !strings.Contains(err.Error(), "needs uv") {
		t.Errorf("uvx: err = %v", err)
	}
	if got := w.leftovers(); len(got) != 0 {
		t.Errorf("a failed install left %v", got)
	}
}

func TestInstallMCPServerKeepsItsNameApart(t *testing.T) {
	w := newMCPWorld(t, "npm", "node", "uv")
	if _, err := w.install("mcp:npx:@kate/notes-server", "", Options{Yes: true}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	// Another package that makes the same name is not an update of it.
	_, err := w.install("mcp:npx:@noah/notes", "", Options{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "--id") {
		t.Fatalf("err = %v", err)
	}
	if _, err := w.install("mcp:npx:@noah/notes", "", Options{Yes: true, ID: "noah-notes"}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	// Nor is a plugin from elsewhere.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "footman.toml"), []byte(remoteManifest("mcp-notes", "9.0.0")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.install(dir, "y\n", Options{}); err == nil || !strings.Contains(err.Error(), "remove that one first") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseMCP(t *testing.T) {
	home := "/home/kate"
	cases := []struct {
		arg  string
		args []string
		want mcpSpec
		err  string
	}{
		{arg: "mcp:npx:@modelcontextprotocol/server-filesystem", args: []string{"~/Documents", "/srv"},
			want: mcpSpec{Runner: "npx", Package: "@modelcontextprotocol/server-filesystem", Args: []string{"/home/kate/Documents", "/srv"}}},
		{arg: "mcp:npx:@scope/name@1.2.3-beta.1", want: mcpSpec{Runner: "npx", Package: "@scope/name", Version: "1.2.3-beta.1"}},
		{arg: "mcp:npx:plain@2.0.0", want: mcpSpec{Runner: "npx", Package: "plain", Version: "2.0.0"}},
		{arg: "mcp:uvx:mcp-server-time", want: mcpSpec{Runner: "uvx", Package: "mcp-server-time"}},
		{arg: "mcp:uvx:mcp-server-time==0.6.2", want: mcpSpec{Runner: "uvx", Package: "mcp-server-time", Version: "0.6.2"}},
		{arg: "mcp:uvx:mcp_server.time@1.0rc1", want: mcpSpec{Runner: "uvx", Package: "mcp_server.time", Version: "1.0rc1"}},
		{arg: "mcp:npx:@scope/name@latest", err: "not an exact version"},
		{arg: "mcp:npx:@scope/name@^1.2.0", err: "not an exact version"},
		{arg: "mcp:uvx:pkg>=1.0", err: "not a Python package name"},
		{arg: "mcp:uvx:pkg==~1.0", err: "not an exact version"},
		{arg: "mcp:npx:Bad Name", err: "not an npm package name"},
		{arg: "mcp:npx:../evil", err: "not an npm package name"},
		{arg: "mcp:docker:thing", err: "mcp:npx:<npm package>"},
		{arg: "mcp:npx:ok", args: []string{"a\x1b[2Jb"}, err: "control character"},
	}
	for _, c := range cases {
		got, err := parseMCP(c.arg, c.args, home)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("parseMCP(%q) err = %v, want %q", c.arg, err, c.err)
			}
			continue
		}
		if err != nil || got.Runner != c.want.Runner || got.Package != c.want.Package || got.Version != c.want.Version || !slices.Equal(got.Args, c.want.Args) {
			t.Errorf("parseMCP(%q) = %+v, %v; want %+v", c.arg, got, err, c.want)
		}
	}
}

func TestMCPID(t *testing.T) {
	for pkg, want := range map[string]string{
		"@modelcontextprotocol/server-filesystem": "mcp-filesystem",
		"mcp-server-time":                         "mcp-time",
		"mcp_server_fetch":                        "mcp-fetch",
		"@kate/notes-mcp":                         "mcp-notes",
		"Weather.Server":                          "mcp-weather",
		"mcp":                                     "mcp-server",
		"@x/" + strings.Repeat("long-", 12):       "mcp-long-long-long-long-long-lon",
	} {
		if got := mcpID(pkg); got != want {
			t.Errorf("mcpID(%q) = %q, want %q", pkg, got, want)
		}
	}
}

func TestNPMBin(t *testing.T) {
	for _, c := range []struct{ pkg, raw, want, err string }{
		{"@kate/notes", `"dist/index.js"`, "dist/index.js", ""},
		{"@kate/notes", `{"anything":"cli.js"}`, "cli.js", ""},
		{"@kate/notes", `{"notes":"a.js","other":"b.js"}`, "a.js", ""},
		{"@kate/notes", `{"x":"a.js","y":"b.js"}`, "", "several programs (x, y)"},
		{"@kate/notes", ``, "", "no program"},
	} {
		got, err := npmBin(c.pkg, json.RawMessage(c.raw))
		if got != c.want || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("npmBin(%s) = %q, %v", c.raw, got, err)
		}
	}
}

func TestParseUVList(t *testing.T) {
	dir := "/data/plugins/mcp-time/deps/uv-1"
	out := "other-tool v1.0.0 (/elsewhere)\n- other (/elsewhere/bin/other)\n" +
		"mcp-server-time v0.6.2 (" + dir + "/tools/mcp-server-time)\n- mcp-server-time (" + dir + "/bin/mcp-server-time)\n- helper (" + dir + "/bin/helper)\n"
	v, prog, err := parseUVList(out, "mcp_server_time", dir)
	if err != nil || v != "0.6.2" || prog != dir+"/bin/mcp-server-time" {
		t.Errorf("parseUVList = %q, %q, %v", v, prog, err)
	}
	if _, _, err := parseUVList("x v1 (/a)\n- x (/elsewhere/x)\n", "x", dir); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("a program outside: err = %v", err)
	}
	if _, _, err := parseUVList("", "x", dir); err == nil {
		t.Error("nothing installed: no error")
	}
}

func TestFolderGrant(t *testing.T) {
	home := "/home/kate"
	for p, want := range map[string]string{
		"/home/kate/Documents": "~/Documents",
		"~/Music/":             "~/Music",
		"/srv/media":           "/srv/media",
	} {
		if got, err := folderGrant(p, home); err != nil || got != want {
			t.Errorf("folderGrant(%q) = %q, %v; want %q", p, got, err, want)
		}
	}
	for _, p := range []string{"/home/kate", "/home", "/", "/proc/self"} {
		if got, err := folderGrant(p, home); err == nil {
			t.Errorf("folderGrant(%q) = %q, want an error", p, got)
		}
	}
}

func TestChooseLevelsBelievesOnlyActReadClaims(t *testing.T) {
	listed := []host.ListedTool{
		{Name: "look", Annotations: json.RawMessage(`{"readOnlyHint":true}`)},
		{Name: "fetch", Annotations: json.RawMessage(`{"readOnlyHint":true,"openWorldHint":true}`)},
		{Name: "wipe", Annotations: json.RawMessage(`{"readOnlyHint":true,"destructiveHint":true}`)},
		{Name: "look", Annotations: json.RawMessage(`{"readOnlyHint":true}`)},
		{Name: "plain"},
	}
	for _, c := range []struct {
		name  string
		input string
		o     Options
		look  plugins.Permission
	}{
		{"flag", "", Options{TrustReadOnly: true}, plugins.Read},
		{"asked yes", "y\n", Options{}, plugins.Read},
		{"asked no", "n\n", Options{}, plugins.Act},
		{"yes alone", "", Options{Yes: true}, plugins.Act},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			ins := &Installer{In: bufio.NewReader(strings.NewReader(c.input)), Out: &out}
			tools, trusted, _, err := ins.chooseLevels(listed, c.o)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]plugins.Permission{}
			for _, tl := range tools {
				if _, dup := got[tl.Name]; dup {
					t.Errorf("%s is in the manifest twice", tl.Name)
				}
				got[tl.Name] = tl.Permission
			}
			want := map[string]plugins.Permission{"look": c.look, "fetch": plugins.Outward, "wipe": plugins.Destructive, "plain": plugins.Act}
			if !maps.Equal(got, want) {
				t.Errorf("levels = %v, want %v", got, want)
			}
			if c.look == plugins.Read && !slices.Equal(trusted, []string{"look"}) {
				t.Errorf("trusted = %v", trusted)
			}
			if c.input != "" && !strings.Contains(out.String(), "1 of them say they only read: look.") {
				t.Errorf("the question names more than the Act tools:\n%s", out.String())
			}
		})
	}
}

func TestInstallMCPServerUpdateNeedsTheSameRunner(t *testing.T) {
	w := newMCPWorld(t, "npm", "node", "uv")
	if _, err := w.install("mcp:npx:mcp-server-notes", "", Options{Yes: true}); err != nil {
		t.Fatalf("%v\n%s", err, w.out)
	}
	// The same name on PyPI is another server, by someone else.
	_, err := w.install("mcp:uvx:mcp-server-notes", "", Options{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "--id") {
		t.Fatalf("err = %v", err)
	}
	rec, err := LoadRecord(w.state(), "mcp-notes")
	if err != nil || rec.MCP.Runner != runnerNPX {
		t.Fatalf("record = %+v, %v", rec, err)
	}
}

func TestPrintableEscapesTerminalControls(t *testing.T) {
	got := printable("ok\x1b]0;owned\x07\tline\nnext\u202e")
	if want := `ok\u001b]0;owned\u0007` + "\tline\nnext\\u202e"; got != want {
		t.Errorf("printable = %q, want %q", got, want)
	}
}
