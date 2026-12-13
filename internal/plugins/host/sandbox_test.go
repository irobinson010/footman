package host_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// noBwrap is a sandbox policy on a computer without bubblewrap.
func noBwrap(mode sandbox.Mode) *sandbox.Policy {
	return &sandbox.Policy{Mode: mode, Prober: sandbox.Prober{
		GOOS:     "linux",
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
	}}
}

func TestSandboxRequiredButMissingKeepsThePluginOut(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", nil, "")
	r.plugin("strict", nil, "[permissions]\nsandbox = \"always\"\n")
	r.plugin("loose", nil, "[permissions]\nsandbox = \"never\"\n")

	// always: nothing starts without the sandbox.
	h := r.host([]string{"fx"}, func(c *host.Config) { c.Sandbox = noBwrap(sandbox.Always) })
	if err := h.Load(context.Background()); err == nil || !strings.Contains(err.Error(), "plugin_host.sandbox is always") || !strings.Contains(err.Error(), "install bubblewrap") {
		t.Fatalf("Load = %v", err)
	}
	if len(h.Tools()) != 0 {
		t.Errorf("tools = %v", toolNames(h))
	}

	// auto: a plugin runs without it, and says so; one whose manifest
	// insists does not load, nor one that asks to run outside unless the
	// owner allowed it.
	h = r.host([]string{"fx", "strict", "loose"}, func(c *host.Config) {
		c.Sandbox = noBwrap(sandbox.Auto)
		c.Sandbox.Logf = r.logf
	})
	err := h.Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), `plugin "strict"`) || !strings.Contains(err.Error(), `add "loose" to plugin_host.unsandboxed`) {
		t.Fatalf("Load = %v", err)
	}
	st := h.Status()
	if len(st) != 1 || st[0].ID != "fx" || st[0].Sandboxed || !strings.Contains(st[0].Unsandboxed, "not installed") {
		t.Errorf("status = %+v", st)
	}
	if j := r.journal(); strings.Count(j, "running plugins without the sandbox") != 1 || !strings.Contains(j, "plugin fx: runs without the sandbox") {
		t.Errorf("journal:\n%s", j)
	}

	// The owner's exemption lets the plugin that asks for it run.
	h = r.host([]string{"loose"}, func(c *host.Config) {
		c.Sandbox = noBwrap(sandbox.Always)
		c.Sandbox.Unsandboxed = []string{"loose"}
	})
	r.load(h)
	if res, err := run(t, h, "loose__echo", `{"text":"hi"}`); err != nil || res.Text != "echo: hi" {
		t.Errorf("echo = %+v, %v", res, err)
	}
}

// TestSandboxedPluginSpeaksMCP runs the fixture in bubblewrap: the whole
// MCP exchange, the tool list, calls and the stop go through it. Skipped
// where bubblewrap does not work.
func TestSandboxedPluginSpeaksMCP(t *testing.T) {
	if st := (sandbox.Prober{}).Probe(context.Background()); !st.OK {
		t.Skipf("no working bubblewrap here: %s", st.Problem)
	}
	r := newRig(t)
	dir := r.plugin("fx", nil, "")
	h := r.host([]string{"fx"}, func(c *host.Config) {
		c.Sandbox = &sandbox.Policy{Mode: sandbox.Always, Home: t.TempDir(), Protect: []string{r.state}, Logf: r.logf}
	})
	r.load(h)
	if st := h.Status(); len(st) != 1 || !st[0].Sandboxed {
		t.Fatalf("status = %+v", st)
	}
	res, err := run(t, h, "fx__env", `{"name":"FOOTMAN_SANDBOX"}`)
	if err != nil || res.Text != "bwrap" {
		t.Errorf("FOOTMAN_SANDBOX = %+v, %v", res, err)
	}
	res, err = run(t, h, "fx__pid", `{}`)
	if pid, perr := strconv.Atoi(res.Text); err != nil || perr != nil || pid > 10 {
		t.Errorf("pid = %+v, %v: not in its own process namespace", res, err)
	}
	res, err = run(t, h, "fx__cwd", `{}`)
	if err != nil || res.Text != dir {
		t.Errorf("cwd = %+v, %v; want %s", res, err, dir)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if running(h, "fx") {
		t.Error("still running after Close")
	}
}
