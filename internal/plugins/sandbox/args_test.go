package sandbox

import (
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The fake computer the arguments are made for. Paths are as the host sees
// them; the files live under a temporary root.
const (
	home    = "/home/owner"
	fmData  = home + "/.local/share/footman"
	fmConf  = home + "/.config/footman"
	fmCache = home + "/.cache/footman"
)

func stateOf(id string) (app, data, deps string) {
	root := fmData + "/plugins/" + id
	return root + "/app", root + "/data", root + "/deps"
}

// fakeRoot builds a merged-/usr system with a systemd-resolved resolv.conf,
// a Java runtime reached through /etc/alternatives, an owner's home with
// Claude Code's folder and a signal-cli installed by hand, and Footman's own
// folders with one plugin of each first-party id.
func fakeRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string) {
		dir(path.Dir(p))
		if err := os.WriteFile(filepath.Join(root, p), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		dir(path.Dir(p))
		if err := os.Symlink(target, filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	dir("/usr/bin")
	dir("/usr/lib64")
	file("/usr/lib/jvm/java-17/bin/java")
	file("/usr/share/zoneinfo/UTC")
	link("usr/bin", "/bin")
	link("usr/bin", "/sbin")
	link("usr/lib", "/lib")
	link("usr/lib64", "/lib64")
	file("/run/systemd/resolve/stub-resolv.conf")
	link("../run/systemd/resolve/stub-resolv.conf", "/etc/resolv.conf")
	file("/etc/hosts")
	file("/etc/nsswitch.conf")
	file("/etc/ssl/certs/ca-certificates.crt")
	file("/etc/ld.so.cache")
	link("/usr/share/zoneinfo/UTC", "/etc/localtime")
	link("/usr/lib/jvm/java-17/bin/java", "/etc/alternatives/java")
	dir("/etc/java-17-openjdk")
	file("/etc/shadow")
	file("/etc/machine-id")
	file("/etc/javascript-not-java")

	dir(home + "/.claude/sessions")
	dir(home + "/.claude/projects")
	file(home + "/.claude/.credentials.json")
	file(home + "/.ssh/id_ed25519")
	file(home + "/opt/signal-cli/bin/signal-cli")
	dir(home + "/opt/signal-cli/lib")
	link("../../opt/signal-cli/bin/signal-cli", home+"/.local/bin/signal-cli")
	file(fmConf + "/config.toml")
	dir(fmCache)
	for _, id := range []string{"email", "signal", "claude-sessions", "fx"} {
		app, data, deps := stateOf(id)
		file(app + "/bin/plugin")
		dir(data)
		dir(deps)
	}
	_, _, deps := stateOf("signal")
	link(home+"/.local/bin/signal-cli", deps+"/signal-cli")
	return root
}

// specFor is the spec the host makes for a manifest on the fake computer.
func specFor(t *testing.T, root string, man *manifest.Manifest) Spec {
	t.Helper()
	app, data, deps := stateOf(man.Plugin.ID)
	return Spec{
		Command: []string{app + "/bin/plugin"}, AppDir: app, DataDir: data, DepsDir: deps,
		Home: home, Read: man.Permissions.Filesystem.Read, Write: man.Permissions.Filesystem.Write,
		Network: len(man.Permissions.Network) > 0, Protect: []string{fmData, fmConf, fmCache},
		Identity: fmData + "/sandbox", Root: root,
	}
}

// common is what every plugin gets, before what its manifest asks for.
func common(network bool) []string {
	a := []string{"--unshare-all"}
	if network {
		a = append(a, "--share-net")
	}
	a = append(a,
		"--die-with-parent", "--new-session", "--cap-drop", "ALL", "--hostname", "footman-plugin",
		"--ro-bind", "/usr", "/usr",
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/bin", "/sbin",
		"--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--symlink", "../run/systemd/resolve/stub-resolv.conf", "/etc/resolv.conf",
	)
	if network {
		// Without the network nothing under /run is shown.
		a = append(a, "--ro-bind-try", "/run/systemd/resolve", "/run/systemd/resolve")
	}
	return append(a,
		"--ro-bind", "/etc/hosts", "/etc/hosts",
		"--ro-bind", "/etc/nsswitch.conf", "/etc/nsswitch.conf",
		"--ro-bind", "/etc/ssl", "/etc/ssl",
		"--ro-bind", "/etc/ld.so.cache", "/etc/ld.so.cache",
		"--symlink", "/usr/share/zoneinfo/UTC", "/etc/localtime",
		"--ro-bind", "/etc/alternatives", "/etc/alternatives",
		"--ro-bind", "/etc/java-17-openjdk", "/etc/java-17-openjdk",
		"--ro-bind", fmData+"/sandbox/passwd", "/etc/passwd",
		"--ro-bind", fmData+"/sandbox/group", "/etc/group",
	)
}

// own is the plugin's own folders and the command, last.
func own(id string, programs ...string) []string {
	app, data, deps := stateOf(id)
	a := []string{"--ro-bind", app, app, "--ro-bind", deps, deps}
	a = append(a, programs...)
	return append(a, "--bind", data, data, "--remount-ro", "/", "--chdir", app, "--", app+"/bin/plugin")
}

func cat(parts ...[]string) []string { return slices.Concat(parts...) }

func TestArgsFirstPartyManifests(t *testing.T) {
	root := fakeRoot(t)
	cases := []struct {
		id   string
		want []string
	}{
		// Any host: the network is shared. No folders.
		{"email", cat(common(true), own("email"))},
		// signal-cli's hosts: the network is shared. The signal-cli the
		// owner installed by hand is linked from deps: the link it was found
		// through, its file and the lib folder beside its bin folder are
		// shown, not ~/.local or ~/opt.
		{"signal", cat(common(true), own("signal",
			"--symlink", "../../opt/signal-cli/bin/signal-cli", home+"/.local/bin/signal-cli",
			"--ro-bind-try", home+"/opt/signal-cli/bin/signal-cli", home+"/opt/signal-cli/bin/signal-cli",
			"--ro-bind-try", home+"/opt/signal-cli/lib", home+"/opt/signal-cli/lib",
		))},
		// No network; two of Claude Code's folders, read-only, and not its
		// login beside them.
		{"claude-sessions", cat(common(false),
			[]string{
				"--ro-bind-try", home + "/.claude/sessions", home + "/.claude/sessions",
				"--ro-bind-try", home + "/.claude/projects", home + "/.claude/projects",
			},
			own("claude-sessions"))},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			man, _, err := manifest.Load(filepath.Join("..", "..", "..", "plugins", c.id))
			if err != nil {
				t.Fatal(err)
			}
			plan, err := Args(specFor(t, root, man))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.Args, c.want) {
				t.Errorf("args differ:\n got %q\nwant %q", plan.Args, c.want)
			}
			if len(plan.Notes) > 0 {
				t.Errorf("notes = %q", plan.Notes)
			}
			joined := strings.Join(plan.Args, " ")
			for _, never := range []string{".credentials.json", home + "/.claude " + home, "/etc/shadow", "/etc/machine-id", "javascript", "/.ssh", fmConf, "--bind " + home + " "} {
				if strings.Contains(joined, never) {
					t.Errorf("%s is in the sandbox: %s", never, joined)
				}
			}
		})
	}
}

// bindsOf is the manifest-dependent part: what lies between the common
// arguments and the plugin's own folders.
func bindsOf(t *testing.T, args []string, network bool, id string) []string {
	t.Helper()
	pre := common(network)
	app, _, _ := stateOf(id)
	if !slices.Equal(args[:len(pre)], pre) {
		t.Fatalf("common part differs: %q", args)
	}
	end := slices.Index(args, app)
	if end < 0 || args[end-1] != "--ro-bind" {
		t.Fatalf("no app folder in %q", args)
	}
	return args[len(pre) : end-1]
}

func TestArgsGrants(t *testing.T) {
	root := fakeRoot(t)
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk(home + "/notes/inbox")
	mk(home + "/media")
	mk("/srv/shared")
	if err := os.Symlink("media", filepath.Join(root, home, "pictures")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", filepath.Join(root, home, "everything")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".local/share/footman", filepath.Join(root, home, "fm")); err != nil {
		t.Fatal(err)
	}
	// A link the plugin could have left in a folder it may write to.
	if err := os.Symlink("../../.ssh", filepath.Join(root, home, "notes", "inbox", "keys")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		read, write []string
		want        []string // the grants' arguments; nil with wantErr
		notes       int
		wantErr     string
	}{
		{name: "tilde and absolute, outer first, write on top",
			read: []string{"~/notes", "/srv/shared"}, write: []string{"~/notes/inbox"},
			want: []string{
				"--ro-bind-try", "/srv/shared", "/srv/shared",
				"--ro-bind-try", home + "/notes", home + "/notes",
				"--bind-try", home + "/notes/inbox", home + "/notes/inbox",
			}},
		{name: "trailing slash and duplicates",
			read: []string{"~/notes/", "~/notes"},
			want: []string{"--ro-bind-try", home + "/notes", home + "/notes"}},
		{name: "a link is shown at its own path and at its target",
			read: []string{"~/pictures"},
			want: []string{
				"--ro-bind-try", home + "/media", home + "/pictures",
				"--ro-bind-try", home + "/media", home + "/media",
			}},
		{name: "a missing path is left out with a note",
			read: []string{"~/nowhere"}, write: []string{"/srv/missing"}, notes: 2,
			want: []string{}},
		{name: "a folder holding Footman's own is hidden behind an empty one",
			read: []string{"~/.local"},
			want: []string{
				"--ro-bind-try", home + "/.local", home + "/.local",
				"--tmpfs", fmData,
			}},
		{name: "traversal", read: []string{"~/notes/../.ssh"}, wantErr: `".." part`},
		{name: "relative", read: []string{"notes"}, wantErr: "not absolute"},
		{name: "another user's home", read: []string{"~kate/notes"}, wantErr: `only "~/"`},
		{name: "the whole home", write: []string{"~"}, wantErr: "whole home folder"},
		{name: "a folder above home", read: []string{"/home"}, wantErr: "whole home folder"},
		{name: "the root", read: []string{"/"}, wantErr: "whole computer"},
		{name: "proc", read: []string{"/proc/1"}, wantErr: "sets up /proc"},
		{name: "a link to the root", read: []string{"~/everything"}, wantErr: "whole home folder"},
		{name: "inside Footman's folder", read: []string{"~/.local/share/footman/plugins/email/data"}, wantErr: "Footman's own folder"},
		{name: "a link into Footman's folder", write: []string{"~/fm"}, wantErr: "Footman's own folder"},
		{name: "config folder", read: []string{fmConf}, wantErr: "Footman's own folder"},
		{name: "a link in a folder the plugin may write to", read: []string{"~/notes/inbox/keys"}, write: []string{"~/notes/inbox"}, wantErr: "which the plugin can write to"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			man := &manifest.Manifest{}
			man.Plugin.ID = "fx"
			man.Permissions.Filesystem = manifest.Filesystem{Read: c.read, Write: c.write}
			plan, err := Args(specFor(t, root, man))
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := bindsOf(t, plan.Args, false, "fx"); !slices.Equal(got, c.want) {
				t.Errorf("grants:\n got %q\nwant %q", got, c.want)
			}
			if len(plan.Notes) != c.notes {
				t.Errorf("notes = %q, want %d", plan.Notes, c.notes)
			}
		})
	}
}

func TestArgsProgramOutsideThePlugin(t *testing.T) {
	root := fakeRoot(t)
	man := &manifest.Manifest{}
	man.Plugin.ID = "fx"
	s := specFor(t, root, man)
	// A package runner found on PATH: only its file (and a lib beside a
	// bin folder) is shown.
	s.Command = []string{home + "/.local/bin/signal-cli", "--flag"}
	plan, err := Args(s)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Args, " ")
	if !strings.Contains(joined, "--ro-bind-try "+home+"/opt/signal-cli/bin/signal-cli "+home+"/opt/signal-cli/bin/signal-cli --ro-bind-try "+home+"/opt/signal-cli/lib") {
		t.Errorf("program not shown: %s", joined)
	}
	if !strings.HasSuffix(joined, "-- "+home+"/.local/bin/signal-cli --flag") {
		t.Errorf("command: %s", joined)
	}
	// A program found through /bin, a link made already, does not make
	// it again.
	s.Command = []string{"/bin/tool"}
	if err := os.WriteFile(filepath.Join(root, "usr", "bin", "tool"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err = Args(s)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(plan.Args, " "), "--symlink usr/bin /bin "); n != 1 {
		t.Errorf("/bin made %d times: %q", n, plan.Args)
	}
	// A system program needs nothing more.
	s.Command = []string{"/usr/lib/jvm/java-17/bin/java"}
	plan, err = Args(s)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(plan.Args, " "), "/usr/lib/jvm"); n != 1 {
		t.Errorf("a system program was bound again: %q", plan.Args)
	}
	s.Command = []string{"bin/plugin"}
	if _, err := Args(s); err == nil {
		t.Error("a relative command was accepted")
	}
}

// A folder under /run that holds a socket (systemd-resolved's varlink
// sockets, which resolve names for anyone who connects) is never shown: with
// the network only the resolv.conf file is, and without it nothing.
func TestArgsRunFolderWithSocket(t *testing.T) {
	root := fakeRoot(t)
	sock := filepath.Join(root, "run", "systemd", "resolve", "io.systemd.Resolve")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot make a socket here: %v", err)
	}
	defer func() { _ = l.Close() }()
	man := &manifest.Manifest{}
	man.Plugin.ID = "fx"
	for _, network := range []bool{true, false} {
		s := specFor(t, root, man)
		s.Network = network
		plan, err := Args(s)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan.Args, " ")
		if strings.Contains(joined, "/run/systemd/resolve /run/systemd/resolve") {
			t.Errorf("network %v: the folder with the socket is shown: %s", network, joined)
		}
		file := "--ro-bind-try /run/systemd/resolve/stub-resolv.conf /run/systemd/resolve/stub-resolv.conf"
		if strings.Contains(joined, file) != network {
			t.Errorf("network %v: resolv.conf shown = %v: %s", network, !network, joined)
		}
	}
}

// A program outside the plugin brings only a file: a link to a folder, to
// the home folder or into Footman's own folders shows nothing.
func TestArgsProgramNeverAFolder(t *testing.T) {
	root := fakeRoot(t)
	link := func(target, p string) {
		if err := os.Symlink(target, filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, path.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, _, deps := stateOf("fx")
	link(home, deps+"/home")
	link(home+"/.ssh", deps+"/ssh")
	link(fmData+"/plugins/email/app/bin/plugin", deps+"/other")
	file(home + "/bin/tool")
	file(home + "/lib/x")
	man := &manifest.Manifest{}
	man.Plugin.ID = "fx"
	s := specFor(t, root, man)
	s.Command = []string{home + "/bin/tool"}
	plan, err := Args(s)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Args, " ")
	for _, never := range []string{"--ro-bind-try " + home + " ", home + "/.ssh", fmData + "/plugins/email", "--ro-bind-try " + home + "/lib"} {
		if strings.Contains(joined, never) {
			t.Errorf("%s is shown: %s", never, joined)
		}
	}
	if !strings.Contains(joined, "--ro-bind-try "+home+"/bin/tool "+home+"/bin/tool") {
		t.Errorf("the program is not shown: %s", joined)
	}
}

func TestResolveFollowsLinksUnderRoot(t *testing.T) {
	root := fakeRoot(t)
	f := fsys{root: root}
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"/etc/resolv.conf", "/run/systemd/resolve/stub-resolv.conf", true},
		{"/lib/jvm/java-17/bin/java", "/usr/lib/jvm/java-17/bin/java", true},
		{"/etc/alternatives/java", "/usr/lib/jvm/java-17/bin/java", true},
		{home + "/.local/bin/signal-cli", home + "/opt/signal-cli/bin/signal-cli", true},
		{"/lib/missing/file", "/usr/lib/missing/file", false},
		{"/", "/", true},
	}
	for _, c := range cases {
		got, ok := f.resolve(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("resolve(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	// A loop ends.
	if err := os.Symlink("loop", filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.resolve("/loop/x"); ok {
		t.Error("a link loop resolved")
	}
}
