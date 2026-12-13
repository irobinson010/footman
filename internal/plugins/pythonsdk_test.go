package plugins_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
)

// TestPythonSDKExamplePluginThroughTheRealHost starts sdk/python/examples/hello
// through the plugin host, so the Python helper and the core stay compatible:
// the handshake, the tool levels from the manifest, settings, footman/confirm
// and footman/notify. It is skipped when python3 or the mcp package is not
// there, so `go test ./...` needs no Python.
func TestPythonSDKExamplePluginThroughTheRealHost(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	sdk, err := filepath.Abs("../../sdk/python")
	if err != nil {
		t.Fatal(err)
	}
	pyPath := "PYTHONPATH=" + filepath.Join(sdk, "src")
	probe := exec.Command(py, "-c", "import footman_plugin")
	probe.Env = append(os.Environ(), pyPath)
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("the mcp package is not installed for python3 (pip install ./sdk/python): %s", strings.TrimSpace(string(out)))
	}

	dev := t.TempDir()
	dir := filepath.Join(dev, "hello-py")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"footman.toml", "hello_plugin.py"} {
		b, err := os.ReadFile(filepath.Join(sdk, "examples", "hello", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var notices []host.Notice
	var questions []host.ConfirmRequest
	h, err := host.New(host.Config{
		DevDir: dev, Enabled: []string{"hello-py"}, StateDir: t.TempDir(), CoreVersion: "0.1.0",
		ExtraEnv: []string{pyPath, "FOOTMAN_CONFIG_NAME=Ann", "PYTHONDONTWRITEBYTECODE=1"},
		Logf:     t.Logf,
		// Approved as `footman plugin install` leaves it; a development plugin
		// would otherwise never be below act (ADR-0058).
		Approve: func(string, string, []byte) error { return nil },
		Confirm: func(_ context.Context, r host.ConfirmRequest) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			questions = append(questions, r)
			return true, nil
		},
		Announce: func(n host.Notice) {
			mu.Lock()
			defer mu.Unlock()
			notices = append(notices, n)
		},
		StartTimeout: 30 * time.Second, CallTimeout: 30 * time.Second, StopGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	byName := map[string]plugins.Tool{}
	for _, tl := range h.Tools() {
		byName[tl.Spec().Name] = tl
	}
	call := func(name, args string) string {
		t.Helper()
		tl, ok := byName["hello-py__"+name]
		if !ok {
			t.Fatalf("no tool %q in the host's tools", name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := tl.Run(ctx, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Text
	}

	// The levels are the manifest's, which the Python code declares too.
	if got := byName["hello-py__greet"].Spec().Permission; got != plugins.Read {
		t.Errorf("greet is %v, want read", got)
	}
	if got := byName["hello-py__send_card"].Spec().Permission; got != plugins.Outward {
		t.Errorf("send_card is %v, want outward", got)
	}

	if got := call("greet", `{}`); !strings.Contains(got, "Hello, Ann!") {
		t.Errorf("greet with the setting: %q", got)
	}
	if got := call("greet", `{"name":"Bo"}`); !strings.Contains(got, "Hello, Bo!") {
		t.Errorf("greet with a name: %q", got)
	}
	if got := call("send_card", `{"to":"Kate"}`); !strings.Contains(got, "Card sent to Kate.") {
		t.Errorf("send_card: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(questions) != 1 || questions[0].Question != "Send a card to Kate?" {
		t.Errorf("confirmations: %+v", questions)
	}
	if len(notices) != 1 || notices[0].Text != "Card sent to Kate" {
		t.Errorf("notices: %+v", notices)
	}
}
