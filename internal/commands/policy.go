package commands

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Modes of config commands.shell.
const (
	// ModeOff: the AI is not offered run_command at all (the default).
	ModeOff = "off"
	// ModeAsk: every command asks first, showing the exact command line.
	ModeAsk = "ask"
	// ModeAllowlist: commands that match commands.allow run without asking
	// while the turn is untainted; everything else asks, as in ModeAsk.
	ModeAllowlist = "allowlist"
)

// Modes lists the values of commands.shell, loosest last.
var Modes = []string{ModeOff, ModeAsk, ModeAllowlist}

// DefaultAllow is the default of commands.allow: read-only informational
// commands that print something about this computer and change nothing.
func DefaultAllow() []string {
	return []string{
		"uptime",
		"df -h",
		"free -h",
		"ip -brief addr",
		"curl -s https://ifconfig.me",
		"hostname",
		"date",
		"whoami",
		"nvidia-smi",
		"sensors",
	}
}

// MaxVoiceLine is the longest command line a spoken yes may confirm. A longer
// one is hard to follow when read back, so it needs the click.
const MaxVoiceLine = 80

// Command is one command the AI asked for: a program and its arguments run
// without a shell, or, with Shell set, one command line for /bin/sh -c (only
// for pipelines; always confirmed by a click).
type Command struct {
	Argv  []string
	Shell string
}

// Validate reports whether c is well formed: exactly one of Argv and Shell,
// a program name, and no NUL bytes.
func (c Command) Validate() error {
	switch {
	case c.Shell != "" && len(c.Argv) > 0:
		return errors.New("give either argv or a shell command line, not both")
	case c.Shell != "":
		if strings.ContainsRune(c.Shell, 0) {
			return errors.New("the command line contains a NUL byte")
		}
		if strings.TrimSpace(c.Shell) == "" {
			return errors.New("the command line is empty")
		}
		if strings.IndexFunc(c.Shell, hiddenRune) >= 0 || !utf8.ValidString(c.Shell) {
			// A new line, a terminal escape or a bidi override could hide
			// part of the line from the confirmation.
			return errors.New("the command line contains a new line, tab, control or invisible character, " +
				"which could hide part of it from the confirmation: give one line of plain text")
		}
		return nil
	case len(c.Argv) == 0 || strings.TrimSpace(c.Argv[0]) == "":
		return errors.New("argv needs at least the program name")
	}
	for _, a := range c.Argv {
		if strings.ContainsRune(a, 0) {
			return errors.New("an argument contains a NUL byte")
		}
	}
	if strings.ContainsAny(c.Argv[0], " \t\n") {
		return fmt.Errorf("the program name %q contains spaces: put each argument in its own argv item", c.Argv[0])
	}
	return nil
}

// Line is the command as the owner sees it in a confirmation and the action
// log: the shell command line as given, or the argv with arguments quoted
// the way a POSIX shell would need them. Control and invisible characters
// (new lines, escapes, zero-width and bidi characters) are always shown
// escaped, never as themselves, so nothing can hide part of the command.
func (c Command) Line() string {
	if c.Shell != "" {
		// Validate refuses such a line; escape anyway in case one is shown.
		if strings.IndexFunc(c.Shell, hiddenRune) >= 0 || !utf8.ValidString(c.Shell) {
			return ansiC(c.Shell)
		}
		return c.Shell
	}
	parts := make([]string, len(c.Argv))
	for i, a := range c.Argv {
		parts[i] = quote(a)
	}
	return strings.Join(parts, " ")
}

// quote single-quotes a for a POSIX shell when it is empty or holds anything
// but plain characters, and writes it as $'...' with escapes when it holds a
// control or invisible character.
func quote(a string) string {
	if a == "" {
		return "''"
	}
	if strings.IndexFunc(a, hiddenRune) >= 0 || !utf8.ValidString(a) {
		return ansiC(a)
	}
	plain := true
	for _, r := range a {
		if !plainRune(r) {
			plain = false
			break
		}
	}
	if plain {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

// Level is how a command may run.
type Level int

// Levels, from least to most asking.
const (
	// RunAuto: it may run without asking (it matches commands.allow, the
	// mode is allowlist and the turn is untainted). The permission gate's
	// act policy still applies.
	RunAuto Level = iota + 1
	// AskVoice: it asks first, and a spoken yes is enough (a short,
	// read-only command in an untainted turn).
	AskVoice
	// AskClick: it asks first and only a click answers.
	AskClick
)

// Verdict is the policy's decision for one command.
type Verdict struct {
	Level Level
	// Reason says, in plain words, why it asks (empty for RunAuto).
	Reason string
}

// Policy is the owner's command settings (commands.shell and
// commands.allow).
type Policy struct {
	Mode  string
	Allow []string
}

// Classify decides how c may run. tainted is true once untrusted content is
// in the task (ADR-0047): then every command needs a click. Commands on the
// never-auto-run list (privilege, deleting, power, services, permissions,
// killing, packages, git push, interpreters, writing to a path, shell
// operators) need a click whatever the allow list says. Shell command lines
// always need a click.
func Classify(c Command, p Policy, tainted bool) Verdict {
	click := func(why string) Verdict { return Verdict{Level: AskClick, Reason: why} }
	if c.Shell != "" {
		return click("it is a shell command line, which can chain or redirect anything, so it always needs a click")
	}
	if tainted {
		return click("untrusted content (a web page, message, file or command output) is in this task, and it may be trying to make me run this")
	}
	if why := NeverAuto(c.Argv); why != "" {
		return click(why)
	}
	if p.Mode == ModeAllowlist && Allowed(c.Argv, p.Allow) {
		return Verdict{Level: RunAuto}
	}
	if len(c.Line()) > MaxVoiceLine {
		return click("the command is too long to confirm by voice")
	}
	if ReadOnly(c.Argv) {
		why := "commands.shell is \"ask\", so every command asks first"
		if p.Mode == ModeAllowlist {
			why = "it is not on the commands.allow list"
		}
		return Verdict{Level: AskVoice, Reason: why}
	}
	return click("it is not a command known to only read, so it needs a click")
}

// operators are characters only a shell gives meaning to: chaining, pipes,
// redirection, substitution and new lines. Commands run without a shell, so
// an argument holding one is either a mistake or an attempt to smuggle a
// second command past the allow list.
const operators = ";|&<>`$()\n\r"

// HasOperator reports whether s contains a shell operator character.
func HasOperator(s string) bool { return strings.ContainsAny(s, operators) }

// never maps a program name to why it never runs without a click.
var never = func() map[string]string {
	m := map[string]string{}
	add := func(why string, names ...string) {
		for _, n := range names {
			m[n] = why
		}
	}
	add("it runs as another user (with root rights)", "sudo", "doas", "su", "pkexec", "run0", "sudoedit")
	add("it deletes or overwrites data", "rm", "rmdir", "shred", "dd", "wipefs", "fdisk", "sfdisk", "gdisk", "parted", "mkswap", "unlink", "srm")
	add("it shuts down or restarts the computer", "shutdown", "reboot", "poweroff", "halt", "init", "telinit")
	add("it changes file permissions or ownership", "chmod", "chown", "chgrp", "chattr", "setfacl")
	add("it stops programs", "kill", "pkill", "killall", "xkill", "skill")
	add("it installs or removes software", "apt", "apt-get", "aptitude", "dpkg", "dnf", "yum", "rpm", "pacman", "yay", "paru",
		"zypper", "snap", "flatpak", "pip", "pip3", "pipx", "npm", "npx", "yarn", "pnpm", "gem", "cargo", "brew", "nix", "nix-env", "emerge", "apk")
	add("it runs other programs or code, so what it does cannot be seen from the command line", "sh", "bash", "zsh", "fish", "dash", "ksh",
		"csh", "tcsh", "env", "xargs", "nohup", "setsid", "timeout", "nice", "ionice", "watch", "exec", "eval", "python", "python3", "perl",
		"ruby", "node", "php", "lua", "osascript", "crontab", "at", "batch", "systemd-run", "flock", "stdbuf", "busybox", "make",
		"time", "strace", "ltrace", "gdb", "valgrind", "unshare", "nsenter", "chroot", "chrt", "taskset", "script", "runuser", "sg", "newgrp",
		"firejail", "bwrap", "awk", "gawk", "mawk", "nawk", "sed", "docker", "podman", "kubectl", "xdg-open", "gio", "kde-open", "kioclient",
		"kioclient5", "open")
	add("it connects to or copies to another computer", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat", "telnet", "ftp")
	add("it writes to a file", "tee", "cp", "mv", "ln", "install", "touch", "mkdir", "truncate", "wget", "patch", "tar", "unzip", "zip", "gzip", "gunzip", "xz")
	return m
}()

// NeverAuto says why a command must always be confirmed by a click, or ""
// when nothing on the never-auto-run list applies. A program given by path
// is judged by its file name.
func NeverAuto(argv []string) string {
	if len(argv) == 0 {
		return "it is empty"
	}
	for _, a := range argv {
		if HasOperator(a) {
			return "it contains shell operators (; | & > < $ `), which only a shell understands"
		}
		if strings.IndexFunc(a, hiddenRune) >= 0 || !utf8.ValidString(a) {
			return "it contains control or invisible characters, shown escaped in the command line"
		}
	}
	prog := filepath.Base(argv[0])
	args := argv[1:]
	if why, ok := never[prog]; ok {
		return why
	}
	if strings.HasPrefix(prog, "mkfs") {
		return "it deletes or overwrites data"
	}
	switch prog {
	case "systemctl":
		if !systemctlStatus(args) {
			return "it starts, stops or changes services (only systemctl status runs without a click)"
		}
	case "git":
		if slices.Contains(args, "push") {
			return "it publishes to another computer (git push)"
		}
		if why := gitRisk(args); why != "" {
			return why
		}
	case "find":
		for _, a := range args {
			if slices.Contains([]string{"-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"}, a) {
				return "it deletes files, writes files or runs other programs (find " + a + ")"
			}
		}
	case "curl":
		if why := curlRisk(args); why != "" {
			return why
		}
	}
	return ""
}

// systemctlStatus reports whether systemctl's arguments only ask for status
// ("status", "--user status", with unit names and --no-pager).
func systemctlStatus(args []string) bool {
	var rest []string
	for _, a := range args {
		if a == "--user" || a == "--no-pager" {
			continue
		}
		rest = append(rest, a)
	}
	return len(rest) > 0 && rest[0] == "status"
}

// gitRiskOpts are git options that write files (--output), read files
// outside the repository (--no-index), run other programs (--config-env,
// --exec-path, --ext-diff, --textconv, --upload-pack, --open-files-in-pager)
// or point git at another repository or configuration (--git-dir,
// --work-tree, --namespace). Git takes unambiguous abbreviations of long
// options (--outp for --output), so a prefix of one counts too.
var gitRiskOpts = []string{"--config-env", "--exec-path", "--git-dir", "--work-tree", "--namespace", "--super-prefix",
	"--output", "--output-directory", "--no-index", "--ext-diff", "--textconv", "--upload-pack", "--receive-pack", "--exec",
	"--open-files-in-pager", "--orderfile", "--template", "--config", "--file", "--blob", "--attr-source", "--list-cmds"}

// gitRisk says why git arguments write or read files outside the
// repository, run other programs or change git's configuration, or "".
// Before the subcommand, -c (which can define an alias or a pager that runs
// a program) and -C (another folder) count too; after it, -O (a file to
// read the order from).
func gitRisk(args []string) string {
	global := true
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			global = false
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		if longMatch(name, gitRiskOpts) || (global && (strings.HasPrefix(a, "-c") || strings.HasPrefix(a, "-C"))) ||
			(!global && strings.HasPrefix(a, "-O")) {
			return "it can write or read files outside the repository, or run other programs (git " + a + ")"
		}
	}
	return ""
}

// longMatch reports whether name is one of the options in list, or (for a
// long option) an abbreviation of one, as git and older curl accept. Safe
// options whose names happen to start another one (curl --head, git --text)
// are not abbreviations.
func longMatch(name string, list []string) bool {
	if slices.Contains(list, name) {
		return true
	}
	if slices.Contains([]string{"--head", "--text"}, name) {
		return false
	}
	if !strings.HasPrefix(name, "--") || len(name) < 4 {
		return false
	}
	return slices.ContainsFunc(list, func(o string) bool { return strings.HasPrefix(o, name) })
}

// curlOut are curl options that write to a file or read one.
var curlOut = []string{"-o", "--output", "-O", "--remote-name", "--remote-name-all", "--output-dir", "-D", "--dump-header",
	"-c", "--cookie-jar", "--trace", "--trace-ascii", "--libcurl", "--stderr", "-K", "--config", "--create-dirs",
	"-w", "--write-out", "--etag-save", "--etag-compare", "--hsts", "--alt-svc", "--variable", "--netrc-file", "-n", "--netrc",
	"--netrc-optional", "--cacert", "--capath", "--cert", "-E", "--key", "--crlfile", "--pinnedpubkey", "--proxy-cacert",
	"--proxy-cert", "--proxy-key", "--ssl-sessions", "--ech"}

// curlSend are curl options that send data or change the method.
var curlSend = []string{"-T", "--upload-file", "-d", "-F", "-X", "--request", "--json", "-u", "--user", "-H", "--header", "-b", "--cookie", "-e", "--referer",
	"--mail-from", "--mail-rcpt", "--mail-auth", "-A", "--user-agent", "--oauth2-bearer", "--aws-sigv4", "-Q", "--quote"}

// curlVia are curl options that send the request somewhere other than the
// address given: a proxy or a local socket (which can reach the Docker
// daemon, for one).
var curlVia = []string{"-x", "--proxy", "--preproxy", "--socks4", "--socks4a", "--socks5", "--socks5-hostname", "--unix-socket",
	"--abstract-unix-socket", "--connect-to", "--resolve", "--doh-url", "--interface", "-:", "--next"}

// curlRisk says why a curl command writes or reads a file, sends data or
// goes somewhere other than an http(s) address, or "".
func curlRisk(args []string) string {
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		switch {
		case longMatch(name, curlOut):
			return "it writes or reads a file (curl " + a + ")"
		case longMatch(name, curlSend) || strings.HasPrefix(a, "--data") || strings.HasPrefix(a, "--form") || strings.HasPrefix(a, "--upload"):
			return "it sends data (curl " + a + ")"
		case longMatch(name, curlVia) || strings.HasPrefix(a, "--proxy") || strings.HasPrefix(a, "--socks"):
			return "it sends the request through a proxy or a local socket (curl " + a + ")"
		case otherScheme(a):
			return "it uses an address that is not http or https, such as a local file (curl " + a + ")"
		case len(a) > 2 && a[0] == '-' && a[1] != '-':
			// Joined short options, such as -sSo or -sd.
			for _, r := range a[1:] {
				switch r {
				case 'o', 'O', 'D', 'c', 'K', 'w', 'n', 'E':
					return "it writes or reads a file (curl " + a + ")"
				case 'T', 'd', 'F', 'X', 'u', 'H', 'b', 'e', 'A', 'Q':
					return "it sends data (curl " + a + ")"
				case 'x', ':':
					return "it sends the request through a proxy (curl " + a + ")"
				}
			}
		}
	}
	return ""
}

// otherScheme reports whether a holds an address with a scheme other than
// http or https (file://, dict://, smtp://, ...) anywhere in it, or starts
// with file: (curl reads file:/etc/passwd too).
func otherScheme(a string) bool {
	low := strings.ToLower(a)
	if strings.HasPrefix(low, "file:") || strings.Contains(low, "{file") || strings.Contains(low, ",file") {
		return true
	}
	for i := strings.Index(low, "://"); i >= 0; {
		j := i
		for j > 0 && (low[j-1] >= 'a' && low[j-1] <= 'z' || low[j-1] >= '0' && low[j-1] <= '9' || strings.IndexByte("+.-", low[j-1]) >= 0) {
			j--
		}
		if scheme := low[j:i]; scheme != "http" && scheme != "https" {
			return true
		}
		k := strings.Index(low[i+3:], "://")
		if k < 0 {
			break
		}
		i += 3 + k
	}
	return false
}

// ValidPattern reports whether an allow-list pattern is usable: a program
// name and arguments separated by spaces, with no shell operators, and "*"
// only as the last word, standing for any further arguments. A bare "*"
// would allow everything, so it is refused.
func ValidPattern(p string) error {
	f := strings.Fields(p)
	switch {
	case len(f) == 0:
		return errors.New("an allowed command is empty")
	case HasOperator(p):
		return fmt.Errorf("%q contains a shell operator (; | & > < $ `), which an allowed command may not", p)
	case f[0] == "*":
		return fmt.Errorf("%q must start with a program name", p)
	case strings.ContainsAny(f[0], "/"):
		return fmt.Errorf("%q: give the program by name, not by path", p)
	}
	for i, w := range f {
		if strings.Contains(w, "*") && (w != "*" || i != len(f)-1) {
			return fmt.Errorf("%q: \"*\" is only allowed as the last word", p)
		}
	}
	return nil
}

// Allowed reports whether argv matches one of the patterns: word for word,
// or, for a pattern ending in " *", its words followed by any arguments. The
// program must be named exactly as in the pattern (a path does not match),
// no argument may hold a shell operator, and invalid patterns match nothing.
func Allowed(argv []string, patterns []string) bool {
	if len(argv) == 0 {
		return false
	}
	for _, a := range argv {
		if HasOperator(a) {
			return false
		}
	}
	for _, p := range patterns {
		if ValidPattern(p) != nil {
			continue
		}
		f := strings.Fields(p)
		if f[len(f)-1] == "*" {
			f = f[:len(f)-1]
			if len(argv) >= len(f) && slices.Equal(argv[:len(f)], f) {
				return true
			}
			continue
		}
		if slices.Equal(argv, f) {
			return true
		}
	}
	return false
}

// ReadOnly reports whether a command is known to only print information:
// the commands a spoken yes may confirm. Programs are named, not given by
// path, and each one's arguments are checked for the forms that change
// something (setting the date or hostname, changing a network link).
func ReadOnly(argv []string) bool {
	if len(argv) == 0 || strings.Contains(argv[0], "/") || NeverAuto(argv) != "" {
		return false
	}
	args := argv[1:]
	flagsOnly := func(allowed ...string) bool {
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				return false
			}
			if len(allowed) > 0 && !slices.Contains(allowed, a) {
				return false
			}
		}
		return true
	}
	switch argv[0] {
	case "uptime", "whoami", "id", "uname", "nproc", "free", "df", "lsblk", "lscpu", "lsusb", "lspci", "lsmem",
		"sensors", "w", "who", "users", "groups", "pwd", "ls", "echo", "which", "locale", "vmstat", "iostat":
		return true
	case "ps":
		return psShow(args)
	case "du":
		return duShow(args)
	case "hostname":
		return flagsOnly("-f", "-s", "-d", "-i", "-I", "-A", "--fqdn", "--short", "--domain", "--ip-address", "--all-ip-addresses")
	case "date":
		return dateShow(args)
	case "nvidia-smi":
		for _, a := range args {
			if !nvidiaQuery(a) {
				return false
			}
		}
		return true
	case "ip":
		return ipShow(args)
	case "systemctl":
		return systemctlStatus(args)
	case "git":
		return gitShow(args)
	case "curl":
		return curlGet(args)
	}
	return false
}

// psShow reports whether ps's arguments only list processes: the usual
// forms (ps aux, ps -ef, ps -e, ps -u NAME, ps -o pid,comm), never the BSD
// "e" letter (ps aux e, ps eww), which shows every process's environment,
// API keys included.
func psShow(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case slices.Contains([]string{"-o", "-p", "-C", "-u", "-U", "-g", "-G", "--sort", "--pid", "--user"}, a):
			// The next argument is a value: a list of names or numbers.
			i++
			if i >= len(args) || !plainWord(args[i]) {
				return false
			}
		case slices.Contains([]string{"--forest", "--no-headers", "--headers", "-aux"}, a):
		case strings.HasPrefix(a, "--sort=") && plainWord(a[len("--sort="):]):
		case strings.HasPrefix(a, "--"):
			return false
		case strings.HasPrefix(a, "-"):
			// Unix options: -e is every process, not the environment. No
			// u or x, which could make ps read the rest as BSD options
			// (ps -auxe is ps auxe); -aux itself is allowed above.
			if len(a) < 2 || strings.Trim(a[1:], "eAadfFlyjLMTwHN") != "" {
				return false
			}
		default:
			// BSD options, without the "e" letter.
			if strings.Trim(a, "auxwfjlvrcThSmHx") != "" {
				return false
			}
		}
	}
	return true
}

// duShow reports whether du's arguments only size folders (du -sh DIR):
// options that read a list of files or patterns from a file (--files0-from,
// -X) are refused.
func duShow(args []string) bool {
	opts := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			opts = true
		case opts || !strings.HasPrefix(a, "-"):
		case a == "-d":
			i++
			if i >= len(args) || !isNumber(args[i]) {
				return false
			}
		case strings.HasPrefix(a, "--max-depth=") && isNumber(a[len("--max-depth="):]), strings.HasPrefix(a, "-d") && isNumber(a[2:]):
		case slices.Contains([]string{"--summarize", "--human-readable", "--total", "--apparent-size", "--bytes", "--si",
			"--one-file-system", "--all", "--count-links", "--dereference", "--separate-dirs", "--inodes", "--time"}, a):
		case strings.HasPrefix(a, "--"):
			return false
		default:
			if strings.Trim(a[1:], "shcakmbxlLDPSH0") != "" || len(a) < 2 {
				return false
			}
		}
	}
	return true
}

// dateShow reports whether date's arguments only print the date: a +FORMAT,
// UTC, ISO 8601 or RFC forms, or -d/--date with a date to show. Setting the
// date (-s, a bare date) and reading files (-f, -r) are refused.
func dateShow(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "+"):
		case slices.Contains([]string{"-u", "--utc", "--universal", "-R", "--rfc-email", "--rfc-2822", "-I", "--iso-8601", "--debug"}, a):
		case slices.Contains([]string{"-Idate", "-Ihours", "-Iminutes", "-Iseconds", "-Ins"}, a):
		case strings.HasPrefix(a, "--iso-8601=") || strings.HasPrefix(a, "--rfc-3339="):
		case a == "-d" || a == "--date":
			i++
			if i >= len(args) {
				return false
			}
		case strings.HasPrefix(a, "--date="):
		case len(a) > 2 && strings.HasPrefix(a, "-d") && !strings.HasPrefix(a, "--"):
			// -dtomorrow
		default:
			return false
		}
	}
	return true
}

// gitSafeOpts are the git status, log, diff and show options a spoken yes
// may confirm: formatting and selecting, nothing that writes, reads files
// outside the repository or runs a program.
var gitSafeOpts = []string{"-s", "--short", "-b", "--branch", "--porcelain", "--long", "-v", "--verbose", "-u", "--untracked-files",
	"--ignored", "--oneline", "--stat", "--shortstat", "--numstat", "--name-only", "--name-status", "--graph", "--decorate",
	"--no-decorate", "--all", "-p", "--patch", "--no-patch", "--cached", "--staged", "--abbrev-commit", "--reverse",
	"--first-parent", "--no-merges", "--merges", "--summary", "--word-diff", "--color", "--no-color", "--no-pager",
	"--format", "--pretty", "--since", "--until", "--after", "--before", "--author", "--committer", "--grep", "--date",
	"--max-count", "-n", "-U", "--unified", "--ignore-all-space", "-w", "--relative-date", "--follow", "--quiet",
	"--exit-code", "--check", "--compact-summary", "--dirstat", "--branches", "--tags", "--remotes"}

// gitShow reports whether a git command only shows the repository: status,
// log, diff or show, with options from gitSafeOpts. git diff outside a
// repository compares any two files (as --no-index), so it may name at most
// one revision or path.
func gitShow(args []string) bool {
	if len(args) == 0 || !slices.Contains([]string{"status", "log", "diff", "show"}, args[0]) {
		return false
	}
	positional, dashdash := 0, false
	for _, a := range args[1:] {
		switch {
		case dashdash || !strings.HasPrefix(a, "-") || a == "-":
			positional++
			continue
		case a == "--":
			dashdash = true
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		if slices.Contains(gitSafeOpts, name) || isNumber(a[1:]) {
			continue // -5: the last five commits
		}
		if len(a) > 2 && (a[1] == 'n' || a[1] == 'U') && isNumber(a[2:]) {
			continue // -n5, -U3
		}
		return false
	}
	return args[0] != "diff" || positional <= 1
}

// plainWord reports whether s is a list of plain words such as "pid,comm"
// or "-%cpu".
func plainWord(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return !plainRune(r) }) < 0
}

// ipShow reports whether ip's arguments only show addresses, links, routes
// or neighbours.
func ipShow(args []string) bool {
	var words []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			if !slices.Contains([]string{"-brief", "-br", "-4", "-6", "-c", "-color", "-j", "-json", "-p", "-pretty", "-s", "-stats"}, a) {
				return false
			}
			continue
		}
		words = append(words, a)
	}
	if len(words) == 0 || !slices.Contains([]string{"a", "addr", "address", "l", "link", "r", "route", "n", "neigh", "neighbour"}, words[0]) {
		return false
	}
	switch len(words) {
	case 1:
		return true
	case 2:
		return words[1] == "show" || words[1] == "list"
	}
	return (words[1] == "show" || words[1] == "list") && len(words) <= 4 && !slices.ContainsFunc(words[2:], func(w string) bool {
		return slices.Contains([]string{"add", "del", "delete", "set", "flush", "change", "replace", "append"}, w)
	})
}

// curlGet reports whether a curl command is one plain GET of an https
// address with no query, fragment or credentials (so no data rides along in
// it, as for ADR-0073), with only quiet, follow and fail options.
func curlGet(args []string) bool {
	urls := 0
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			if !slices.Contains([]string{"--silent", "--show-error", "--location", "--fail", "--head", "--ipv4", "--ipv6"}, a) {
				return false
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			if len(a) < 2 || strings.Trim(a[1:], "sSLfI46") != "" {
				return false
			}
			continue
		}
		u, err := url.Parse(a)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(a, "?") {
			return false
		}
		urls++
	}
	return urls == 1
}

func isNumber(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// isUpperWords reports whether s is a nvidia-smi -d section list such as
// "MEMORY,UTILIZATION".
func isUpperWords(s string) bool {
	return s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_,") == ""
}

// hiddenRune reports whether r would not show as itself in a confirmation:
// control characters (new line, carriage return, tab, escape), format
// characters (zero-width characters, bidi overrides and isolates, the byte
// order mark), line and paragraph separators, and invalid UTF-8.
func hiddenRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// ansiC writes s as a bash $'...' string: printable characters as they are,
// everything hiddenRune matches as an escape (\n, \e, \u202e, \xff).
func ansiC(s string) string {
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			fmt.Fprintf(&b, "\\x%02x", s[i])
			i++
			continue
		}
		i += n
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0x1b:
			b.WriteString(`\e`)
		default:
			switch {
			case r < 0x80 && hiddenRune(r):
				fmt.Fprintf(&b, "\\x%02x", r)
			case r <= 0xffff && hiddenRune(r):
				fmt.Fprintf(&b, "\\u%04x", r)
			case hiddenRune(r):
				fmt.Fprintf(&b, "\\U%08x", r)
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteString("'")
	return b.String()
}

// plainRune reports whether r needs no quoting in a POSIX shell.
func plainRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=,+@%^", r)
}

// nvidiaQuery reports whether a nvidia-smi argument only lists or queries.
func nvidiaQuery(a string) bool {
	return a == "-L" || a == "-q" || a == "--list-gpus" || a == "--query" || strings.HasPrefix(a, "--query-gpu=") ||
		strings.HasPrefix(a, "--format=") || a == "-d" || a == "-i" || isNumber(a) || isUpperWords(a)
}
