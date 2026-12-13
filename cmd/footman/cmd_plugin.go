package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/irobinson010/footman/internal/config"
	coreinstall "github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/plugins/install"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

func init() {
	register(command{
		name:    "plugin",
		summary: "install and manage plugins (list, install, setup, enable, disable, remove)",
		run:     cmdPlugin,
	})
}

const pluginUsage = `Usage: footman plugin <command> [arguments]

Commands:
  list                 show the plugins you have and the ones you can install
  install <name|path>  install a plugin: a name such as "signal", or a plugin folder
  install <https address of a .tar.gz or .zip>#sha256=<hash>
                       install a plugin's release archive, checked against its SHA-256
  install git+https://<host>/<repo>.git@<commit>
                       install a plugin from a git repository at one commit
  install mcp:npx:<package> [-- <its arguments>]
  install mcp:uvx:<package> [-- <its arguments>]
                       install an existing MCP server published for npx or uvx
  setup <name>         ask for the plugin's settings again and run its setup step
  enable <name>        switch an installed plugin on
  disable <name>       switch a plugin off, keeping its files
  remove <name>        uninstall a plugin

A change takes effect when Footman restarts; when it runs as a service it is
restarted for you.
Run ` + "`footman plugin <command> -h`" + ` for a command's options.
`

func cmdPlugin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		w := stdout
		code := 0
		if len(args) == 0 {
			w, code = stderr, 2
		}
		_, _ = fmt.Fprint(w, pluginUsage)
		return code
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list", "install", "setup", "enable", "disable", "remove":
	default:
		_, _ = fmt.Fprintf(stderr, "footman plugin: unknown command %q\n\n%s", sub, pluginUsage)
		return 2
	}

	fs := newFlagSet("plugin "+sub, stderr)
	var yes, keepData, deleteData bool
	var opts install.Options
	var network string
	var serverArgs []string
	switch sub {
	case "install":
		fs.BoolVar(&yes, "yes", false, "approve without being asked (for scripts)")
		fs.StringVar(&opts.SHA256, "sha256", "", "the SHA-256 of the archive at an https address")
		fs.StringVar(&opts.Commit, "commit", "", "the commit to install from a git repository (the full id)")
		fs.BoolVar(&opts.Submodules, "submodules", false, "also fetch a git repository's submodules, at the commits it pins")
		fs.StringVar(&opts.ID, "id", "", "the name of an MCP server's plugin (made from the package when left out)")
		fs.StringVar(&network, "network", "", `an MCP server's internet access: "none", "any" or hosts separated by commas (asked when left out)`)
		fs.Var((*listFlag)(&opts.Read), "read", "a folder an MCP server may read (can be repeated)")
		fs.Var((*listFlag)(&opts.Write), "write", "a folder an MCP server may read and change (can be repeated)")
		fs.BoolVar(&opts.TrustReadOnly, "trust-read-only", false, "believe an MCP server's tools that say they only read")
		// Everything after -- is the MCP server's own arguments.
		if k := slices.Index(rest, "--"); k >= 0 {
			rest, serverArgs = rest[:k], rest[k+1:]
		}
	case "remove":
		fs.BoolVar(&keepData, "keep-data", false, "keep the plugin's data folder")
		fs.BoolVar(&deleteData, "delete-data", false, "delete the plugin's data folder")
	}
	positional, code := parseInterspersed(fs, rest)
	if code >= 0 {
		return code
	}
	want := 1
	if sub == "list" {
		want = 0
	}
	if len(positional) != want {
		_, _ = fmt.Fprintf(stderr, "footman plugin %s: expected %d argument(s), got %d\n\n%s", sub, want, len(positional), pluginUsage)
		return 2
	}
	opts.Yes, opts.Args = yes, serverArgs
	switch network {
	case "":
	case "none":
		opts.Network = []string{}
	default:
		for _, h := range strings.Split(network, ",") {
			opts.Network = append(opts.Network, strings.TrimSpace(h))
		}
	}
	if keepData && deleteData {
		_, _ = fmt.Fprintln(stderr, "footman plugin remove: --keep-data and --delete-data cannot be used together")
		return 2
	}

	p, err := newPlatform()
	if err != nil {
		return fail(stderr, err)
	}
	paths := p.Paths()
	in := bufio.NewReader(stdin)
	ins := &install.Installer{
		DataDir:     paths.Data(),
		ConfigPath:  filepath.Join(paths.Config(), "config.toml"),
		Secrets:     p.Secrets(),
		CoreVersion: version,
		In:          in,
		Out:         stdout,
		Err:         stderr,
		Stdin:       stdin,
		PluginDirs:  pluginDirs(),
	}
	cfg, err := config.Load(ins.ConfigPath)
	if err != nil {
		return fail(stderr, err)
	}
	ins.Sandbox = pluginSandbox(cfg, ins.DataDir, ins.ConfigPath, paths.Cache(), func(format string, args ...any) {
		_, _ = fmt.Fprintf(stderr, format+"\n", args...)
	})
	if runtime.GOOS == "linux" {
		ins.RestartHint = "systemctl --user restart footman"
	}
	restarts := sub != "list" && serviceActive(ctx)
	ins.Restarts = restarts
	if f, ok := stdout.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		ins.Terminal = true
	}
	if fd, ok := terminalFD(stdin); ok {
		ins.ReadSecret = func() (string, error) {
			b, err := term.ReadPassword(fd)
			return string(b), err
		}
	}

	var runErr error
	switch sub {
	case "list":
		runErr = printPlugins(ctx, ins, cfg, stdout)
	case "install":
		_, runErr = ins.Install(ctx, positional[0], opts)
	case "setup":
		_, runErr = ins.Setup(ctx, positional[0])
	case "enable":
		runErr = ins.Enable(ctx, positional[0])
	case "disable":
		runErr = ins.Disable(ctx, positional[0])
	case "remove":
		runErr = ins.Remove(ctx, positional[0], install.RemoveOptions{KeepData: keepData, DeleteData: deleteData})
	}
	switch {
	case runErr == nil:
		if restarts {
			// A plugin change takes effect when Footman starts.
			if err := restartService(ctx); err != nil {
				_, _ = fmt.Fprintf(stderr, "Could not restart Footman (%v); run: %s\n", err, ins.RestartHint)
			}
		}
		return 0
	case errors.Is(runErr, install.ErrDeclined):
		return 1
	}
	return fail(stderr, runErr)
}

// listFlag is a flag that can be given more than once.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// parseInterspersed parses flags given before or after the arguments
// (`footman plugin install <address> --sha256 <hash>`). It returns the
// arguments, and an exit code of 0 or more when the command should stop.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, int) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, 0
			}
			return nil, 2
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, -1
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// pluginDirs is where first-party plugins are looked for: $FOOTMAN_PLUGINS_DIR,
// then a plugins folder next to the program or above it (a source checkout's
// bin/ folder), then one in or above the current folder, then the checkout a
// local build was made from (sourceDir).
func pluginDirs() []string {
	var starts []string
	if exe, err := executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if sourceDir != "" {
		starts = append(starts, sourceDir) // a local build's checkout
	}
	dirs := install.FirstPartyDirs(starts...)
	if d := os.Getenv("FOOTMAN_PLUGINS_DIR"); d != "" {
		dirs = append([]string{d}, dirs...)
	}
	return dirs
}

func printPlugins(ctx context.Context, ins *install.Installer, cfg *config.Config, w io.Writer) error {
	list, err := ins.List()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		_, _ = fmt.Fprintln(w, "No plugins are installed, and none came with this Footman.")
		_, _ = fmt.Fprintln(w, "To install one from a folder: footman plugin install ./path/to/plugin")
		printSandbox(ctx, ins.Sandbox, w)
		return nil
	}
	unsandboxed := cfg.Strings("plugin_host.unsandboxed")
	section := func(title string, avail bool) {
		first := true
		for _, e := range list {
			if (e.State == "available") != avail {
				continue
			}
			if first {
				_, _ = fmt.Fprintln(w, title)
				first = false
			}
			ver := e.Version
			if ver != "" {
				ver = " " + ver
			}
			state := ""
			if !avail {
				state = "  [" + e.State + "]"
			}
			_, _ = fmt.Fprintf(w, "  %-14s %s%s%s\n", e.ID, e.Name, ver, state)
			if e.Description != "" {
				_, _ = fmt.Fprintf(w, "  %-14s %s\n", "", strings.TrimSpace(e.Description))
			}
			if !avail && ins.Sandbox != nil && slices.Contains(unsandboxed, e.ID) {
				_, _ = fmt.Fprintf(w, "  %-14s %s\n", "", "Runs outside the sandbox, with your full rights (plugin_host.unsandboxed).")
			}
		}
	}
	section("Installed:", false)
	section("You can install:", true)
	printSandbox(ctx, ins.Sandbox, w)
	_, _ = fmt.Fprintln(w, "\nInstall one with: footman plugin install <name>")
	return nil
}

// printSandbox says whether plugins run in the sandbox (ADR-0080) and, when
// bubblewrap does not work, why and how to fix it.
func printSandbox(ctx context.Context, sb *sandbox.Policy, w io.Writer) {
	if sb == nil {
		return
	}
	_, _ = fmt.Fprintln(w)
	if sb.Mode == sandbox.Never {
		_, _ = fmt.Fprintln(w, "Sandbox: off (plugin_host.sandbox is never), so plugins run with your full rights.")
		return
	}
	st := sb.Status(ctx)
	switch {
	case st.OK:
		ver := ""
		if st.Version != "" {
			ver = " " + st.Version
		}
		_, _ = fmt.Fprintf(w, "Sandbox: on (bubblewrap%s). Each plugin sees only its own folders, the folders it asked for, and the network only if it asked for it.\n", ver)
		return
	case sb.Mode == sandbox.Always:
		_, _ = fmt.Fprintf(w, "Sandbox: needed (plugin_host.sandbox is always) but it does not work, so no plugin starts: %s.\n", st.Problem)
	default:
		_, _ = fmt.Fprintf(w, "Sandbox: off, so plugins run with your full rights: %s.\n", st.Problem)
	}
	if st.Fix != "" {
		_, _ = fmt.Fprintln(w, st.Fix)
	}
}

// serviceActive reports whether Footman runs as the systemd user service, the
// one a plugin command can restart. It is a variable so tests can stub it.
var serviceActive = func(ctx context.Context) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return exec.CommandContext(ctx, "systemctl", "--user", "--quiet", "is-active", coreinstall.ServiceName).Run() == nil
}

// restartService restarts the systemd user service. It is a variable so
// tests can stub it.
var restartService = func(ctx context.Context) error {
	return exec.CommandContext(ctx, "systemctl", "--user", "restart", coreinstall.ServiceName).Run()
}
