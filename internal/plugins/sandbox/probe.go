package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Status says whether bubblewrap works here and, when it does not, why and
// what to do about it.
type Status struct {
	// OK: bubblewrap started a test sandbox.
	OK bool
	// Program is bwrap's path; Version its version, such as "0.9.0".
	Program string
	Version string
	// Problem says in plain words why the sandbox cannot be used.
	Problem string
	// Fix is what the owner can do about it, possibly several lines of
	// commands. Empty when there is nothing known to suggest.
	Fix string
}

// Prober finds out whether bubblewrap works. The zero value looks at the
// real computer.
type Prober struct {
	// GOOS defaults to the running system.
	GOOS string
	// LookPath finds bwrap; nil is exec.LookPath.
	LookPath func(name string) (string, error)
	// Run runs a command and returns what it wrote to stderr; nil runs it
	// for real.
	Run func(ctx context.Context, argv []string) (stderr string, err error)
	// Root is where /proc/sys is read (tests).
	Root string
}

// probeArgs start a sandbox as a plugin's would, with nothing in it but the
// whole system read-only, and run true.
var probeArgs = []string{
	"--unshare-all", "--die-with-parent", "--new-session",
	"--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "--", "true",
}

var versionRe = regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?)`)

// Probe finds bwrap, starts a test sandbox and explains a failure.
func (p Prober) Probe(ctx context.Context) Status {
	goos := p.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "linux" {
		return Status{Problem: "the plugin sandbox exists only on Linux"}
	}
	look := p.LookPath
	if look == nil {
		look = exec.LookPath
	}
	run := p.Run
	if run == nil {
		run = runCommand
	}
	bin, err := look("bwrap")
	if err != nil {
		return Status{
			Problem: "bubblewrap (bwrap) is not installed",
			Fix:     "Install bubblewrap: sudo apt install bubblewrap (Debian, Ubuntu), sudo dnf install bubblewrap (Fedora), sudo pacman -S bubblewrap (Arch), sudo zypper install bubblewrap (openSUSE).",
		}
	}
	st := Status{Program: bin}
	if out, err := run(ctx, []string{bin, "--version"}); err == nil {
		st.Version = versionRe.FindString(out)
	}
	errText, err := run(ctx, append([]string{bin}, probeArgs...))
	if err == nil {
		st.OK = true
		return st
	}
	st.Problem, st.Fix = p.diagnose(bin, errText, err)
	return st
}

// diagnose explains why the test sandbox failed. Most often unprivileged
// user namespaces are switched off, which bubblewrap needs unless it is
// installed setuid.
// The knob's reason comes with bubblewrap's own first line, since a knob that
// is set is not proof that it is what stopped bubblewrap.
func (p Prober) diagnose(bin, errText string, err error) (problem, fix string) {
	problem, fix = p.diagnoseKnobs(bin)
	line := firstLine(errText)
	if line == "" {
		line = err.Error()
	}
	if problem == "" {
		return "bubblewrap could not make a sandbox: " + line, ""
	}
	return problem + " (bubblewrap said: " + line + ")", fix
}

const (
	// ubuntuBwrapProfile is the AppArmor profile for bwrap that Ubuntu
	// 24.10 and later ship (it names its profile "bwrap").
	ubuntuBwrapProfile = "/etc/apparmor.d/bwrap-userns-restrict"
	// ubuntuBwrapBin is the program Ubuntu's profile is for.
	ubuntuBwrapBin = "/usr/bin/bwrap"
	// footmanBwrapProfile names the profile Footman suggests otherwise,
	// both its file and the profile, so it does not clash with Ubuntu's.
	footmanBwrapProfile = "footman-bwrap"
)

// diagnoseKnobs names a kernel setting that stops user namespaces, and how
// to change it.
func (p Prober) diagnoseKnobs(bin string) (problem, fix string) {
	knob := func(name string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(p.Root, "/proc/sys", filepath.FromSlash(name)))
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(b)), true
	}
	if v, ok := knob("kernel/apparmor_restrict_unprivileged_userns"); ok && v == "1" {
		const problem = "AppArmor stops programs from making user namespaces unless a profile allows them (Ubuntu 23.10 and later), so bubblewrap cannot make a sandbox"
		// Ubuntu 24.10 and later ship their own profile for bwrap (named
		// "bwrap"), which is the one to load where it is present. Ours has
		// a name of its own so it never replaces that one. Ubuntu's covers
		// /usr/bin/bwrap only, so a bwrap elsewhere gets ours.
		if _, err := os.Stat(filepath.Join(p.Root, ubuntuBwrapProfile)); err == nil && bin == ubuntuBwrapBin {
			return problem, "Load the AppArmor profile for bubblewrap that your system already has (run once):\n" +
				"  sudo apparmor_parser -r " + ubuntuBwrapProfile
		}
		return problem,
			"Give bubblewrap an AppArmor profile that allows it (run once):\n" +
				"  sudo tee /etc/apparmor.d/" + footmanBwrapProfile + " <<'EOF'\n" +
				"  abi <abi/4.0>,\n" +
				"  include <tunables/global>\n" +
				"  profile " + footmanBwrapProfile + " " + bin + " flags=(unconfined) {\n" +
				"    userns,\n" +
				"    include if exists <local/" + footmanBwrapProfile + ">\n" +
				"  }\n" +
				"  EOF\n" +
				"  sudo apparmor_parser -r /etc/apparmor.d/" + footmanBwrapProfile
	}
	if v, ok := knob("kernel/unprivileged_userns_clone"); ok && v == "0" {
		return "the kernel does not let programs make user namespaces (kernel.unprivileged_userns_clone is 0), so bubblewrap cannot make a sandbox",
			"Allow it (run once):\n" +
				"  echo kernel.unprivileged_userns_clone=1 | sudo tee /etc/sysctl.d/50-userns.conf\n" +
				"  sudo sysctl --system"
	}
	if v, ok := knob("user/max_user_namespaces"); ok && v == "0" {
		return "the kernel allows no user namespaces (user.max_user_namespaces is 0), so bubblewrap cannot make a sandbox",
			"Allow them (run once):\n" +
				"  echo user.max_user_namespaces=15000 | sudo tee /etc/sysctl.d/50-userns.conf\n" +
				"  sudo sysctl --system"
	}
	return "", ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// runCommand runs argv with a short time limit and an empty environment
// apart from PATH, and returns its stderr (its stdout for --version).
func runCommand(ctx context.Context, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // bwrap, found on PATH
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errb.String(), errors.New("bubblewrap did not answer within 10 seconds")
	}
	if len(argv) > 1 && argv[1] == "--version" {
		return out.String(), err
	}
	return errb.String(), err
}
