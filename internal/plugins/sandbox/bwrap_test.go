package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// childEnv makes the test binary the sandboxed program: it runs the checks
// named in its arguments and prints one line per check.
const childEnv = "FOOTMAN_SANDBOX_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(child(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// child runs inside the sandbox. Each argument is "read:<path>",
// "write:<path>", "hostname", "net", "pid" or "env:<name>".
func child(checks []string) int {
	for _, c := range checks {
		kind, arg, _ := strings.Cut(c, ":")
		var res string
		switch kind {
		case "read":
			_, err := os.ReadFile(arg)
			res = errWord(err)
		case "write":
			res = errWord(os.WriteFile(arg, []byte("x"), 0o600))
		case "hostname":
			res, _ = os.Hostname()
		case "net":
			ifs, _ := net.Interfaces()
			n := 0
			for _, i := range ifs {
				if i.Flags&net.FlagLoopback == 0 {
					n++
				}
			}
			res = fmt.Sprint(n)
		case "pid":
			res = fmt.Sprint(os.Getpid())
		case "env":
			res = os.Getenv(arg)
		}
		fmt.Printf("%s=%s\n", c, res)
	}
	return 0
}

func errWord(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case errors.Is(err, syscall.EROFS):
		return "read-only"
	case errors.Is(err, os.ErrPermission):
		return "denied"
	}
	return err.Error()
}

// TestRealSandbox runs the test binary in bubblewrap. It is skipped where
// bubblewrap is missing or cannot make a sandbox, so `go test ./...` never
// needs it.
func TestRealSandbox(t *testing.T) {
	ctx := context.Background()
	st := Prober{}.Probe(ctx)
	if !st.OK {
		t.Skipf("no working bubblewrap here: %s", st.Problem)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	h := filepath.Join(base, "home")
	fm := filepath.Join(h, ".local", "share", "footman")
	app := filepath.Join(fm, "plugins", "fx", "app")
	data := filepath.Join(fm, "plugins", "fx", "data")
	other := filepath.Join(fm, "plugins", "other", "data")
	for _, d := range []string{app, data, other, filepath.Join(h, "notes"), filepath.Join(h, "inbox")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(h, "notes", "a.txt"))
	write(filepath.Join(h, "secret.txt"))
	write(filepath.Join(other, "keys"))

	run := func(network bool, checks ...string) map[string]string {
		t.Helper()
		m := &manifest.Manifest{}
		m.Plugin.ID = "fx"
		m.Permissions.Filesystem = manifest.Filesystem{Read: []string{"~/notes", "~/.local"}, Write: []string{"~/inbox"}}
		if network {
			m.Permissions.Network = []string{"any"}
		}
		p := &Policy{Mode: Always, Home: h, Protect: []string{fm}, Identity: filepath.Join(fm, "sandbox"), Logf: t.Logf}
		argv, err := p.Command(ctx, Target{Manifest: m, Command: append([]string{exe}, checks...), AppDir: app, DataDir: data})
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, argv[0], argv[1:]...)
		cmd.Env = []string{childEnv + "=1", "PATH=/usr/bin:/bin", "FOOTMAN_PLUGIN_ID=fx"}
		cmd.Dir = app
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				t.Fatalf("sandboxed run: %v: %s", err, ee.Stderr)
			}
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			k, v, _ := strings.Cut(l, "=")
			got[k] = v
		}
		return got
	}

	got := run(false,
		"read:"+filepath.Join(h, "notes", "a.txt"),
		"write:"+filepath.Join(h, "notes", "b.txt"),
		"write:"+filepath.Join(h, "inbox", "c.txt"),
		"write:"+filepath.Join(data, "d.txt"),
		"read:"+filepath.Join(h, "secret.txt"),
		"read:"+filepath.Join(other, "keys"),
		"read:/etc/shadow",
		"read:/etc/passwd",
		"write:/usr/e.txt",
		"write:/tmp/f.txt",
		"hostname", "net", "pid", "env:FOOTMAN_PLUGIN_ID", "env:HOME",
	)
	want := map[string]string{
		"read:" + filepath.Join(h, "notes", "a.txt"):  "ok",
		"write:" + filepath.Join(h, "notes", "b.txt"): "read-only",
		"write:" + filepath.Join(h, "inbox", "c.txt"): "ok",
		"write:" + filepath.Join(data, "d.txt"):       "ok",
		"read:" + filepath.Join(h, "secret.txt"):      "missing",
		"read:" + filepath.Join(other, "keys"):        "missing",
		"read:/etc/shadow":                            "missing",
		"read:/etc/passwd":                            "ok",
		"write:/usr/e.txt":                            "read-only",
		"write:/tmp/f.txt":                            "ok",
		"hostname":                                    Hostname,
		"net":                                         "0",
		"env:FOOTMAN_PLUGIN_ID":                       "fx",
		"env:HOME":                                    "",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if pid := got["pid"]; len(pid) > 2 {
		t.Errorf("pid %s: not in its own process namespace", pid)
	}
	if _, err := os.Stat(filepath.Join(h, "inbox", "c.txt")); err != nil {
		t.Errorf("the write to a granted folder did not reach it: %v", err)
	}

	// Asking for the network shares it: the same interfaces as outside.
	ifs, _ := net.Interfaces()
	outside := 0
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 {
			outside++
		}
	}
	if got := run(true, "net")["net"]; got != fmt.Sprint(outside) {
		t.Errorf("with network: %s interfaces, want %d", got, outside)
	}

	// A program reached through links (deps/ to ~/.local/bin to where it
	// was unpacked) runs by the path the plugin knows.
	links := filepath.Join(base, "links")
	if err := os.MkdirAll(filepath.Join(links, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(links, "bin", "prog")); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(links, "prog")
	if err := os.Symlink("bin/prog", via); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{}
	m.Plugin.ID = "fx"
	p := &Policy{Mode: Always, Home: h, Protect: []string{fm}, Logf: t.Logf}
	argv, err := p.Command(ctx, Target{Manifest: m, Command: []string{via, "env:FOOTMAN_PLUGIN_ID"}, AppDir: app, DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], argv[1:]...)
	cmd.Env = []string{childEnv + "=1", "PATH=/usr/bin:/bin", "FOOTMAN_PLUGIN_ID=fx"}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "env:FOOTMAN_PLUGIN_ID=fx" {
		t.Errorf("through links: %v: %s", err, out)
	}
}
