// Package install is `footman plugin install`, `setup`, `enable`, `disable`
// and `remove` (ADR-0056): approval in the terminal, fetching the programs a
// plugin requires into its own folder, asking for its settings, running its
// setup step, and keeping the install receipt and the plugin's install
// record.
//
// Nothing here touches the desktop session. The keychain, the config file,
// the network and the programs it runs are all reached through fields of
// Installer, so tests replace them.
package install

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/config"
	coreinstall "github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// Installer carries out the plugin commands.
type Installer struct {
	// DataDir is Footman's data folder; plugins live in DataDir/plugins.
	DataDir string
	// ConfigPath is config.toml.
	ConfigPath string
	Secrets    platform.Secrets
	// CoreVersion is this Footman's version.
	CoreVersion string
	// PluginDirs are the first-party plugins folders (see FirstPartyDirs).
	PluginDirs []string

	In  *bufio.Reader
	Out io.Writer
	Err io.Writer
	// Stdin is the terminal's input, handed to a plugin's setup command.
	Stdin io.Reader
	// ReadSecret reads a hidden answer from the terminal; nil reads a line.
	ReadSecret func() (string, error)
	// Terminal is true when Out is a terminal (progress redraws one line).
	Terminal bool
	// RestartHint tells the user how to restart Footman, such as
	// "systemctl --user restart footman". Empty says "restart Footman".
	RestartHint string
	// Restarts is true when the caller restarts Footman itself after a
	// change, so the user is not told to.
	Restarts bool

	// Sandbox runs the plugin's setup step, and its first start at install,
	// in the sandbox the daemon will use (ADR-0080). Nil runs them as they
	// are.
	Sandbox *sandbox.Policy

	Fetcher *Fetcher
	Checker Checker
	// SearchPath is the PATH searched for required programs; empty is the
	// process's PATH.
	SearchPath string
	// Build builds a plugin's Go source; nil runs `go build`.
	Build func(ctx context.Context, srcDir, out string) error
	// Now is the clock.
	Now func() time.Time
	// GOOS and GOARCH default to the running platform.
	GOOS, GOARCH string

	// allowFileGit lets git addresses be file:// (tests only).
	allowFileGit bool
	// limits bound unpacking an archive or a checkout; zero is the
	// defaults.
	limits treeLimits
	// fetchLimit caps what one git fetch writes; zero is DefaultMaxFetch.
	fetchLimit int64
}

// Options for Install.
type Options struct {
	// Yes approves without asking (the receipt says so).
	Yes bool
	// ApprovedBy says in the receipt who approved when Yes is set, such as
	// "settings page"; empty says "--yes flag".
	ApprovedBy string

	// SHA256 is the archive's hash for an install from an address
	// (--sha256), when the address does not carry it.
	SHA256 string
	// Commit is the commit for an install from git (--commit), when the
	// address does not carry it.
	Commit string
	// Submodules fetches a git repository's submodules (--submodules).
	Submodules bool

	// The rest is for an existing MCP server (mcp:npx:... or mcp:uvx:...).
	//
	// Args are the server's own arguments (after --).
	Args []string
	// ID names the plugin instead of the name made from the package.
	ID string
	// Network is the internet access the owner gives the server: nil asks
	// (no access with Yes), an empty list is none, ["any"] or hosts.
	Network []string
	// Read and Write are folders the owner gives it (--read, --write), on
	// top of the ones they agree to when asked.
	Read, Write []string
	// TrustReadOnly believes the server's tools that say they only read
	// (--trust-read-only); without it the owner is asked, and with Yes
	// they run at Act.
	TrustReadOnly bool
}

// Result is what Install and Setup report.
type Result struct {
	ID, Name, Version string
	Enabled           bool
}

func (i *Installer) stateDir() string { return filepath.Join(i.DataDir, "plugins") }
func (i *Installer) store() Store     { return Store{ConfigPath: i.ConfigPath, Secrets: i.Secrets} }

// setConfig sets one key in config.toml, creating the folder (and the file)
// if `footman setup` has not been run.
func (i *Installer) setConfig(key string, value any) error {
	if err := os.MkdirAll(filepath.Dir(i.ConfigPath), 0o700); err != nil {
		return err
	}
	return config.SetFile(i.ConfigPath, key, value)
}

func (i *Installer) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(i.Out, format, args...)
}

func (i *Installer) platformNames() (string, string) {
	goos, goarch := i.GOOS, i.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

func (i *Installer) now() time.Time {
	if i.Now != nil {
		return i.Now().UTC().Truncate(time.Second)
	}
	return time.Now().UTC().Truncate(time.Second)
}

func (i *Installer) searchPath() string {
	if i.SearchPath != "" {
		return i.SearchPath
	}
	return os.Getenv("PATH")
}

func (i *Installer) restartLine() string {
	if i.Restarts {
		return "Footman restarts now so it can use it."
	}
	if i.RestartHint != "" {
		return "Restart Footman so it can use it: " + i.RestartHint
	}
	return "Restart Footman so it can use it."
}

// ask prints a yes/no question; the default is no.
func (i *Installer) ask(question string, defaultYes bool) (bool, error) {
	suffix := " [y/N] "
	if defaultYes {
		suffix = " [Y/n] "
	}
	for {
		i.printf("%s%s", question, suffix)
		line, err := i.In.ReadString('\n')
		if err != nil && line == "" {
			if errors.Is(err, io.EOF) {
				return false, ErrNoInput
			}
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		case "":
			return defaultYes, nil
		}
		i.printf("Please answer y or n.\n")
	}
}

// Install is `footman plugin install <id|path|address|mcp:...>`: a
// first-party plugin or a folder (ADR-0056), an archive at an https address
// with its SHA-256, a git repository at a commit, or an existing MCP server
// run by npx or uvx (ADR-0084).
func (i *Installer) Install(ctx context.Context, arg string, o Options) (*Result, error) {
	var src Source
	var err error
	switch kindOf(arg) {
	case KindMCP:
		return i.installMCP(ctx, arg, o)
	case KindURL:
		src, err = i.fetchArchive(ctx, arg, o)
	case KindGit:
		src, err = i.fetchGit(ctx, arg, o)
	default:
		if len(o.Args) > 0 {
			return nil, errors.New("arguments after -- are for an MCP server (mcp:npx:... or mcp:uvx:...)")
		}
		src, err = Resolve(arg, i.PluginDirs)
	}
	if err != nil {
		return nil, err
	}
	defer src.Close()
	return i.installSource(ctx, src, o)
}

// sameSource reports whether a plugin installed from one kind of source may
// be updated from another. A first-party plugin and a folder may replace
// each other (a developer's copy); anything fetched must come the same way
// as before. A plugin from somewhere else under the same id must not
// inherit the settings and keychain entries of the one installed.
func sameSource(prev, next string) bool {
	local := func(k string) bool { return k == KindFirstParty || k == KindPath || k == "" }
	return prev == next || (local(prev) && local(next))
}

// checkUpdate refuses to install over a plugin that came from another kind
// of source.
func checkUpdate(prev *Record, kind string) error {
	if prev == nil || sameSource(prev.Source, kind) {
		return nil
	}
	return fmt.Errorf("a plugin called %q is already installed, from %s. To install this one instead, remove that one first (footman plugin remove %s), which also removes its saved passwords",
		prev.ID, sourceWords(prev.Source, prev.SourceDir), prev.ID)
}

func sourceWords(kind, origin string) string {
	switch kind {
	case KindURL:
		return "the address " + origin
	case KindGit:
		return "the git repository " + origin
	case KindMCP:
		return "the MCP server " + origin
	case KindFirstParty:
		return "the plugins that come with Footman"
	}
	return "the folder " + origin
}

// installSource installs a plugin folder that was found or fetched.
func (i *Installer) installSource(ctx context.Context, src Source, o Options) (*Result, error) {
	man, manText, err := manifest.Load(src.Dir)
	if err != nil {
		return nil, err
	}
	id := man.Plugin.ID
	goos, goarch := i.platformNames()
	if !man.SupportsPlatform(goos) {
		return nil, fmt.Errorf("%s does not run on %s (it runs on %s)", man.Plugin.Name, goos, strings.Join(man.Run.Platforms, ", "))
	}
	if man.Plugin.Footman != "" {
		r, _ := manifest.ParseRange(man.Plugin.Footman)
		if !r.Contains(i.CoreVersion) {
			return nil, fmt.Errorf("%s needs Footman %s, and this is Footman %s", man.Plugin.Name, man.Plugin.Footman, i.CoreVersion)
		}
	}

	prev, perr := LoadRecord(i.stateDir(), id)
	if perr != nil && !errors.Is(perr, os.ErrNotExist) {
		return nil, perr
	}
	if err := checkUpdate(prev, src.Kind); err != nil {
		return nil, err
	}

	summary := withSource(Describe(man, goos, goarch), src.lines)
	i.printf("\n")
	for _, l := range summary {
		i.printf("%s\n", l)
	}
	i.printf("\n")
	if prev != nil {
		i.printf("%s %s is already installed. This installs version %s over it and keeps your settings.\n", prev.Name, prev.Version, man.Plugin.Version)
		if src.fetched && prev.SourceDir != src.Origin {
			i.printf("It was installed from %s; this comes from %s.\n", prev.SourceDir, src.Origin)
		}
		i.printf("\n")
	}
	by := "--yes flag"
	if o.ApprovedBy != "" {
		by = o.ApprovedBy
	}
	if !o.Yes {
		by = "terminal prompt"
		yes, err := i.ask("Do you want to install "+man.Plugin.Name+"?", false)
		if errors.Is(err, ErrNoInput) {
			return nil, errors.New("there is no terminal to ask in, so nothing was installed (add --yes to approve without being asked)")
		}
		if err != nil {
			return nil, err
		}
		if !yes {
			i.printf("Nothing was installed.\n")
			return nil, ErrDeclined
		}
	}
	approval := Approval{At: i.now(), By: by, Summary: summary}
	if src.afterYes != nil {
		if err := src.afterYes(ctx); err != nil {
			return nil, err
		}
	}

	root := filepath.Join(i.stateDir(), id)
	if err := ensurePrivateDir(i.stateDir()); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(root); err != nil {
		return nil, err
	}
	fresh := prev == nil
	ok := false
	stage := filepath.Join(root, ".app-new")
	defer func() {
		if !ok && fresh {
			// A first install that did not get as far as a record leaves
			// nothing behind except the data folder, which may be in use.
			_ = os.RemoveAll(host.AppDir(i.stateDir(), id))
			_ = os.RemoveAll(host.DepsDir(i.stateDir(), id))
			_ = os.RemoveAll(stage)
			_ = os.Remove(root) // only when empty
		}
	}()

	// 1. The program: copy it, and build it when it is Go source.
	i.printf("Putting the plugin in place...\n")
	build := i.Build
	if build == nil {
		build = goBuild
	}
	defer func() { _ = os.RemoveAll(stage) }()
	built, err := stageApp(ctx, src.Dir, man, stage, build, i.Out, src.fetched)
	if err != nil {
		return nil, err
	}
	if built {
		i.printf("Built the plugin's program.\n")
	}

	// 2. Programs it needs.
	reqs, err := i.ensureRequirements(ctx, man, prev)
	if err != nil {
		return nil, err
	}

	// 3. Swap the new copy in and write the record. From here on the plugin
	// is installed, though not yet switched on.
	app := host.AppDir(i.stateDir(), id)
	if err := swapDir(stage, app); err != nil {
		return nil, err
	}
	rec := &Record{
		ID: id, Name: man.Plugin.Name, Version: man.Plugin.Version,
		InstalledAt: i.now(), Source: src.Kind, SourceDir: src.Origin,
		SourceSHA256: src.SHA256, Commit: src.Commit, Submodules: src.Submodules, MCP: src.mcp,
		ManifestSHA256: hashBytes(manText), Built: built,
		Approval: approval, Requirements: reqs,
	}
	if prog := programPath(man); prog != "" {
		rec.Program = prog
		if rec.ProgramSHA256, err = hashFile(filepath.Join(app, filepath.FromSlash(prog))); err != nil {
			return nil, err
		}
	}
	if prev != nil {
		rec.Secrets = prev.Secrets
	}
	if err := rec.Save(i.stateDir()); err != nil {
		return nil, err
	}
	ok = true

	// 4. Settings, the plugin's own setup step, the tool cache and the
	// receipt.
	if err := i.finish(ctx, man, rec); err != nil {
		i.printf("\n%s is installed, but not switched on yet.\n", man.Plugin.Name)
		return nil, err
	}

	// 5. Switch it on.
	if err := i.setConfig("plugins."+id+".enabled", true); err != nil {
		return nil, fmt.Errorf("switch the plugin on in %s: %w", i.ConfigPath, err)
	}
	i.printf("\n%s is installed and switched on.\n%s\n", man.Plugin.Name, i.restartLine())
	return &Result{ID: id, Name: man.Plugin.Name, Version: man.Plugin.Version, Enabled: true}, nil
}

// ErrDeclined is returned when the user answers no to the approval.
var ErrDeclined = errors.New("not approved")

// finish asks for the settings, runs the setup step, marks the record done,
// fills the tool cache and writes the receipt.
func (i *Installer) finish(ctx context.Context, man *manifest.Manifest, rec *Record) error {
	id := man.Plugin.ID
	asker := &Asker{In: i.In, Out: i.Out, ReadSecret: i.ReadSecret}
	if len(askedKeys(man)) > 0 {
		i.printf("\nA few settings.\n")
	}
	secrets, err := asker.AskSettings(ctx, man, i.store())
	if len(secrets) > 0 {
		rec.Secrets = mergeStrings(rec.Secrets, secrets)
		if serr := rec.Save(i.stateDir()); serr != nil && err == nil {
			err = serr
		}
	}
	// What now exists goes in the receipt before anything else can fail, so
	// an uninstall finds it.
	if rerr := i.writeReceipt(rec); rerr != nil && err == nil {
		err = rerr
	}
	if err != nil {
		return fmt.Errorf("the settings were not saved: %w", err)
	}
	kept, err := i.runSetup(ctx, man)
	if len(kept) > 0 {
		// The setup step's own secrets (a sign-in's refresh token,
		// ADR-0087) are the plugin's like the ones asked for.
		rec.Secrets = mergeStrings(rec.Secrets, kept)
		if serr := rec.Save(i.stateDir()); serr != nil && err == nil {
			err = serr
		}
		if rerr := i.writeReceipt(rec); rerr != nil && err == nil {
			err = rerr
		}
	}
	if err != nil {
		return fmt.Errorf("%w\nFix that, then run: footman plugin setup %s", err, id)
	}
	rec.SetupDone = true
	if err := rec.Save(i.stateDir()); err != nil {
		return err
	}
	if err := i.fillCache(ctx, man); err != nil {
		return fmt.Errorf("the plugin did not start: %w\nRun `footman plugin setup %s` to try again", err, id)
	}
	return i.writeReceipt(rec)
}

// Setup is `footman plugin setup <id>`: check what the plugin requires,
// ask for its settings again and run its setup step.
func (i *Installer) Setup(ctx context.Context, id string) (*Result, error) {
	rec, man, err := i.installed(id)
	if err != nil {
		return nil, err
	}
	reqs, err := i.ensureRequirements(ctx, man, rec)
	if err != nil {
		return nil, err
	}
	rec.Requirements = reqs
	rec.SetupDone = false
	if err := rec.Save(i.stateDir()); err != nil {
		return nil, err
	}
	if err := i.finish(ctx, man, rec); err != nil {
		return nil, err
	}
	cfg, _ := i.store().Config()
	on := cfg != nil && contains(Enabled(cfg), id)
	if on {
		i.printf("\nDone. %s\n", i.restartLine())
	} else {
		i.printf("\nDone. Switch it on with: footman plugin enable %s\n", id)
	}
	return &Result{ID: id, Name: man.Plugin.Name, Version: man.Plugin.Version, Enabled: on}, nil
}

// installed loads the record and manifest of an installed plugin.
func (i *Installer) installed(id string) (*Record, *manifest.Manifest, error) {
	rec, err := LoadRecord(i.stateDir(), id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("%q is not installed. See what is: footman plugin list", id)
	}
	if err != nil {
		return nil, nil, err
	}
	man, _, err := manifest.Load(host.AppDir(i.stateDir(), id))
	if err != nil {
		return nil, nil, err
	}
	return rec, man, nil
}

// Enable is `footman plugin enable <id>`.
func (i *Installer) Enable(ctx context.Context, id string) error {
	rec, man, err := i.installed(id)
	if err != nil {
		return err
	}
	if !rec.SetupDone {
		return fmt.Errorf("%s was not set up. Run: footman plugin setup %s", man.Plugin.Name, id)
	}
	if missing := MissingSettings(ctx, man, i.store()); len(missing) > 0 {
		return fmt.Errorf("%s is missing settings (%s). Run: footman plugin setup %s", man.Plugin.Name, strings.Join(missing, ", "), id)
	}
	if err := Verifier(i.stateDir())(id, mustRead(filepath.Join(host.AppDir(i.stateDir(), id), manifest.FileName))); err != nil {
		return fmt.Errorf("%s cannot be switched on: %w", man.Plugin.Name, err)
	}
	if err := i.setConfig("plugins."+id+".enabled", true); err != nil {
		return err
	}
	i.printf("%s is switched on. %s\n", man.Plugin.Name, i.restartLine())
	return nil
}

// Disable is `footman plugin disable <id>`.
func (i *Installer) Disable(_ context.Context, id string) error {
	rec, err := LoadRecord(i.stateDir(), id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%q is not installed. See what is: footman plugin list", id)
		}
		return err
	}
	if err := i.setConfig("plugins."+id+".enabled", false); err != nil {
		return err
	}
	i.printf("%s is switched off. Its files and settings are kept. %s\n", rec.Name, strings.Replace(i.restartLine(), "so it can use it", "so it lets go of it", 1))
	return nil
}

// RemoveOptions for Remove.
type RemoveOptions struct {
	// KeepData and DeleteData answer the data folder question without
	// asking; with neither the user is asked.
	KeepData, DeleteData bool
}

// Remove is `footman plugin remove <id>`.
func (i *Installer) Remove(ctx context.Context, id string, o RemoveOptions) error {
	rec, err := LoadRecord(i.stateDir(), id)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%q is not installed. See what is: footman plugin list", id)
	}
	if err != nil {
		return err
	}
	data := host.DataDir(i.stateDir(), id)
	keep := o.KeepData
	if !o.KeepData && !o.DeleteData {
		if hasContent(data) {
			keep, err = i.ask("Keep the plugin's data folder ("+data+")?", true)
			if err != nil {
				return fmt.Errorf("%w (use --keep-data or --delete-data to answer without being asked)", err)
			}
		}
	}

	if err := i.setConfig("plugins."+id+".enabled", false); err != nil {
		return err
	}
	root := filepath.Join(i.stateDir(), id)
	var errs []error
	// The user's own policy for its tools goes with it (ADR-0081): a plugin
	// installed later under the same id, perhaps from someone else, must not
	// inherit a policy that was meant for this one.
	for _, level := range config.PermissionLevels {
		if err := config.UnsetFile(i.ConfigPath, "plugins."+id+".permissions."+level); err != nil {
			errs = append(errs, fmt.Errorf("remove its own %s policy from the config: %w", level, err))
		}
	}
	for _, p := range []string{host.AppDir(i.stateDir(), id), host.DepsDir(i.stateDir(), id), filepath.Join(root, "tools.json")} {
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range rec.Secrets {
		if err := i.Secrets.Delete(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("remove %s from the keychain: %w", name, err))
		}
	}
	if !keep {
		if err := os.RemoveAll(data); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.Remove(RecordPath(i.stateDir(), id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if !keep {
		_ = os.Remove(root) // only when empty
	}
	secretSet := map[string]bool{}
	for _, s := range rec.Secrets {
		secretSet[s] = true
	}
	if err := coreinstall.Remove(i.DataDir, func(e coreinstall.Entry) bool {
		return (e.Kind == coreinstall.KindPlugin && e.Name == id) || (e.Kind == coreinstall.KindSecret && secretSet[e.Name])
	}); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s was only partly removed: %w", rec.Name, err)
	}
	i.printf("%s is removed.", rec.Name)
	if keep && hasContent(data) {
		i.printf(" Its data folder is kept at %s.", data)
	}
	i.printf(" Your settings stay in %s under [plugins.%s].\n%s\n", i.ConfigPath, id, strings.Replace(i.restartLine(), "so it can use it", "so it lets go of it", 1))
	return nil
}

// Entry is one line of `footman plugin list`.
type Entry struct {
	ID, Name, Version, Description string
	// State is "on", "off", "needs setup" or "available".
	State string
}

// List shows installed plugins and the first-party ones that can be
// installed.
func (i *Installer) List() ([]Entry, error) {
	cfg, err := i.store().Config()
	if err != nil {
		return nil, err
	}
	on := Enabled(cfg)
	var out []Entry
	have := map[string]bool{}
	ents, err := os.ReadDir(i.stateDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		if !e.IsDir() || !idPattern.MatchString(e.Name()) {
			continue
		}
		rec, err := LoadRecord(i.stateDir(), e.Name())
		if err != nil {
			continue
		}
		state := "off"
		switch {
		case !rec.SetupDone:
			state = "needs setup"
		case contains(on, rec.ID):
			state = "on"
		}
		desc := ""
		if man, _, err := manifest.Load(host.AppDir(i.stateDir(), rec.ID)); err == nil {
			desc = man.Plugin.Description
		}
		have[rec.ID] = true
		out = append(out, Entry{ID: rec.ID, Name: rec.Name, Version: rec.Version, Description: desc, State: state})
	}
	for _, a := range Available(i.PluginDirs) {
		if have[a.ID] {
			continue
		}
		man, _, err := manifest.Load(a.Dir)
		v := ""
		if err == nil {
			v = man.Plugin.Version
		}
		out = append(out, Entry{ID: a.ID, Name: a.Name, Version: v, Description: a.Description, State: "available"})
	}
	sort.SliceStable(out, func(x, y int) bool {
		if (out[x].State == "available") != (out[y].State == "available") {
			return out[y].State == "available"
		}
		return out[x].ID < out[y].ID
	})
	return out, nil
}

// ensureRequirements makes sure every program the plugin requires is
// there: one that is installed and passes its check is used; otherwise it is
// downloaded into the plugin's deps folder.
func (i *Installer) ensureRequirements(ctx context.Context, man *manifest.Manifest, prev *Record) ([]RequirementRecord, error) {
	if len(man.Requires) == 0 {
		return nil, nil
	}
	id := man.Plugin.ID
	deps := host.DepsDir(i.stateDir(), id)
	goos, goarch := i.platformNames()
	fetcher := i.Fetcher
	if fetcher == nil {
		fetcher = &Fetcher{}
	}
	f := *fetcher
	f.Progress = i.progress()
	var out []RequirementRecord
	for _, r := range man.Requires {
		i.printf("Looking for %s...\n", r.Name)
		res := i.Checker.Check(ctx, r, deps, i.searchPath())
		if res.OK {
			rr := RequirementRecord{Name: r.Name, Source: "path", Path: res.Path, Version: res.Version}
			if prevRec, ok := prevRequirement(prev, r.Name); ok && prevRec.Source == "download" && filepath.Dir(res.Path) == deps {
				rr = prevRec
				rr.Version = res.Version
			} else if filepath.Dir(res.Path) != deps {
				if err := linkProgram(deps, r.Name, res.Path); err != nil {
					return nil, err
				}
			}
			i.printf("  %s%s is already installed (%s). Using it.\n", r.Name, spaceVersion(res.Version), res.Path)
			out = append(out, rr)
			continue
		}
		if res.Problem != "" {
			i.printf("  %s.\n", res.Problem)
		}
		src, ok := r.SourceFor(goos, goarch)
		if !ok {
			return nil, fmt.Errorf("%s needs %s, and Footman has no download of it for %s/%s. Install it yourself (it must be on your PATH), then run this again", man.Plugin.Name, r.Name, goos, goarch)
		}
		i.printf("  Downloading %s from %s...\n", r.Name, hostOf(src.URL))
		if err := f.Fetch(ctx, r.Name, src, deps); err != nil {
			i.endProgress()
			return nil, fmt.Errorf("could not get %s: %w", r.Name, err)
		}
		i.endProgress()
		res = i.Checker.Check(ctx, r, deps, "")
		if !res.OK {
			_ = os.Remove(filepath.Join(deps, r.Name))
			return nil, fmt.Errorf("%s was downloaded but did not pass its check: %s", r.Name, res.Problem)
		}
		i.printf("  Installed %s%s in the plugin's own folder.\n", r.Name, spaceVersion(res.Version))
		out = append(out, RequirementRecord{
			Name: r.Name, Source: "download", Path: filepath.Join(deps, r.Name),
			Version: res.Version, URL: src.URL, SHA256: src.SHA256,
		})
	}
	return out, nil
}

func prevRequirement(prev *Record, name string) (RequirementRecord, bool) {
	if prev == nil {
		return RequirementRecord{}, false
	}
	return prev.Requirement(name)
}

func spaceVersion(v string) string {
	if v == "" {
		return ""
	}
	return " " + v
}

// progress returns the download progress callback: one line that redraws in
// a terminal, a line per quarter otherwise.
func (i *Installer) progress() func(name string, done, total int64) {
	lastQuarter := -1
	return func(name string, done, total int64) {
		if total <= 0 {
			if i.Terminal {
				i.printf("\r    %s", humanBytes(done))
			}
			return
		}
		pct := int(done * 100 / total)
		if i.Terminal {
			i.printf("\r    %3d%%  %s of %s", pct, humanBytes(done), humanBytes(total))
			return
		}
		if q := pct / 25; q > lastQuarter {
			lastQuarter = q
			i.printf("    %d%% (%s of %s)\n", pct, humanBytes(done), humanBytes(total))
		}
	}
}

func (i *Installer) endProgress() {
	if i.Terminal {
		i.printf("\n")
	}
}

func humanBytes(n int64) string {
	const mb = 1 << 20
	if n >= mb {
		return fmt.Sprintf("%.0f MB", float64(n)/mb)
	}
	return fmt.Sprintf("%.0f KB", float64(n)/1024)
}

// runSetup runs the plugin's [setup] command in the user's terminal with the
// environment the host gives the plugin, plus the deps on PATH. A plugin
// that keeps secrets of its own (ADR-0087) may leave them in the file
// SetupSecretsEnv names; they are stored once the step succeeds, and their
// keychain names returned.
func (i *Installer) runSetup(ctx context.Context, man *manifest.Manifest) ([]string, error) {
	if len(man.Setup.Command) == 0 {
		return nil, nil
	}
	id := man.Plugin.ID
	cfg, err := i.store().Config()
	if err != nil {
		return nil, err
	}
	extra, err := ConfigEnv(ctx, man, cfg.Plugin(id), i.Secrets)
	if err != nil {
		return nil, err
	}
	app := host.AppDir(i.stateDir(), id)
	data := host.DataDir(i.stateDir(), id)
	deps := host.DepsDir(i.stateDir(), id)
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	keptPath := ""
	if len(man.PluginKeptKeys()) > 0 {
		keptPath = setupSecretsPath(data)
		_ = os.Remove(keptPath) // never one left from an earlier run
		defer func() { _ = os.Remove(keptPath) }()
		extra = append(extra, SetupSecretsEnv+"="+keptPath)
	}
	env := host.Environment(host.EnvInput{ID: id, Dir: app, DataDir: data, DepsDir: deps, CoreVersion: i.CoreVersion, Extra: extra})
	argv := append([]string(nil), man.Setup.Command...)
	switch c := argv[0]; {
	case strings.ContainsAny(c, `/\`):
		if !filepath.IsAbs(c) {
			argv[0] = filepath.Join(app, filepath.FromSlash(c))
		}
	default:
		if p := findProgram(c, deps, i.searchPath()); p != "" {
			argv[0] = p
		} else if p, err := exec.LookPath(c); err == nil {
			argv[0] = p
		} else {
			return nil, fmt.Errorf("the setup step needs %q, which was not found", c)
		}
	}
	d, err := i.Sandbox.Decide(ctx, man)
	if err != nil {
		return nil, fmt.Errorf("the setup step cannot run: %w", err)
	}
	if d.Sandboxed {
		argv, err = i.Sandbox.Command(ctx, sandbox.Target{Manifest: man, Command: argv, AppDir: app, DataDir: data, DepsDir: deps})
		if err != nil {
			return nil, fmt.Errorf("the setup step cannot run: %w", err)
		}
		env = append(env, sandbox.EnvVar+"=bwrap")
	}
	i.printf("\n")
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the plugin's declared setup step, approved by the user
	cmd.Dir = app
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = i.Out, i.Err
	if f, ok := i.Stdin.(*os.File); ok && i.In.Buffered() == 0 {
		cmd.Stdin = f
	} else {
		cmd.Stdin = i.In
	}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("the setup step stopped with an error (exit %d)", ee.ExitCode())
		}
		return nil, fmt.Errorf("the setup step could not run: %w", err)
	}
	if keptPath == "" {
		return nil, nil
	}
	names, err := keepSetupSecrets(ctx, i.store(), i.stateDir(), i.DataDir, man, keptPath, i.Out)
	if err != nil {
		return names, fmt.Errorf("the sign-in from the setup step was not stored: %w", err)
	}
	return names, nil
}

// fillCache starts the plugin once so its tool list is cached (ADR-0053),
// the way the daemon would, then stops it.
func (i *Installer) fillCache(ctx context.Context, man *manifest.Manifest) error {
	id := man.Plugin.ID
	cfg, err := i.store().Config()
	if err != nil {
		return err
	}
	var logs []string
	h, err := host.New(host.Config{
		Installed: []string{id}, StateDir: i.stateDir(), CoreVersion: i.CoreVersion,
		Verify: Verifier(i.stateDir()), EnvFor: EnvFunc(cfg, i.Secrets), Sandbox: i.Sandbox,
		Logf: func(format string, args ...any) {
			if len(logs) < 5 {
				logs = append(logs, fmt.Sprintf(format, args...))
			}
		},
	})
	if err != nil {
		return err
	}
	defer func() { _ = h.Close() }()
	lctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := h.Load(lctx); err != nil {
		if len(logs) > 0 {
			return fmt.Errorf("%w (%s)", err, strings.Join(logs, "; "))
		}
		return err
	}
	for _, s := range h.Status() {
		if s.ID == id {
			i.printf("Footman can see %d tool(s) from %s.\n", len(s.Tools), man.Plugin.Name)
		}
	}
	return nil
}

// writeReceipt records the plugin in the install receipt (ADR-0023): the
// plugins folder, the plugin and what was approved, and its secrets.
func (i *Installer) writeReceipt(rec *Record) error {
	entries := []coreinstall.Entry{
		{Kind: coreinstall.KindTree, Group: coreinstall.GroupData, Path: filepath.Clean(i.stateDir())},
		{Kind: coreinstall.KindPlugin, Group: coreinstall.GroupData, Name: rec.ID, Note: receiptNote(rec)},
	}
	// A reinstall refreshes the note.
	if err := coreinstall.Remove(i.DataDir, func(e coreinstall.Entry) bool {
		return e.Kind == coreinstall.KindPlugin && e.Name == rec.ID
	}); err != nil {
		return err
	}
	for _, s := range rec.Secrets {
		entries = append(entries, coreinstall.Entry{Kind: coreinstall.KindSecret, Group: coreinstall.GroupSecrets, Name: s})
	}
	return coreinstall.RecordIn(i.DataDir, entries...)
}

func receiptNote(rec *Record) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%s %s approved %s by %s", rec.Name, rec.Version, rec.Approval.At.Format("2006-01-02"), rec.Approval.By))
	for _, l := range rec.Approval.Summary {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "- ") {
			parts = append(parts, strings.TrimPrefix(l, "- "))
		}
	}
	for _, r := range rec.Requirements {
		parts = append(parts, fmt.Sprintf("program %s %s (%s)", r.Name, r.Version, r.Source))
	}
	return strings.Join(parts, "; ")
}

// swapDir puts the folder at from in place of the one at to.
func swapDir(from, to string) error {
	old := to + ".old"
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if _, err := os.Lstat(to); err == nil {
		if err := os.Rename(to, old); err != nil {
			return err
		}
	}
	if err := os.Rename(from, to); err != nil {
		_ = os.Rename(old, to)
		return err
	}
	return os.RemoveAll(old)
}

func hasContent(dir string) bool {
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) > 0
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func mergeStrings(a, b []string) []string {
	for _, s := range b {
		if !contains(a, s) {
			a = append(a, s)
		}
	}
	sort.Strings(a)
	return a
}
