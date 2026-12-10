package commands

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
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
// the way a POSIX shell would need them.
func (c Command) Line() string {
	if c.Shell != "" {
		return c.Shell
	}
	parts := make([]string, len(c.Argv))
	for i, a := range c.Argv {
		parts[i] = quote(a)
	}
	return strings.Join(parts, " ")
}

// quote single-quotes a for a POSIX shell when it is empty or holds anything
// but plain characters.
func quote(a string) string {
	if a == "" {
		return "''"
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
		"ruby", "node", "php", "lua", "osascript", "crontab", "at", "batch", "systemd-run", "flock", "stdbuf", "busybox", "make")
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
	case "find":
		for _, a := range args {
			if slices.Contains([]string{"-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"}, a) {
				return "it deletes files, writes files or runs other programs (find " + a + ")"
			}
		}
	case "sed":
		for _, a := range args {
			if a == "-i" || strings.HasPrefix(a, "--in-place") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i")) {
				return "it edits files in place (sed -i)"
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

// curlOut are curl options that write to a file or read one.
var curlOut = []string{"-o", "--output", "-O", "--remote-name", "--remote-name-all", "--output-dir", "-D", "--dump-header",
	"-c", "--cookie-jar", "--trace", "--trace-ascii", "--libcurl", "--stderr", "-K", "--config", "--create-dirs"}

// curlSend are curl options that send data or change the method.
var curlSend = []string{"-T", "--upload-file", "-d", "-F", "-X", "--request", "--json", "-u", "--user", "-H", "--header", "-b", "--cookie", "-e", "--referer"}

// curlRisk says why a curl command writes a file or sends data, or "".
func curlRisk(args []string) string {
	for _, a := range args {
		if slices.Contains(curlOut, a) || strings.HasPrefix(a, "--output") {
			return "it writes to a file (curl " + a + ")"
		}
		if slices.Contains(curlSend, a) || strings.HasPrefix(a, "--data") || strings.HasPrefix(a, "--form") || strings.HasPrefix(a, "--upload") {
			return "it sends data (curl " + a + ")"
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' {
			// Joined short options, such as -sSo or -sd.
			for _, r := range a[1:] {
				switch r {
				case 'o', 'O', 'D', 'c', 'K':
					return "it writes to a file (curl " + a + ")"
				case 'T', 'd', 'F', 'X', 'u', 'H', 'b', 'e':
					return "it sends data (curl " + a + ")"
				}
			}
		}
	}
	return ""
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
	case "uptime", "whoami", "id", "uname", "nproc", "free", "df", "du", "lsblk", "lscpu", "lsusb", "lspci", "lsmem",
		"sensors", "w", "who", "users", "groups", "pwd", "ps", "ls", "echo", "which", "locale", "vmstat", "iostat":
		return true
	case "hostname":
		return flagsOnly("-f", "-s", "-d", "-i", "-I", "-A", "--fqdn", "--short", "--domain", "--ip-address", "--all-ip-addresses")
	case "date":
		for _, a := range args {
			if a == "-s" || strings.HasPrefix(a, "--set") || (!strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+")) {
				return false
			}
		}
		return true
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
		return len(args) > 0 && slices.Contains([]string{"status", "log", "diff", "show"}, args[0])
	case "curl":
		return curlGet(args)
	}
	return false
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

// plainRune reports whether r needs no quoting in a POSIX shell.
func plainRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=,+@%^", r)
}

// nvidiaQuery reports whether a nvidia-smi argument only lists or queries.
func nvidiaQuery(a string) bool {
	return a == "-L" || a == "-q" || a == "--list-gpus" || a == "--query" || strings.HasPrefix(a, "--query-gpu=") ||
		strings.HasPrefix(a, "--format=") || a == "-d" || a == "-i" || isNumber(a) || isUpperWords(a)
}
