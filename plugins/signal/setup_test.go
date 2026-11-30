package main

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/skip2/go-qrcode"

	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The shipped manifest asks for signal-cli the way the install flow expects:
// a pinned official build, and a setup step that is this program.
func TestManifestRequiresAPinnedSignalCLIAndHasASetupStep(t *testing.T) {
	man, _, err := manifest.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Requires) != 1 || man.Requires[0].Name != "signal-cli" {
		t.Fatalf("requires = %+v", man.Requires)
	}
	r := man.Requires[0]
	src, ok := r.SourceFor("linux", "amd64")
	if !ok || !strings.HasPrefix(src.URL, "https://github.com/AsamK/signal-cli/releases/download/v") || src.ResolvedFormat() != "tar.gz" || src.Binary != "signal-cli" {
		t.Errorf("linux source = %+v %v", src, ok)
	}
	if len(src.SHA256) != 64 {
		t.Errorf("sha256 = %q", src.SHA256)
	}
	re := regexp.MustCompile(r.Check.VersionRegex)
	if m := re.FindStringSubmatch("signal-cli 0.14.10\n"); m == nil || m[1] != "0.14.10" {
		t.Errorf("the version regex does not read signal-cli's own output: %v", m)
	}
	if len(man.Setup.Command) != 2 || man.Setup.Command[0] != man.Run.Command[0] || man.Setup.Command[1] != "setup" {
		t.Errorf("setup command = %v, run command = %v", man.Setup.Command, man.Run.Command)
	}
}

// The setup tests run a fake signal-cli, a shell script. It never talks to
// Signal, never prints a real number (fixtures use +1555010xxxx), and only
// writes inside the folder it is given with --config. The real signal-cli is
// never started.

const fakeLinkScript = `#!/bin/sh
cfg=$2
shift 2
acct=""
if [ "$1" = "-a" ]; then acct=$2; shift 2; fi
echo "$cfg|$acct|$*" >> "$FAKE_LOG"
case "$1" in
listAccounts)
  [ -f "$cfg/account" ] && echo "Number: $(cat "$cfg/account")"
  ;;
link)
  echo "sgnl://linkdevice?uuid=one-time-secret&pub_key=abc%2Bdef"
  [ -n "$FAKE_NO_SCAN" ] && exec sleep 30
  if [ -n "$FAKE_LINK_FAIL" ]; then echo "Link request error: Connection closed!" >&2; exit 1; fi
  mkdir -p "$cfg"
  echo "+15550100123" > "$cfg/account"
  echo "Associated with: +15550100123"
  ;;
sendSyncRequest)
  [ -n "$FAKE_SYNC_FAIL" ] && { echo "sync is not possible" >&2; exit 1; }
  ;;
receive)
  echo '{"envelope":{"dataMessage":{"message":"private text that must never be shown"}}}'
  ;;
listContacts)
  [ -n "$FAKE_NO_CONTACTS" ] && exit 0
  echo "Number: +15550100456 Name: Kate Park"
  echo "Number: +15550100789 Name: Noah"
  ;;
esac
`

type fakeCLI struct {
	t    *testing.T
	exe  string
	log  string
	home string
}

func newFakeCLI(t *testing.T) *fakeCLI {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake signal-cli is a shell script")
	}
	d := t.TempDir()
	f := &fakeCLI{t: t, exe: filepath.Join(d, "signal-cli"), log: filepath.Join(d, "log"), home: t.TempDir()}
	if err := os.WriteFile(f.exe, []byte(fakeLinkScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", f.log)
	for _, k := range []string{"FAKE_NO_SCAN", "FAKE_LINK_FAIL", "FAKE_SYNC_FAIL", "FAKE_NO_CONTACTS", "FOOTMAN_PLUGIN_DATA", "SIGNAL_CLI_DATA_DIR", "SIGNAL_CLI_PATH"} {
		t.Setenv(k, "")
	}
	return f
}

func (f *fakeCLI) calls() []string {
	b, _ := os.ReadFile(f.log)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *fakeCLI) called(sub string) bool {
	for _, c := range f.calls() {
		if parts := strings.SplitN(c, "|", 3); len(parts) == 3 && strings.HasPrefix(parts[2], sub) {
			return true
		}
	}
	return false
}

func (f *fakeCLI) config(dir, input string) (*setupConfig, *bytes.Buffer) {
	var out bytes.Buffer
	return &setupConfig{
		CLI: f.exe, DataDir: dir, Name: linkedDeviceName, Home: f.home,
		LinkWait: 20 * time.Second, Sync: time.Second,
		In: bufio.NewReader(strings.NewReader(input)), Out: &out,
	}, &out
}

func TestSetupLinksAndSyncs(t *testing.T) {
	f := newFakeCLI(t)
	dir := filepath.Join(t.TempDir(), "signal-cli")
	c, out := f.config(dir, "")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	text := out.String()
	for _, want := range []string{
		"On your phone: Signal -> Settings -> Linked devices -> Link new device, then scan this",
		"Waiting for you to scan it",
		"Asking your phone to share your contacts",
		"Found 2 contacts.",
		"Linked as +1********23.",
		"\x1b[38;5;", "\u2580", // the QR code
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	for _, never := range []string{"+15550100123", "one-time-secret", "sgnl://", "private text", "Kate"} {
		if strings.Contains(text, never) {
			t.Errorf("output shows %q, which it must not:\n%s", never, text)
		}
	}
	if !f.called("link -n Footman") || !f.called("sendSyncRequest") || !f.called("receive --timeout 1") || !f.called("listContacts") {
		t.Errorf("signal-cli calls = %q", f.calls())
	}
	for _, call := range f.calls() {
		if !strings.HasPrefix(call, dir+"|") {
			t.Errorf("signal-cli was pointed somewhere else: %s", call)
		}
		if strings.Contains(call, "|link") && strings.Contains(call, "-a") {
			t.Errorf("link was given an account: %s", call)
		}
	}
	for _, call := range f.calls() {
		parts := strings.SplitN(call, "|", 3)
		if (strings.HasPrefix(parts[2], "sendSyncRequest") || strings.HasPrefix(parts[2], "listContacts")) && parts[1] != "+15550100123" {
			t.Errorf("sync call without the linked account: %s", call)
		}
	}
}

func TestSetupWhenAlreadyLinked(t *testing.T) {
	f := newFakeCLI(t)
	dir := filepath.Join(t.TempDir(), "signal-cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "account"), []byte("+15550100123"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Enter (no) leaves everything as it is.
	c, out := f.config(dir, "\n")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustHave(t, out.String(), "Signal is already linked as +1********23.", "Link it again", "[y/N]", "Nothing to do.")
	if f.called("link") {
		t.Error("it linked again although the answer was no")
	}

	// Yes links again: the old link is set aside, then dropped.
	if err := os.WriteFile(filepath.Join(dir, "old-keys"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, out = f.config(dir, "y\n")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustHave(t, out.String(), "Linked as +1********23.")
	if _, err := os.Stat(filepath.Join(dir, "old-keys")); err == nil {
		t.Error("the old link's files are still in the live folder")
	}
	if _, err := os.Stat(dir + ".previous"); err == nil {
		t.Error("the set-aside copy was not cleaned up after a good link")
	}
	if _, err := os.Stat(filepath.Join(dir, "account")); err != nil {
		t.Errorf("the new link is missing: %v", err)
	}

	// --relink does not ask.
	c, out = f.config(dir, "")
	c.Relink = true
	if err := c.run(context.Background()); err != nil || strings.Contains(out.String(), "[y/N]") {
		t.Errorf("--relink: %v\n%s", err, out)
	}
}

func TestSetupFailedRelinkPutsTheOldLinkBack(t *testing.T) {
	f := newFakeCLI(t)
	dir := filepath.Join(t.TempDir(), "signal-cli")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "account"), []byte("+15550100123"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "keys"), []byte("precious"), 0o600)
	t.Setenv("FAKE_LINK_FAIL", "1")

	c, out := f.config(dir, "y\n")
	err := c.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Connection closed") || !strings.Contains(err.Error(), "footman plugin setup signal") {
		t.Fatalf("error = %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keys")); string(b) != "precious" {
		t.Error("the old link was lost when the new one failed")
	}
	if _, err := os.Stat(dir + ".previous"); err == nil {
		t.Error("the set-aside folder was left behind")
	}
	if strings.Contains(out.String(), "Linked as") {
		t.Error("it claimed success")
	}
}

func TestSetupTimesOutWhenNobodyScans(t *testing.T) {
	f := newFakeCLI(t)
	t.Setenv("FAKE_NO_SCAN", "1")
	c, out := f.config(filepath.Join(t.TempDir(), "signal-cli"), "")
	c.LinkWait = 400 * time.Millisecond
	start := time.Now()
	err := c.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "was not scanned") {
		t.Fatalf("error = %v\n%s", err, out)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("it did not stop at the time limit")
	}
	mustHave(t, out.String(), "Waiting for you to scan it")
}

func TestSetupSyncProblemsAreNotFatal(t *testing.T) {
	f := newFakeCLI(t)
	t.Setenv("FAKE_SYNC_FAIL", "1")
	t.Setenv("FAKE_NO_CONTACTS", "1")
	c, out := f.config(filepath.Join(t.TempDir(), "signal-cli"), "")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustHave(t, out.String(), "That did not work", "sync is not possible", "No contacts have arrived yet", "Linked as +1********23.")
}

func TestSetupWithoutSignalCLI(t *testing.T) {
	f := newFakeCLI(t)
	c, _ := f.config(filepath.Join(t.TempDir(), "x"), "")
	c.CLI = filepath.Join(t.TempDir(), "nope")
	err := c.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "footman plugin install signal") {
		t.Errorf("error = %v", err)
	}
}

func TestSetupThroughTheCommand(t *testing.T) {
	f := newFakeCLI(t)
	dir := filepath.Join(t.TempDir(), "signal-cli")
	var out, errOut bytes.Buffer
	err := run(context.Background(), []string{"setup", "--signal-cli", f.exe, "--data-dir", dir, "--sync-time", "1s", "--name", "Footman"}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("%v\n%s%s", err, &out, &errOut)
	}
	mustHave(t, out.String(), "Linked as +1********23.")
	if err := run(context.Background(), []string{"setup", "--nope"}, strings.NewReader(""), &out, &errOut); err == nil {
		t.Error("a bad flag was accepted")
	}
}

func TestSetupUsesThePluginsOwnFolder(t *testing.T) {
	f := newFakeCLI(t)
	pluginData := t.TempDir()
	t.Setenv("FOOTMAN_PLUGIN_DATA", pluginData)
	c, out := f.config("", "")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	own := filepath.Join(pluginData, "signal-cli")
	if _, err := os.Stat(filepath.Join(own, "account")); err != nil {
		t.Errorf("not linked into the plugin's own folder: %v", err)
	}
	for _, call := range f.calls() {
		if !strings.HasPrefix(call, own+"|") {
			t.Errorf("call outside the plugin's folder: %s", call)
		}
	}
	// And an account kept in the usual place by an older version is found,
	// and a new link goes to the plugin's own folder.
	f2 := newFakeCLI(t)
	t.Setenv("FOOTMAN_PLUGIN_DATA", t.TempDir())
	legacy := defaultDataDir(f2.home)
	_ = os.MkdirAll(filepath.Join(legacy, "data"), 0o700)
	_ = os.WriteFile(filepath.Join(legacy, "data", "accounts.json"), []byte("{}"), 0o600)
	_ = os.WriteFile(filepath.Join(legacy, "account"), []byte("+15550100123"), 0o600)
	c, out = f2.config("", "n\n")
	if err := c.run(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustHave(t, out.String(), "already linked as +1********23")
}

func TestResolveDataDir(t *testing.T) {
	home := t.TempDir()
	legacy := defaultDataDir(home)
	own := filepath.Join(t.TempDir(), "signal-cli")
	if got := resolveDataDir("/custom", own, home); got != "/custom" {
		t.Errorf("explicit = %s", got)
	}
	if got := resolveDataDir("", own, home); got != own {
		t.Errorf("nothing anywhere = %s, want the plugin's own folder", got)
	}
	if got := resolveDataDir("", "", home); got != legacy {
		t.Errorf("no plugin folder = %s", got)
	}
	_ = os.MkdirAll(filepath.Join(legacy, "data"), 0o700)
	_ = os.WriteFile(filepath.Join(legacy, "data", "accounts.json"), []byte("{}"), 0o600)
	if got := resolveDataDir("", own, home); got != legacy {
		t.Errorf("an account in the usual place = %s, want it used", got)
	}
	_ = os.MkdirAll(own, 0o700)
	if got := resolveDataDir("", own, home); got != own {
		t.Errorf("the plugin's own folder exists = %s, want it to win", got)
	}
	if got := resolveDataDir("", "", ""); got != "" {
		t.Errorf("no home = %q", got)
	}
}

func TestMaskNumberAndParse(t *testing.T) {
	for in, want := range map[string]string{
		"+15550100123":   "+1********23",
		"+447700900123":  "+4*********23",
		"+1234":          "+****",
		"+12345":         "+1**45",
		"":               "+",
		"+1555010012345": "+1**********45",
	} {
		if got := maskNumber(in); got != want {
			t.Errorf("maskNumber(%q) = %q, want %q", in, got, want)
		}
	}
	got := parseNumbers([]byte("Number: +15550100123\n  Number: +15550100456 \nName: x\nNumber: junk\n"))
	if len(got) != 2 || got[0] != "+15550100123" || got[1] != "+15550100456" {
		t.Errorf("parseNumbers = %v", got)
	}
}

var ansi = regexp.MustCompile(`\x1b\[38;5;(\d+);48;5;(\d+)m\x{2580}`)

// TestRenderQRDrawsEveryModule decodes the drawn text back into modules and
// compares them with the QR code the library made.
func TestRenderQRDrawsEveryModule(t *testing.T) {
	const uri = "sgnl://linkdevice?uuid=0123456789abcdef&pub_key=Bq1%2Fpublickey"
	text, err := renderQR(uri)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := qrcode.New(uri, qrcode.Medium)
	bm := q.Bitmap()
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if want := (len(bm) + 1) / 2; len(lines) != want {
		t.Fatalf("%d lines, want %d", len(lines), want)
	}
	for row, l := range lines {
		cells := ansi.FindAllStringSubmatch(l, -1)
		if len(cells) != len(bm) {
			t.Fatalf("line %d has %d cells, want %d", row, len(cells), len(bm))
		}
		for x, c := range cells {
			top, bottom := c[1] == "0", c[2] == "0"
			if top != bm[2*row][x] {
				t.Fatalf("module (%d,%d) differs", 2*row, x)
			}
			wantBottom := 2*row+1 < len(bm) && bm[2*row+1][x]
			if bottom != wantBottom {
				t.Fatalf("module (%d,%d) differs", 2*row+1, x)
			}
		}
	}
	// A white quiet zone surrounds the code, so a phone can find its edges.
	if !strings.Contains(lines[0], "48;5;15m") || bm[0][0] {
		t.Error("the first row is not quiet-zone white")
	}
}

func mustHave(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("output lacks %q:\n%s", w, s)
		}
	}
}
