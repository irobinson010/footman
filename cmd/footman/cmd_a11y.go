package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/platform"
)

func init() {
	register(command{name: "a11y", summary: "screen control: check what apps expose, turn it on or off (`footman a11y check`)", run: cmdA11y})
}

const a11yUsage = `usage:
  footman a11y check [--app NAME] [--json]   what the focused app and the others expose
  footman a11y enable [--no-flags]           turn screen control on (config key and launcher flags)
  footman a11y disable                       turn it off and remove the launcher flags
`

// a11yEnvFor is where the launcher overrides and the config live. A test seam.
var a11yEnvFor = func(p platform.Platform) install.A11yEnv {
	env := install.A11yEnv{
		ConfigPath: filepath.Join(p.Paths().Config(), "config.toml"),
		DataDir:    p.Paths().Data(),
	}
	env.UserApps, env.SystemApps = install.DefaultDesktopDirs()
	return env
}

func cmdA11y(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, a11yUsage)
		return 2
	}
	switch args[0] {
	case "check":
		return a11yCheck(ctx, args[1:], stdout, stderr)
	case "enable":
		return a11yEnable(args[1:], stdout, stderr)
	case "disable":
		return a11yDisable(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, a11yUsage)
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "footman a11y: unknown subcommand %q\n%s", args[0], a11yUsage)
	return 2
}

func parseA11y(fs *flag.FlagSet, args []string, stderr io.Writer) (code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "footman %s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return 2, false
	}
	return 0, true
}

func a11yEnable(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("a11y enable", stderr)
	noFlags := fs.Bool("no-flags", false, "only set handsfree.accessibility; do not write launcher overrides")
	if code, ok := parseA11y(fs, args, stderr); !ok {
		return code
	}
	p, err := newPlatform()
	if err != nil {
		return fail(stderr, err)
	}
	env := a11yEnvFor(p)
	if err := install.SetScreenControl(env.ConfigPath, "auto"); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "%s = auto in %s\n", install.ConfigKeyAccessibility, env.ConfigPath)
	code := 0
	if !*noFlags {
		res, err := install.EnableFlags(env)
		for _, l := range res.Lines {
			_, _ = fmt.Fprintln(stdout, l)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "footman: %v\n", err)
			code = 1
		}
	}
	_, _ = fmt.Fprintln(stdout, "Restart Footman to apply it (`systemctl --user restart "+install.ServiceName+"`), then run `footman a11y check`.")
	return code
}

func a11yDisable(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("a11y disable", stderr)
	if code, ok := parseA11y(fs, args, stderr); !ok {
		return code
	}
	p, err := newPlatform()
	if err != nil {
		return fail(stderr, err)
	}
	env := a11yEnvFor(p)
	code := 0
	if err := install.SetScreenControl(env.ConfigPath, "off"); err != nil {
		_, _ = fmt.Fprintf(stderr, "footman: %v\n", err)
		code = 1
	} else {
		_, _ = fmt.Fprintf(stdout, "%s = off in %s\n", install.ConfigKeyAccessibility, env.ConfigPath)
	}
	res, err := install.DisableFlags(env)
	for _, l := range res.Lines {
		_, _ = fmt.Fprintln(stdout, l)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "footman: %v\n", err)
		code = 1
	}
	_, _ = fmt.Fprintln(stdout, "Restart Footman to apply it (`systemctl --user restart "+install.ServiceName+"`).")
	return code
}

func a11yCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("a11y check", stderr)
	app := fs.String("app", "", "report on this app only (part of its name, such as brave)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if code, ok := parseA11y(fs, args, stderr); !ok {
		return code
	}
	p, err := newPlatform()
	if err != nil {
		return fail(stderr, err)
	}
	chk, ok := p.(platform.AccessibilityChecker)
	if !ok {
		_, _ = fmt.Fprintln(stderr, "footman a11y check: this platform has no accessibility backend yet")
		return 1
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rep, err := chk.CheckAccessibility(cctx)
	if err != nil {
		return fail(stderr, err)
	}
	env := a11yEnvFor(p)
	mode := "off"
	if cfg, err := config.Load(env.ConfigPath); err == nil {
		mode = cfg.String(install.ConfigKeyAccessibility)
	}
	v := a11yView{Mode: mode, Env: env, Filter: *app}
	if *asJSON {
		b, err := json.MarshalIndent(v.jsonResult(rep), "", "  ")
		if err != nil {
			return fail(stderr, err)
		}
		_, _ = fmt.Fprintln(stdout, string(b))
		return 0
	}
	renderA11yReport(stdout, rep, v)
	return 0
}

// a11yView is what the report is written against besides the report itself.
type a11yView struct {
	// Mode is handsfree.accessibility.
	Mode string
	// Env says where the launcher overrides are.
	Env install.A11yEnv
	// Filter limits the apps shown (a name or part of one).
	Filter string
}

// a11yJSON is `footman a11y check --json`: the report, the setting, and a fix
// for each app that needs one. Roles and counts only, never text or names.
type a11yJSON struct {
	Setting string `json:"setting"`
	platform.AccessReport
	Fixes []a11yFix `json:"fixes"`
}

type a11yFix struct {
	App string `json:"app"`
	Fix string `json:"fix"`
}

func (v a11yView) match(app string) bool {
	if v.Filter == "" {
		return true
	}
	return strings.Contains(squashA11y(app), squashA11y(v.Filter))
}

func squashA11y(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// shown returns the apps the report should list, the focused one first, with
// the focused app also listed under its own heading.
func (v a11yView) shown(rep platform.AccessReport) (active *platform.AccessApp, others []platform.AccessApp) {
	if rep.Active != nil && v.match(rep.Active.App) {
		a := *rep.Active
		active = &a
	}
	for _, a := range rep.Apps {
		if a.Active && rep.Active != nil {
			continue
		}
		if v.match(a.App) {
			others = append(others, a)
		}
	}
	return active, others
}

func (v a11yView) jsonResult(rep platform.AccessReport) a11yJSON {
	out := a11yJSON{Setting: v.Mode, AccessReport: rep, Fixes: []a11yFix{}}
	active, others := v.shown(rep)
	all := others
	if active != nil {
		all = append([]platform.AccessApp{*active}, others...)
	}
	for _, a := range all {
		if fix := v.fix(a); fix != "" {
			out.Fixes = append(out.Fixes, a11yFix{App: a.App, Fix: fix})
		}
	}
	return out
}

// needsFix reports whether an app is on the bus without what Footman needs.
func needsFix(a platform.AccessApp) bool {
	return !a.OnBus || a.NoTree != "" || (a.Chromium && !a.Document)
}

// fix is the exact next step for an app that needs one, or "".
func (v a11yView) fix(a platform.AccessApp) string {
	if !needsFix(a) {
		return ""
	}
	if !a.Chromium && install.TargetFor(a.App) == nil {
		if a.OnBus && a.Frames == 0 {
			return "Open a window in it, then run the check again."
		}
		return "Turn on screen control (`footman a11y enable`) and restart " + a.App + "; some toolkits only build their tree for apps started afterwards. For a Qt app that still shows nothing, start it with QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1 set."
	}
	name := a.App
	t := install.TargetFor(a.App)
	if t != nil {
		name = t.Name
		flagged, pending := false, false
		for _, fi := range install.ScanFlags(v.Env) {
			if fi.Target.Name == t.Name {
				flagged = flagged || fi.Flagged
			}
		}
		for _, n := range install.Unflagged(v.Env) {
			pending = pending || n == t.Name
		}
		switch {
		case flagged:
			return "The launch flag is already set for " + name + ". Quit it completely (every window and any background process) and open it again from the menu."
		case pending:
			return "Run `footman a11y enable`, then quit " + name + " completely and open it again from the menu."
		}
	}
	return "Start " + name + " with " + install.A11yFlag + " (or, in the browser, open its accessibility page - chrome://accessibility or brave://accessibility - and turn on native accessibility support), then restart it."
}

func (v a11yView) toolkit(a platform.AccessApp) string {
	switch {
	case a.Chromium && a.Toolkit != "":
		return "Chromium-based, " + a.Toolkit
	case a.Chromium:
		return "Chromium-based"
	}
	return a.Toolkit
}

// line describes one app in plain words: what Footman can do there.
func (v a11yView) line(a platform.AccessApp) string {
	who := a.App
	if tk := v.toolkit(a); tk != "" {
		who += " (" + tk + ")"
	}
	switch {
	case !a.OnBus:
		return who + ": not on the accessibility bus, so Footman cannot see inside it."
	case a.NoTree != "" && a.Frames == 0:
		return who + ": on the bus but shows no windows."
	case a.Chromium && !a.Document:
		return who + ": browser buttons and menus yes, page text no (the page is not exposed)."
	case a.Chromium:
		return who + ": buttons yes, page text yes."
	case a.Document:
		return who + ": buttons yes, document text yes."
	}
	return who + ": buttons and text fields yes (each field is checked when you use it)."
}

// renderA11yReport writes the plain-words report.
func renderA11yReport(w io.Writer, rep platform.AccessReport, v a11yView) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	if rep.BusUp {
		p("Accessibility bus:       running")
	} else {
		p("Accessibility bus:       NOT reachable (%s)", rep.BusError)
		p("  Fix: the accessibility service (at-spi2-core) must be installed and the desktop session must start it; then log out and in.")
	}
	switch {
	case !rep.SwitchKnown:
		p("Desktop switch:          unknown")
	case rep.SwitchOn:
		p("Desktop switch:          on (apps build their accessibility trees)")
	default:
		p("Desktop switch:          off (apps started now will not build their trees)")
	}
	setting := v.Mode
	if setting == "" {
		setting = "off"
	}
	switch setting {
	case "off":
		p("Footman setting:         handsfree.accessibility = off. Screen control is not on: run `footman a11y enable`.")
	default:
		p("Footman setting:         handsfree.accessibility = %s (this check never changes the desktop switch)", setting)
	}
	if !rep.BusUp {
		return
	}
	active, others := v.shown(rep)
	p("")
	switch {
	case active != nil:
		p("Focused app:")
		p("  %s", v.line(*active))
		if fix := v.fix(*active); fix != "" {
			p("  Fix: %s", fix)
		}
	case rep.Active == nil && v.Filter == "":
		p("Focused app:             could not tell which window has focus")
	}
	if len(others) > 0 {
		p("")
		p("Other apps on the bus (%d):", len(others))
		for _, a := range others {
			p("  %s", v.line(a))
			if fix := v.fix(a); fix != "" {
				p("    Fix: %s", fix)
			}
		}
	}
	if v.Filter != "" && active == nil && len(others) == 0 {
		p("")
		p("No app matching %q is on the accessibility bus.", v.Filter)
		if t := install.TargetFor(v.Filter); t != nil {
			p("  Fix: %s", v.fix(platform.AccessApp{App: v.Filter, Chromium: true}))
		} else {
			p("  Is it running? Apps started before the desktop switch went on may need a restart.")
		}
	}
}
