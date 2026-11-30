package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

// The setup step (ADR-0056): `signal-plugin setup`. `footman plugin install
// signal` runs it in the user's terminal after signal-cli is in place. It
// links signal-cli to the phone, which is the one thing that cannot be done
// without the user.

const linkedDeviceName = "Footman"

// setupConfig is what the setup step works with.
type setupConfig struct {
	CLI      string        // signal-cli, a path or a name on PATH
	DataDir  string        // --data-dir; empty picks the usual folder
	Name     string        // the device name shown in Signal
	Relink   bool          // link again without asking
	LinkWait time.Duration // how long to wait for the phone
	Sync     time.Duration // how long to listen for the contact list
	Home     string        // the user's real home folder; empty asks the system
	In       *bufio.Reader
	Out      io.Writer
}

// runSetup is `signal-plugin setup`.
func runSetup(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("signal-plugin setup", flag.ContinueOnError)
	fs.SetOutput(errOut)
	c := setupConfig{Out: out}
	fs.StringVar(&c.CLI, "signal-cli", envOr("SIGNAL_CLI_PATH", "signal-cli"), "the signal-cli program")
	fs.StringVar(&c.DataDir, "data-dir", envOr("SIGNAL_CLI_DATA_DIR", ""), "signal-cli's data folder")
	fs.StringVar(&c.Name, "name", linkedDeviceName, "the name this device shows in Signal")
	fs.BoolVar(&c.Relink, "relink", false, "link again without asking")
	fs.DurationVar(&c.LinkWait, "link-timeout", 5*time.Minute, "how long to wait for you to scan the code")
	fs.DurationVar(&c.Sync, "sync-time", 15*time.Second, "how long to listen for your contacts after linking")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c.In = bufio.NewReader(in)
	return c.run(ctx)
}

func (c *setupConfig) say(format string, args ...any) {
	_, _ = fmt.Fprintf(c.Out, format, args...)
}

func (c *setupConfig) run(ctx context.Context) error {
	home := c.Home
	if u, err := user.Current(); err == nil && home == "" {
		home = u.HomeDir
	}
	cl := newCLI(cliConfig{Path: c.CLI, Fallbacks: homeFallbacks(home)}, nil)
	exe, err := cl.resolvePath()
	if err != nil {
		return fmt.Errorf("signal-cli was not found. Run `footman plugin install signal`, which fetches it")
	}
	own := ownDataDir(os.Getenv("FOOTMAN_PLUGIN_DATA"))
	dir := resolveDataDir(c.DataDir, own, home)
	if dir == "" {
		return errors.New("cannot work out where to keep Signal's data; pass --data-dir")
	}

	accounts, err := listAccounts(ctx, exe, dir)
	if err != nil {
		return err
	}
	target := dir
	if len(accounts) > 0 {
		c.say("Signal is already linked as %s.\n", maskNumber(accounts[0]))
		again := c.Relink
		if !again {
			again, err = c.confirm("Link it again, to a different phone or after unlinking Footman on the phone?", false)
			if err != nil {
				return err
			}
		}
		if !again {
			c.say("Nothing to do.\n")
			return nil
		}
		// A new link goes in the plugin's own folder when there is one.
		if c.DataDir == "" && own != "" {
			target = own
		}
	}

	number, err := c.link(ctx, exe, target)
	if err != nil {
		return err
	}
	c.sync(ctx, exe, target, number)
	c.say("\nLinked as %s.\n", maskNumber(number))
	return nil
}

func homeFallbacks(home string) []string {
	if home == "" {
		return nil
	}
	return []string{filepath.Join(home, ".local", "bin", "signal-cli")}
}

// confirm asks a yes/no question; Enter takes def.
func (c *setupConfig) confirm(q string, def bool) (bool, error) {
	suffix := " [y/N] "
	if def {
		suffix = " [Y/n] "
	}
	for {
		c.say("%s%s", q, suffix)
		line, err := c.In.ReadString('\n')
		if err != nil && line == "" {
			return false, errors.New("no answer. Run `footman plugin setup signal` in a terminal to try again")
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		case "":
			return def, nil
		}
		c.say("Please answer y or n.\n")
	}
}

// ownDataDir is where this plugin keeps signal-cli's data when the host
// gave it a private folder.
func ownDataDir(pluginData string) string {
	if pluginData == "" {
		return ""
	}
	return filepath.Join(pluginData, "signal-cli")
}

// resolveDataDir decides which folder holds signal-cli's data. An explicit
// choice wins. Otherwise the plugin's own folder is used, unless it does not
// exist yet and a signal-cli account already lives in the usual place, which
// is where plugin versions before the install flow kept it (ADR-0055).
func resolveDataDir(explicit, own, home string) string {
	if explicit != "" {
		return explicit
	}
	legacy := ""
	if home != "" {
		legacy = defaultDataDir(home)
	}
	switch {
	case own == "":
		return legacy
	case legacy == "" || exists(own):
		return own
	case exists(filepath.Join(legacy, "data", "accounts.json")):
		return legacy
	}
	return own
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// signalCLI runs signal-cli with its data folder and returns what it wrote.
func signalCLI(ctx context.Context, exe, dir string, args ...string) ([]byte, error) {
	full := append([]string{"--config", dir}, args...)
	cmd := exec.CommandContext(ctx, exe, full...) //nolint:gosec // the signal-cli the owner installed
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		t := &tailBuffer{}
		_, _ = t.Write(errb.Bytes())
		return out.Bytes(), fmt.Errorf("signal-cli %s: %w%s", args[0], err, suffixTail(t.String()))
	}
	return out.Bytes(), nil
}

func suffixTail(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// listAccounts returns the numbers signal-cli has linked in dir. A folder
// that does not exist has none.
func listAccounts(ctx context.Context, exe, dir string) ([]string, error) {
	if !exists(dir) {
		return nil, nil
	}
	out, err := signalCLI(ctx, exe, dir, "listAccounts")
	if err != nil {
		return nil, err
	}
	return parseNumbers(out), nil
}

// parseNumbers reads "Number: +15550100123" lines.
func parseNumbers(out []byte) []string {
	var nums []string
	for _, l := range strings.Split(string(out), "\n") {
		if n, ok := strings.CutPrefix(strings.TrimSpace(l), "Number:"); ok {
			if n = strings.TrimSpace(n); strings.HasPrefix(n, "+") {
				nums = append(nums, n)
			}
		}
	}
	return nums
}

// maskNumber keeps the plus sign, the first digit and the last two:
// +15550100123 becomes +1*******23.
func maskNumber(n string) string {
	d := strings.TrimPrefix(n, "+")
	if len(d) <= 4 {
		return "+" + strings.Repeat("*", len(d))
	}
	return "+" + d[:1] + strings.Repeat("*", len(d)-3) + d[len(d)-2:]
}

// link runs `signal-cli link`, shows its address as a QR code and waits for
// the phone. It returns the linked number. When a folder with an old link
// is in the way it is set aside and put back if linking fails.
func (c *setupConfig) link(ctx context.Context, exe, dir string) (string, error) {
	var aside string
	if hasEntries(dir) {
		aside = dir + ".previous"
		_ = os.RemoveAll(aside)
		if err := os.Rename(dir, aside); err != nil {
			return "", fmt.Errorf("could not set the old link aside: %w", err)
		}
	}
	restore := func() {
		if aside != "" {
			_ = os.RemoveAll(dir)
			_ = os.Rename(aside, dir)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		restore()
		return "", err
	}

	lctx, cancel := context.WithTimeout(ctx, c.LinkWait)
	defer cancel()
	cmd := exec.CommandContext(lctx, exe, "--config", dir, "link", "-n", c.Name) //nolint:gosec // the signal-cli the owner installed
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		restore()
		return "", err
	}
	errTail := &tailBuffer{}
	cmd.Stderr = errTail
	if err := cmd.Start(); err != nil {
		restore()
		return "", fmt.Errorf("could not start signal-cli: %w", err)
	}
	var number string
	shown := false
	var shownErr error
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "sgnl://") && !shown:
			shown = true
			shownErr = c.showCode(line)
		case strings.HasPrefix(line, "Associated with:"):
			number = strings.TrimSpace(strings.TrimPrefix(line, "Associated with:"))
		}
	}
	waitErr := cmd.Wait()
	switch {
	case waitErr == nil && number != "" && shownErr == nil:
		if aside != "" {
			_ = os.RemoveAll(aside)
		}
		return number, nil
	case waitErr == nil && number == "":
		// A signal-cli that did not say who it linked as: ask it.
		if nums, lerr := listAccounts(ctx, exe, dir); lerr == nil && len(nums) > 0 {
			if aside != "" {
				_ = os.RemoveAll(aside)
			}
			return nums[0], nil
		}
	}
	restore()
	switch {
	case shownErr != nil:
		return "", shownErr
	case errors.Is(lctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("the code was not scanned within %s, so linking stopped. Run `footman plugin setup signal` to try again", c.LinkWait.Round(time.Second))
	case ctx.Err() != nil:
		return "", ctx.Err()
	case !shown:
		return "", fmt.Errorf("signal-cli did not give a link code%s", suffixTail(errTail.String()))
	}
	return "", fmt.Errorf("linking did not finish%s. Run `footman plugin setup signal` to try again", suffixTail(errTail.String()))
}

func hasEntries(dir string) bool {
	ents, err := os.ReadDir(dir)
	return err == nil && len(ents) > 0
}

// showCode prints the instructions and the QR code for the link address.
func (c *setupConfig) showCode(uri string) error {
	qr, err := renderQR(uri)
	if err != nil {
		return fmt.Errorf("could not draw the QR code: %w", err)
	}
	c.say("\nOn your phone: Signal -> Settings -> Linked devices -> Link new device, then scan this:\n\n%s\n", qr)
	c.say("Waiting for you to scan it (the code stops working after a few minutes)...\n")
	return nil
}

// renderQR draws text as a QR code for a terminal: two rows of modules per
// line, in explicit black and white so it scans on dark and light themes.
// The quiet zone is part of it.
func renderQR(text string) (string, error) {
	q, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bm := q.Bitmap()
	colour := func(dark bool) int {
		if dark {
			return 0
		}
		return 15
	}
	var b strings.Builder
	for y := 0; y < len(bm); y += 2 {
		for x := range bm[y] {
			top := bm[y][x]
			bottom := y+1 < len(bm) && bm[y+1][x] // an odd last row is white padding
			fmt.Fprintf(&b, "\x1b[38;5;%d;48;5;%dm▀", colour(top), colour(bottom))
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String(), nil
}

// sync asks the phone for the contact list and lets signal-cli receive it,
// then says how many contacts there are. Nothing it receives is shown.
func (c *setupConfig) sync(ctx context.Context, exe, dir, number string) {
	c.say("Asking your phone to share your contacts...\n")
	if _, err := signalCLI(ctx, exe, dir, "-a", number, "sendSyncRequest"); err != nil {
		c.say("  That did not work (%v). The contacts will come on their own.\n", err)
	}
	secs := int(c.Sync.Seconds())
	if secs < 1 {
		secs = 1
	}
	rctx, cancel := context.WithTimeout(ctx, c.Sync+30*time.Second)
	defer cancel()
	if _, err := signalCLI(rctx, exe, dir, "-a", number, "receive", "--timeout", fmt.Sprint(secs)); err != nil {
		c.say("  Receiving did not finish (%v).\n", err)
	}
	out, err := signalCLI(ctx, exe, dir, "-a", number, "listContacts")
	if err != nil {
		c.say("  Could not read your contacts (%v).\n", err)
		return
	}
	n := 0
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "Number:") {
			n++
		}
	}
	if n == 0 {
		c.say("  No contacts have arrived yet. Open Signal on your phone for a moment; they arrive by themselves.\n")
		return
	}
	c.say("  Found %d contacts.\n", n)
}
