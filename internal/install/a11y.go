package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/irobinson010/footman/internal/config"
)

// Screen control: turning on the accessibility layer (ADR-0046 section 6,
// ADR-0062).
//
// Chromium based browsers and Electron apps only build a page's accessibility
// tree when they are started with --force-renderer-accessibility (or when an
// accessibility client asks, which Footman does not rely on). The only way to
// add that flag durably, without editing system files and without touching how
// the owner starts apps from a terminal, is a user-level .desktop override: a
// copy of the system launcher in the user's applications folder, with the flag
// added to every Exec line. Every override is recorded in the install receipt
// and carries a marker line, so `footman a11y disable` and `footman uninstall`
// remove exactly those files and never one the user wrote.
//
// A "flags file" (brave-flags.conf, chromium-flags.conf) is deliberately not
// written: it is read only by some distribution packages' wrapper scripts
// (Arch's, for example), not by the packages Brave, Google and Microsoft ship,
// so writing one would look like it worked and do nothing.

// A11yFlag is the switch that makes Chromium and Electron expose page content.
const A11yFlag = "--force-renderer-accessibility"

// ConfigKeyAccessibility is the config key for screen control.
const ConfigKeyAccessibility = "handsfree.accessibility"

// A11yMarker is the first line of every override Footman writes.
const A11yMarker = "# footman-a11y-override: written by `footman a11y enable` (adds the accessibility launch flag); `footman a11y disable` removes this file."

// a11yNote is the receipt note on override files.
const a11yNote = "a11y-override"

// FlagTarget is an app that needs the flag.
type FlagTarget struct {
	// Name is how the app is called in messages.
	Name string
	// Electron is true for Electron apps, false for browsers.
	Electron bool
	// DesktopIDs are the launcher file names the apps ship with.
	DesktopIDs []string
	// Keys are lower-case alphanumeric names the app goes by on the
	// accessibility bus or as a window app id.
	Keys []string
}

// FlagTargets are the Chromium based apps Footman knows how to flag. Only the
// ones installed (a launcher in the system data directories) are touched.
var FlagTargets = []FlagTarget{
	{Name: "Brave", DesktopIDs: []string{"brave-browser.desktop", "com.brave.Browser.desktop", "brave-browser-beta.desktop", "brave-browser-nightly.desktop"}, Keys: []string{"brave", "bravebrowser"}},
	{Name: "Google Chrome", DesktopIDs: []string{"google-chrome.desktop", "google-chrome-beta.desktop", "google-chrome-unstable.desktop"}, Keys: []string{"googlechrome", "chrome"}},
	{Name: "Chromium", DesktopIDs: []string{"chromium.desktop", "chromium-browser.desktop"}, Keys: []string{"chromium", "chromiumbrowser"}},
	{Name: "Microsoft Edge", DesktopIDs: []string{"microsoft-edge.desktop", "microsoft-edge-beta.desktop", "microsoft-edge-dev.desktop"}, Keys: []string{"microsoftedge", "msedge"}},
	{Name: "Vivaldi", DesktopIDs: []string{"vivaldi-stable.desktop", "vivaldi.desktop"}, Keys: []string{"vivaldi", "vivaldistable"}},
	{Name: "Visual Studio Code", Electron: true, DesktopIDs: []string{"code.desktop", "code-insiders.desktop", "code-oss.desktop", "visual-studio-code.desktop"}, Keys: []string{"code", "vscode", "visualstudiocode", "codeoss", "codeinsiders"}},
	{Name: "Slack", Electron: true, DesktopIDs: []string{"slack.desktop"}, Keys: []string{"slack"}},
	{Name: "Signal Desktop", Electron: true, DesktopIDs: []string{"signal-desktop.desktop"}, Keys: []string{"signal", "signaldesktop"}},
	{Name: "Microsoft Teams", Electron: true, DesktopIDs: []string{"teams-for-linux.desktop", "com.github.IsmaelMartinez.teams_for_linux.desktop", "teams.desktop", "teams-insiders.desktop"}, Keys: []string{"teams", "teamsforlinux", "microsoftteams"}},
	{Name: "Discord", Electron: true, DesktopIDs: []string{"discord.desktop"}, Keys: []string{"discord"}},
	{Name: "Obsidian", Electron: true, DesktopIDs: []string{"obsidian.desktop"}, Keys: []string{"obsidian"}},
}

// TargetFor finds the known app that goes by app (a window app id or an
// accessibility bus name), or nil.
func TargetFor(app string) *FlagTarget {
	sq := squash(app)
	if sq == "" {
		return nil
	}
	for i := range FlagTargets {
		for _, k := range FlagTargets[i].Keys {
			if sq == k || (len(k) >= 5 && strings.Contains(sq, k)) {
				return &FlagTargets[i]
			}
		}
	}
	return nil
}

func squash(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// A11yEnv says where things are. Tests point every field at a temp folder.
type A11yEnv struct {
	// ConfigPath is the config file (handsfree.accessibility).
	ConfigPath string
	// DataDir holds the install receipt.
	DataDir string
	// UserApps is the user's applications folder (the override goes here);
	// SystemApps are the system ones, searched in order.
	UserApps   string
	SystemApps []string
	// Record adds an entry to the receipt at once. Nil records straight
	// into the receipt in DataDir; setup passes its own, because it holds
	// the receipt in memory.
	Record func(Entry) error
}

// DefaultDesktopDirs returns the applications folders from the XDG variables:
// the user's one and the system ones.
func DefaultDesktopDirs() (user string, system []string) {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".local", "share")
		}
	}
	if home != "" {
		user = filepath.Join(home, "applications")
	}
	dirs := os.Getenv("XDG_DATA_DIRS")
	if dirs == "" {
		dirs = "/usr/local/share:/usr/share"
	}
	for _, d := range strings.Split(dirs, ":") {
		if d != "" {
			system = append(system, filepath.Join(d, "applications"))
		}
	}
	return user, system
}

func (e A11yEnv) record(en Entry) error {
	if e.Record != nil {
		return e.Record(en)
	}
	return RecordIn(e.DataDir, en)
}

// FlagInfo is the state of one launcher.
type FlagInfo struct {
	Target FlagTarget
	// ID is the launcher's file name and System where it was found.
	ID, System string
	// Override is where the user-level copy goes (or is).
	Override string
	// Flagged is true when Footman's override is in place.
	Flagged bool
	// Foreign is true when the user has an override of their own there.
	Foreign bool
}

// ScanFlags finds the known launchers that are installed and whether each has
// Footman's override.
func ScanFlags(env A11yEnv) []FlagInfo {
	var out []FlagInfo
	for _, t := range FlagTargets {
		for _, id := range t.DesktopIDs {
			var sys string
			for _, d := range env.SystemApps {
				if st, err := os.Stat(filepath.Join(d, id)); err == nil && st.Mode().IsRegular() {
					sys = filepath.Join(d, id)
					break
				}
			}
			if sys == "" {
				continue
			}
			fi := FlagInfo{Target: t, ID: id, System: sys, Override: filepath.Join(env.UserApps, id)}
			if b, err := os.ReadFile(fi.Override); err == nil {
				if hasMarker(b) {
					fi.Flagged = true
				} else {
					fi.Foreign = true
				}
			}
			out = append(out, fi)
		}
	}
	return out
}

// Unflagged names the installed apps whose launcher could take the flag but
// has no Footman override (and no override of the user's own), once each.
func Unflagged(env A11yEnv) []string {
	var out []string
	seen := map[string]bool{}
	for _, fi := range ScanFlags(env) {
		if fi.Flagged || fi.Foreign || seen[fi.Target.Name] {
			continue
		}
		src, err := os.ReadFile(fi.System)
		if err != nil || OverrideDesktop(string(src)).Changed == 0 {
			continue
		}
		seen[fi.Target.Name] = true
		out = append(out, fi.Target.Name)
	}
	return out
}

func hasMarker(b []byte) bool {
	return strings.Contains(string(b), "# footman-a11y-override:")
}

// fileHasMarker reads path and reports whether it is one of ours.
func fileHasMarker(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && hasMarker(b)
}

// OverrideResult says what OverrideDesktop did.
type OverrideResult struct {
	// Out is the override's text.
	Out string
	// Changed counts Exec lines that got the flag, Already those that had
	// it, Unsupported those it cannot be added to (a flatpak or snap
	// wrapper, a shell command).
	Changed, Already, Unsupported int
}

// OverrideDesktop returns a copy of the launcher file src with the flag added
// to every Exec line, in the main entry and in every action, and the marker as
// the first line. Lines that are not Exec lines, comments and translations
// are copied exactly.
func OverrideDesktop(src string) OverrideResult {
	var r OverrideResult
	var b strings.Builder
	b.WriteString(A11yMarker + "\n")
	for _, line := range strings.SplitAfter(src, "\n") {
		if line == "" {
			continue
		}
		body := strings.TrimRight(line, "\r\n")
		tail := line[len(body):]
		if strings.HasPrefix(line, "# footman-a11y-override:") {
			continue // regenerating from a file that was already ours
		}
		if exec, ok := strings.CutPrefix(body, "Exec="); ok {
			switch nx, st := addFlag(exec); st {
			case flagAdded:
				r.Changed++
				body = "Exec=" + nx
			case flagPresent:
				r.Already++
			default:
				r.Unsupported++
			}
		}
		b.WriteString(body + tail)
	}
	r.Out = b.String()
	return r
}

type flagStatus int

const (
	flagAdded flagStatus = iota
	flagPresent
	flagUnsupported
)

// wrappers are launchers whose command line the flag cannot simply follow.
var wrappers = map[string]bool{
	"flatpak": true, "snap": true, "sh": true, "bash": true, "dash": true, "zsh": true,
	"gtk-launch": true, "xdg-open": true, "gio": true, "systemd-run": true,
}

// addFlag puts the flag right after the program in an Exec value. Quoted
// arguments are honoured; "env VAR=x program" is looked through.
func addFlag(exec string) (string, flagStatus) {
	toks := execTokens(exec)
	if len(toks) == 0 {
		return exec, flagUnsupported
	}
	for _, t := range toks {
		if strings.Trim(exec[t[0]:t[1]], `"`) == A11yFlag {
			return exec, flagPresent
		}
	}
	prog := 0
	if filepath.Base(strings.Trim(exec[toks[0][0]:toks[0][1]], `"`)) == "env" {
		prog = 1
		for prog < len(toks) {
			s := exec[toks[prog][0]:toks[prog][1]]
			if strings.HasPrefix(s, "-") || strings.Contains(s, "=") {
				prog++
				continue
			}
			break
		}
		if prog >= len(toks) {
			return exec, flagUnsupported
		}
	}
	if wrappers[filepath.Base(strings.Trim(exec[toks[prog][0]:toks[prog][1]], `"`))] {
		return exec, flagUnsupported
	}
	end := toks[prog][1]
	return exec[:end] + " " + A11yFlag + exec[end:], flagAdded
}

// execTokens returns the [start, end) of each space separated word, keeping
// double-quoted words whole.
func execTokens(s string) [][2]int {
	var out [][2]int
	start, inQuote := -1, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' && (i == 0 || s[i-1] != '\\'):
			inQuote = !inQuote
			if start < 0 {
				start = i
			}
		case (c == ' ' || c == '\t') && !inQuote:
			if start >= 0 {
				out = append(out, [2]int{start, i})
				start = -1
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, [2]int{start, len(s)})
	}
	return out
}

// ScreenControlResult is what enabling or disabling did, in plain words.
type ScreenControlResult struct {
	// Lines describe each step.
	Lines []string
	// Written and Removed are the override files touched.
	Written, Removed []string
}

// EnableFlags writes the overrides for every installed known app, recording
// each in the receipt before it is written. It never touches a launcher the
// user overrode themselves.
func EnableFlags(env A11yEnv) (*ScreenControlResult, error) {
	res := &ScreenControlResult{}
	if env.UserApps == "" {
		return res, errors.New("install: no applications folder for the current user")
	}
	infos := ScanFlags(env)
	if len(infos) == 0 {
		res.Lines = append(res.Lines, "no Chromium based browsers or Electron apps found; nothing to flag")
		return res, nil
	}
	for _, fi := range infos {
		name := fi.Target.Name + " (" + fi.ID + ")"
		if fi.Foreign {
			res.Lines = append(res.Lines, name+": you have your own launcher at "+fi.Override+"; left alone (add "+A11yFlag+" to its Exec lines yourself)")
			continue
		}
		src, err := os.ReadFile(fi.System)
		if err != nil {
			res.Lines = append(res.Lines, name+": cannot read "+fi.System+": "+err.Error())
			continue
		}
		o := OverrideDesktop(string(src))
		switch {
		case o.Changed == 0 && o.Already > 0:
			res.Lines = append(res.Lines, name+": already starts with the flag; nothing to do")
			continue
		case o.Changed == 0:
			res.Lines = append(res.Lines, name+": starts through a wrapper (flatpak, snap or a shell); not changed. Add "+A11yFlag+" to its command by hand")
			continue
		}
		if _, err := os.Stat(env.UserApps); errors.Is(err, fs.ErrNotExist) {
			// A folder Footman makes is removed again once it is empty.
			if err := env.record(Entry{Kind: KindDir, Group: GroupProgram, Path: env.UserApps}); err != nil {
				return res, err
			}
		}
		if err := env.record(Entry{Kind: KindFile, Group: GroupProgram, Path: fi.Override, Note: a11yNote}); err != nil {
			return res, err
		}
		if err := writeFileAtomic(fi.Override, []byte(o.Out), 0o644); err != nil {
			return res, fmt.Errorf("write %s: %w", fi.Override, err)
		}
		res.Written = append(res.Written, fi.Override)
		line := fmt.Sprintf("%s: flag added to %d launch command(s), written to %s", name, o.Changed, fi.Override)
		if o.Unsupported > 0 {
			line += fmt.Sprintf(" (%d other command(s) left as they were)", o.Unsupported)
		}
		res.Lines = append(res.Lines, line)
	}
	if len(res.Written) > 0 {
		res.Lines = append(res.Lines, "Quit these apps completely and open them again from the menu: the flag only applies to a new start.")
	}
	return res, nil
}

// DisableFlags removes the overrides the receipt lists, and only those that
// still carry the marker; a file the user has since replaced is left alone.
func DisableFlags(env A11yEnv) (*ScreenControlResult, error) {
	res := &ScreenControlResult{}
	path := filepath.Join(env.DataDir, ReceiptFile)
	rec, err := LoadReceipt(path)
	if errors.Is(err, ErrNoReceipt) {
		res.Lines = append(res.Lines, "no install receipt; nothing recorded to remove")
		return res, nil
	}
	if err != nil {
		return res, err
	}
	var errs []error
	drop := map[string]bool{}
	for _, e := range rec.Entries {
		if e.Kind != KindFile || e.Note != a11yNote {
			continue
		}
		switch b, err := os.ReadFile(e.Path); {
		case errors.Is(err, fs.ErrNotExist):
			drop[e.Path] = true
		case err != nil:
			errs = append(errs, err)
		case !hasMarker(b):
			res.Lines = append(res.Lines, e.Path+": changed since Footman wrote it; left alone")
			drop[e.Path] = true
		default:
			if err := os.Remove(e.Path); err != nil {
				errs = append(errs, err)
				continue
			}
			drop[e.Path] = true
			res.Removed = append(res.Removed, e.Path)
			res.Lines = append(res.Lines, "removed "+e.Path)
		}
	}
	if len(drop) > 0 {
		if err := Remove(env.DataDir, func(e Entry) bool { return e.Kind == KindFile && e.Note == a11yNote && drop[e.Path] }); err != nil {
			errs = append(errs, err)
		}
	}
	if len(res.Removed) > 0 {
		res.Lines = append(res.Lines, "Quit these apps completely and open them again: they start without the flag now.")
	} else if len(errs) == 0 && len(res.Lines) == 0 {
		res.Lines = append(res.Lines, "no launcher overrides recorded; nothing to remove")
	}
	return res, errors.Join(errs...)
}

// SetScreenControl writes handsfree.accessibility in the config file.
func SetScreenControl(configPath, mode string) error {
	if err := config.SetFile(configPath, ConfigKeyAccessibility, mode); err != nil {
		return fmt.Errorf("write %s: %w", configPath, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".footman-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(data)
	cerr := tmp.Chmod(mode)
	clerr := tmp.Close()
	if err := errors.Join(werr, cerr, clerr); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
