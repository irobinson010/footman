package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// prober is a Prober whose bwrap is found or not, and whose test sandbox
// fails with stderr when it is not empty. knobs are /proc/sys files.
func prober(t *testing.T, found bool, stderr string, knobs map[string]string) Prober {
	t.Helper()
	root := t.TempDir()
	for k, v := range knobs {
		p := filepath.Join(root, "proc", "sys", k)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Prober{
		GOOS: "linux", Root: root,
		LookPath: func(string) (string, error) {
			if !found {
				return "", errors.New("not found")
			}
			return "/usr/bin/bwrap", nil
		},
		Run: func(_ context.Context, argv []string) (string, error) {
			if argv[1] == "--version" {
				return "bubblewrap 0.9.0\n", nil
			}
			if stderr != "" {
				return stderr, errors.New("exit status 1")
			}
			return "", nil
		},
	}
}

func TestProbe(t *testing.T) {
	cases := []struct {
		name              string
		p                 Prober
		ok                bool
		problem, fix, ver string
	}{
		{name: "works", p: prober(t, true, "", nil), ok: true, ver: "0.9.0"},
		{name: "not installed", p: prober(t, false, "", nil), problem: "not installed", fix: "sudo apt install bubblewrap"},
		{name: "Ubuntu AppArmor", p: prober(t, true, "bwrap: setting up uid map: Permission denied\n", map[string]string{"kernel/apparmor_restrict_unprivileged_userns": "1"}),
			problem: "(bubblewrap said: bwrap: setting up uid map: Permission denied)", fix: "profile footman-bwrap /usr/bin/bwrap flags=(unconfined)"},
		{name: "Debian switch", p: prober(t, true, "bwrap: No permissions to create new namespace\n", map[string]string{"kernel/unprivileged_userns_clone": "0"}),
			problem: "unprivileged_userns_clone is 0", fix: "kernel.unprivileged_userns_clone=1"},
		{name: "no namespaces", p: prober(t, true, "bwrap: No permissions to create new namespace\n", map[string]string{"user/max_user_namespaces": "0"}),
			problem: "max_user_namespaces is 0", fix: "user.max_user_namespaces=15000"},
		{name: "other failure", p: prober(t, true, "bwrap: Can't mount proc on /newroot/proc: Operation not permitted\nmore\n", map[string]string{"kernel/apparmor_restrict_unprivileged_userns": "0"}),
			problem: "could not make a sandbox: bwrap: Can't mount proc on /newroot/proc: Operation not permitted"},
		{name: "not Linux", p: Prober{GOOS: "darwin"}, problem: "only on Linux"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := c.p.Probe(context.Background())
			if st.OK != c.ok || !strings.Contains(st.Problem, c.problem) || !strings.Contains(st.Fix, c.fix) || st.Version != c.ver && c.ok {
				t.Errorf("status = %+v", st)
			}
			if c.ok && (st.Problem != "" || st.Program != "/usr/bin/bwrap") {
				t.Errorf("status = %+v", st)
			}
			if c.fix == "" && st.Fix != "" {
				t.Errorf("fix = %q, want none", st.Fix)
			}
		})
	}
}

// The suggested AppArmor profile never takes the name of Ubuntu's own
// (24.10 and later name theirs "bwrap"), and where Ubuntu's is present it
// is the one to load.
func TestAppArmorFixDoesNotClashWithUbuntus(t *testing.T) {
	knobs := map[string]string{"kernel/apparmor_restrict_unprivileged_userns": "1"}
	p := prober(t, true, "bwrap: setting up uid map: Permission denied\n", knobs)
	st := p.Probe(context.Background())
	for _, bad := range []string{"profile bwrap ", "/etc/apparmor.d/bwrap ", "/etc/apparmor.d/bwrap\n", "<local/bwrap>"} {
		if strings.Contains(st.Fix+"\n", bad) {
			t.Errorf("the fix uses Ubuntu's profile name (%q):\n%s", bad, st.Fix)
		}
	}
	if !strings.Contains(st.Fix, "sudo apparmor_parser -r /etc/apparmor.d/footman-bwrap") {
		t.Errorf("fix = %s", st.Fix)
	}

	ubuntu := filepath.Join(p.Root, "etc", "apparmor.d", "bwrap-userns-restrict")
	if err := os.MkdirAll(filepath.Dir(ubuntu), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ubuntu, []byte("profile bwrap /usr/bin/bwrap {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st = p.Probe(context.Background())
	if !strings.Contains(st.Fix, "sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict") || strings.Contains(st.Fix, "tee") {
		t.Errorf("with Ubuntu's profile present, fix = %s", st.Fix)
	}

	// Ubuntu's profile is for /usr/bin/bwrap only: a bwrap elsewhere gets
	// a profile of its own.
	p.LookPath = func(string) (string, error) { return "/usr/local/bin/bwrap", nil }
	st = p.Probe(context.Background())
	if !strings.Contains(st.Fix, "profile footman-bwrap /usr/local/bin/bwrap ") || strings.Contains(st.Fix, "bwrap-userns-restrict") {
		t.Errorf("with bwrap in /usr/local/bin, fix = %s", st.Fix)
	}
}

func man(id, sandbox string) *manifest.Manifest {
	m := &manifest.Manifest{}
	m.Plugin.ID = id
	m.Permissions.Sandbox = sandbox
	return m
}

func TestDecide(t *testing.T) {
	works := prober(t, true, "", nil)
	broken := prober(t, false, "", nil)
	cases := []struct {
		name     string
		mode     Mode
		exempt   bool
		manifest string
		prober   Prober
		on       bool
		err      string
		why      string
		warned   bool
	}{
		{name: "auto, works", mode: Auto, manifest: "auto", prober: works, on: true},
		{name: "empty mode is auto", manifest: "auto", prober: works, on: true},
		{name: "auto, broken: runs, warns once", mode: Auto, manifest: "auto", prober: broken, why: "not installed", warned: true},
		{name: "always, broken: refused", mode: Always, manifest: "auto", prober: broken, err: "plugin_host.sandbox is always"},
		{name: "manifest always, broken: refused", mode: Auto, manifest: "always", prober: broken, err: "runs only in the sandbox"},
		{name: "never", mode: Never, manifest: "always", prober: works, why: "plugin_host.sandbox is never"},
		{name: "owner exempts it", mode: Always, exempt: true, manifest: "auto", prober: works, why: "plugin_host.unsandboxed"},
		{name: "manifest never needs the owner", mode: Auto, manifest: "never", prober: works, err: `add "fx" to plugin_host.unsandboxed`},
		{name: "manifest never, exempt", mode: Auto, exempt: true, manifest: "never", prober: works, why: "plugin_host.unsandboxed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var logs []string
			p := &Policy{Mode: c.mode, Prober: c.prober, Logf: func(f string, a ...any) { logs = append(logs, f) }}
			if c.exempt {
				p.Unsandboxed = []string{"other", "fx"}
			}
			for range 2 {
				d, err := p.Decide(context.Background(), man("fx", c.manifest))
				switch {
				case c.err != "":
					if err == nil || !strings.Contains(err.Error(), c.err) {
						t.Fatalf("err = %v, want %q", err, c.err)
					}
					continue
				case err != nil:
					t.Fatal(err)
				}
				if d.Sandboxed != c.on || !strings.Contains(d.Why, c.why) || c.on && d.Why != "" {
					t.Errorf("decision = %+v", d)
				}
			}
			if (len(logs) == 1) != c.warned || len(logs) > 1 {
				t.Errorf("journal = %q", logs)
			}
		})
	}
	var nilPolicy *Policy
	if d, err := nilPolicy.Decide(context.Background(), man("fx", "always")); err != nil || d.Sandboxed {
		t.Errorf("a nil policy: %+v, %v", d, err)
	}
}

func TestPolicyCommand(t *testing.T) {
	m := man("claude-sessions", "auto")
	m.Permissions.Filesystem.Read = []string{"~/.claude", "~/gone"}
	var logs []string
	p := &Policy{
		Prober: prober(t, true, "", nil), Home: home, Protect: []string{fmData},
		Logf: func(f string, a ...any) { logs = append(logs, f) },
	}
	app, data, deps := stateOf("claude-sessions")
	tg := Target{Manifest: m, Command: []string{app + "/bin/plugin", "-v"}, AppDir: app, DataDir: data, DepsDir: deps}
	if err := p.Check(tg); err != nil {
		t.Fatal(err)
	}
	// Policy looks at the real file system, where the fake home does not
	// exist: a missing path is a note in the journal, not an error.
	argv, err := p.Command(context.Background(), tg)
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/usr/bin/bwrap" || argv[len(argv)-1] != "-v" || !strings.Contains(strings.Join(argv, " "), "--unshare-all") {
		t.Errorf("argv = %q", argv)
	}
	if len(logs) == 0 {
		t.Error("the missing paths were not noted")
	}
	m.Permissions.Filesystem.Read = []string{"~/../etc"}
	if err := p.Check(tg); err == nil {
		t.Error("a path with .. passed the check")
	}
	p2 := &Policy{Prober: prober(t, false, "", nil)}
	if _, err := p2.Command(context.Background(), tg); err == nil {
		t.Error("a command was built without bubblewrap")
	}
}

// A probe cut short by the caller's context is not kept: the next one runs.
func TestStatusNotKeptWhenCancelled(t *testing.T) {
	runs := 0
	p := &Policy{Prober: Prober{
		GOOS:     "linux",
		LookPath: func(string) (string, error) { return "/usr/bin/bwrap", nil },
		Run: func(ctx context.Context, argv []string) (string, error) {
			if argv[1] == "--version" {
				return "bubblewrap 0.9.0", nil
			}
			runs++
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", nil
		},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if st := p.Status(ctx); st.OK {
		t.Fatalf("a cancelled probe worked: %+v", st)
	}
	if st := p.Status(context.Background()); !st.OK {
		t.Fatalf("the cancelled probe was kept: %+v", st)
	}
	if st := p.Status(context.Background()); !st.OK || runs != 2 {
		t.Errorf("status %+v after %d runs, want the second kept", st, runs)
	}
}

func TestWriteIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sandbox")
	if err := WriteIdentity(dir); err != nil {
		t.Skipf("no user entry here: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "passwd"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "nobody:") || strings.Count(lines[0], ":") != 6 {
		t.Errorf("passwd = %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dir, "group")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("group: %v, %v", fi, err)
	}
}
