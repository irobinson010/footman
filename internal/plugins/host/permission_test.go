package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

func TestMapPermission(t *testing.T) {
	yes, no := json.RawMessage(`true`), json.RawMessage(`false`)
	ann := func(ro, de, ow json.RawMessage) json.RawMessage {
		var parts []string
		for k, v := range map[string]json.RawMessage{"readOnlyHint": ro, "destructiveHint": de, "openWorldHint": ow} {
			if v != nil {
				parts = append(parts, fmt.Sprintf("%q:%s", k, v))
			}
		}
		return json.RawMessage("{" + strings.Join(parts, ",") + "}")
	}
	for _, tc := range []struct {
		name   string
		in     host.MapInput
		want   plugins.Permission
		source string
	}{
		{"nothing at all is act", host.MapInput{Approved: true}, plugins.Act, host.SourceDefault},
		{"nothing at all, not approved", host.MapInput{}, plugins.Act, host.SourceDefault},
		{"manifest read, approved", host.MapInput{Declared: plugins.Read, Approved: true}, plugins.Read, host.SourceManifest},
		{"manifest read, not approved is floored at act", host.MapInput{Declared: plugins.Read}, plugins.Act, host.SourceManifest},
		{"manifest outward, not approved stays outward", host.MapInput{Declared: plugins.Outward}, plugins.Outward, host.SourceManifest},
		{"manifest destructive, not approved stays destructive", host.MapInput{Declared: plugins.Destructive}, plugins.Destructive, host.SourceManifest},
		{"manifest beats override and annotations",
			host.MapInput{Declared: plugins.Outward, Override: plugins.Read, Annotations: ann(yes, nil, nil), Approved: true}, plugins.Outward, host.SourceManifest},
		{"override beats annotations",
			host.MapInput{Override: plugins.Act, Annotations: ann(yes, nil, nil), Approved: true}, plugins.Act, host.SourceOverride},
		{"override read, not approved is floored", host.MapInput{Override: plugins.Read}, plugins.Act, host.SourceOverride},
		{"readOnlyHint, approved", host.MapInput{Annotations: ann(yes, nil, nil), Approved: true}, plugins.Read, host.SourceAnnotation},
		{"readOnlyHint, not approved is floored", host.MapInput{Annotations: ann(yes, nil, nil)}, plugins.Act, host.SourceAnnotation},
		{"readOnlyHint false is nothing", host.MapInput{Annotations: ann(no, nil, nil), Approved: true}, plugins.Act, host.SourceDefault},
		{"destructiveHint", host.MapInput{Annotations: ann(nil, yes, nil), Approved: true}, plugins.Destructive, host.SourceAnnotation},
		{"destructive wins over readOnly", host.MapInput{Annotations: ann(yes, yes, nil), Approved: true}, plugins.Destructive, host.SourceAnnotation},
		{"openWorldHint", host.MapInput{Annotations: ann(nil, nil, yes), Approved: true}, plugins.Outward, host.SourceAnnotation},
		{"readOnly wins over openWorld", host.MapInput{Annotations: ann(yes, nil, yes), Approved: true}, plugins.Read, host.SourceAnnotation},
		{"malformed annotations are none", host.MapInput{Annotations: json.RawMessage(`[1,2`), Approved: true}, plugins.Act, host.SourceDefault},
		{"invalid declared level is none", host.MapInput{Declared: 99, Approved: true}, plugins.Act, host.SourceDefault},
	} {
		got, src := host.MapPermission(tc.in)
		if got != tc.want || src != tc.source {
			t.Errorf("%s: got %v from %s, want %v from %s", tc.name, got, src, tc.want, tc.source)
		}
	}
}

// installedWith puts an installed plugin with extra manifest text in place.
func (r *rig) installedWith(id, extra string) {
	r.t.Helper()
	dir := host.AppDir(r.state, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	var cmd []string
	for _, c := range testplugin.Command("-footman") {
		cmd = append(cmd, strconv.Quote(c))
	}
	toml := fmt.Sprintf("[plugin]\nid = %q\nname = \"Mail\"\nversion = \"1.0.0\"\n[run]\ncommand = [%s]\n%s\n", id, strings.Join(cmd, ", "), extra)
	if err := os.WriteFile(host.AppDir(r.state, id)+"/footman.toml", []byte(toml), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

const mailTools = `
[[tools]]
name = "echo"
permission = "read"
[[tools]]
name = "pid"
permission = "act"
[[tools]]
name = "env"
permission = "outward"
[[tools]]
name = "big"
permission = "destructive"
`

func approvedHost(r *rig, edit func(*host.Config)) *host.Host {
	return r.host(nil, func(c *host.Config) {
		c.Installed = []string{"mail"}
		c.Verify = func(string, []byte) error { return nil }
		if edit != nil {
			edit(c)
		}
	})
}

func gateWith(t *testing.T, toml string, c permissions.Confirmer) *permissions.Gate {
	t.Helper()
	cfg, err := config.Parse([]byte("version = 1\n" + toml))
	if err != nil {
		t.Fatal(err)
	}
	return &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: c}
}

// An installed, approved plugin runs at the levels it declared: a read does
// not ask, an act follows permissions.act, an outward still reads back and
// asks, a destructive is click-only.
func TestApprovedPluginIsTrustedToItsDeclaredLevels(t *testing.T) {
	r := newRig(t)
	r.installedWith("mail", mailTools)
	h := approvedHost(r, nil)
	r.load(h)
	if st := h.Status(); len(st) != 1 || !st[0].Approved {
		t.Fatalf("status = %+v, want approved", st)
	}
	conf := &answerer{allow: true}
	g := gateWith(t, "", conf)
	decide := func(name, args string) (string, error) {
		return g.Decide(context.Background(), tool(t, h, name).Spec(), json.RawMessage(args), false)
	}

	read := tool(t, h, "mail__echo").Spec()
	if read.Permission != plugins.Read || read.AlwaysConfirm || read.Plugin != "mail" || read.Drives {
		t.Fatalf("read spec = %+v", read)
	}
	if how, err := decide("mail__echo", `{}`); err != nil || how != permissions.HowAuto || len(conf.reqs) != 0 {
		t.Errorf("read: %q, %v, asked %d; want it to run without asking", how, err, len(conf.reqs))
	}
	// Act follows the user's policy: auto by default, confirm when set so.
	if how, err := decide("mail__pid", `{}`); err != nil || how != permissions.HowAuto || len(conf.reqs) != 0 {
		t.Errorf("act with permissions.act = auto: %q, %v, asked %d", how, err, len(conf.reqs))
	}
	gAsk := gateWith(t, "[permissions]\nact = \"confirm\"\n", conf)
	if how, err := gAsk.Decide(context.Background(), tool(t, h, "mail__pid").Spec(), json.RawMessage(`{}`), false); err != nil || how != permissions.HowClick {
		t.Errorf("act with permissions.act = confirm: %q, %v", how, err)
	}
	conf.reqs = nil
	// Outward asks, and reads the message back.
	if how, err := decide("mail__env", `{"contact":"Kate","text":"running late"}`); err != nil || how != permissions.HowClick {
		t.Fatalf("outward: %q, %v", how, err)
	}
	if len(conf.reqs) != 1 || conf.reqs[0].Question != "Send to Kate: running late?" || conf.reqs[0].ClickOnly || strings.Contains(conf.reqs[0].Reason, "not been approved") {
		t.Errorf("outward confirmation = %+v", conf.reqs)
	}
	// Destructive is click-only.
	conf.reqs = nil
	if _, err := decide("mail__big", `{}`); err != nil {
		t.Fatal(err)
	}
	if len(conf.reqs) != 1 || !conf.reqs[0].ClickOnly || conf.reqs[0].Level != plugins.Destructive {
		t.Errorf("destructive confirmation = %+v", conf.reqs)
	}
	// Plugin results stay untrusted, so a follow-on act in the same task asks
	// again, while another read still does not.
	res, err := run(t, h, "mail__echo", `{"text":"hi"}`)
	if err != nil || !res.Untrusted {
		t.Fatalf("result = %+v, %v; want untrusted", res, err)
	}
	conf.reqs = nil
	if _, err := g.Decide(context.Background(), tool(t, h, "mail__pid").Spec(), json.RawMessage(`{}`), true); err != nil || len(conf.reqs) != 1 {
		t.Errorf("act after untrusted content: %v, asked %d, want it to ask", err, len(conf.reqs))
	}
	conf.reqs = nil
	if _, err := g.Decide(context.Background(), read, json.RawMessage(`{}`), true); err != nil || len(conf.reqs) != 0 {
		t.Errorf("read after untrusted content: %v, asked %d, want no question", err, len(conf.reqs))
	}
}

// A development plugin, or an installed one nobody vouched for, confirms every
// call and is never below Act, whatever it says about itself.
func TestDevPluginKeepsAlwaysConfirmAndTheActFloor(t *testing.T) {
	r := newRig(t)
	r.plugin("fx", []string{"-footman"}, "[[tools]]\nname = \"echo\"\npermission = \"read\"\n")
	h := r.host([]string{"fx"}, nil)
	r.load(h)
	if st := h.Status(); st[0].Approved {
		t.Fatal("a development plugin counts as approved")
	}
	spec := tool(t, h, "fx__echo").Spec()
	if spec.Permission != plugins.Act || !spec.AlwaysConfirm {
		t.Fatalf("spec = %+v, want act and always confirm", spec)
	}
	conf := &answerer{allow: true}
	g := gateWith(t, "", conf)
	if how, err := g.Decide(context.Background(), spec, json.RawMessage(`{}`), false); err != nil || how != permissions.HowClick {
		t.Errorf("Decide = %q, %v; want a click", how, err)
	}
	if len(conf.reqs) != 1 || !strings.Contains(conf.reqs[0].Reason, "not been approved") {
		t.Errorf("requests = %+v", conf.reqs)
	}
}

func TestInstalledPluginWithoutAVerifierIsNotApproved(t *testing.T) {
	r := newRig(t)
	r.installedWith("mail", mailTools)
	h := r.host(nil, func(c *host.Config) { c.Installed = []string{"mail"} })
	r.load(h)
	if s := tool(t, h, "mail__echo").Spec(); s.Permission != plugins.Act || !s.AlwaysConfirm {
		t.Errorf("spec = %+v; nothing vouched for the plugin, so it must ask", s)
	}
}

func TestDevPluginWithAMatchingApprovalIsTrusted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		approve  func(id, dir string, manifest []byte) error
		approved bool
	}{
		{"matching record", func(string, string, []byte) error { return nil }, true},
		{"record does not match", func(string, string, []byte) error { return errors.New("its program changed after you approved it") }, false},
		{"no record check at all", nil, false},
	} {
		r := newRig(t)
		dir := r.plugin("fx", nil, "[[tools]]\nname = \"echo\"\npermission = \"read\"\n")
		var gotDir string
		h := r.host([]string{"fx"}, func(c *host.Config) {
			c.Approve = func(id, d string, m []byte) error {
				gotDir = d
				if id != "fx" || !strings.Contains(string(m), `id = "fx"`) {
					t.Errorf("Approve(%q, %q, %q)", id, d, m)
				}
				return tc.approve(id, d, m)
			}
			if tc.approve == nil {
				c.Approve = nil
			}
		})
		r.load(h)
		spec := tool(t, h, "fx__echo").Spec()
		if tc.approved != (spec.Permission == plugins.Read && !spec.AlwaysConfirm) {
			t.Errorf("%s: spec = %+v, approved want %v", tc.name, spec, tc.approved)
		}
		if tc.approve != nil && gotDir != dir {
			t.Errorf("%s: Approve was given the folder %q, want the development folder %q", tc.name, gotDir, dir)
		}
	}
}

func TestUserOverrideRanksAfterManifestAndBeforeAnnotations(t *testing.T) {
	r := newRig(t)
	r.installedWith("mail", "[[tools]]\nname = \"pid\"\npermission = \"act\"\n")
	h := approvedHost(r, func(c *host.Config) {
		c.Override = func(plugin, tool string) plugins.Permission {
			if plugin == "mail" && (tool == "pid" || tool == "echo") {
				return plugins.Outward
			}
			return 0
		}
	})
	r.load(h)
	if got := tool(t, h, "mail__pid").Spec().Permission; got != plugins.Act {
		t.Errorf("manifest-declared pid = %v, want act (manifest first)", got)
	}
	if got := tool(t, h, "mail__echo").Spec().Permission; got != plugins.Outward {
		t.Errorf("echo (readOnlyHint, overridden) = %v, want outward", got)
	}
	if got := tool(t, h, "mail__sleep").Spec().Permission; got != plugins.Act {
		t.Errorf("un-annotated sleep = %v, want act", got)
	}
	if got := tool(t, h, "mail__crash").Spec().Permission; got != plugins.Destructive {
		t.Errorf("crash (destructiveHint) = %v, want destructive", got)
	}
}

// #89: plugins.<id>.permissions.<level> replaces permissions.<level> for that
// plugin; untrusted content and click-only still apply on top.
func TestPerPluginPolicyOverride(t *testing.T) {
	r := newRig(t)
	r.installedWith("mail", mailTools)
	h := approvedHost(r, nil)
	r.load(h)
	conf := &answerer{allow: true}
	pid := tool(t, h, "mail__pid").Spec()
	echo := tool(t, h, "mail__echo").Spec()
	ctx := context.Background()

	g := gateWith(t, "[plugins.mail.permissions]\nact = \"deny\"\nread = \"confirm\"\n", conf)
	if _, err := g.Decide(ctx, pid, nil, false); !errors.Is(err, permissions.ErrDenied) {
		t.Errorf("act with the plugin's act = deny: %v, want ErrDenied", err)
	}
	if how, err := g.Decide(ctx, echo, nil, false); err != nil || how != permissions.HowClick {
		t.Errorf("read with the plugin's read = confirm: %q, %v; want a click", how, err)
	}
	// Another plugin, and a built-in tool, are not touched by it.
	other := echo
	other.Plugin = "other"
	if how, err := g.Decide(ctx, other, nil, false); err != nil || how != permissions.HowAuto {
		t.Errorf("another plugin: %q, %v", how, err)
	}
	builtin := plugins.ToolSpec{Name: "pid", Permission: plugins.Act}
	if how, err := g.Decide(ctx, builtin, nil, false); err != nil || how != permissions.HowAuto {
		t.Errorf("built-in tool: %q, %v", how, err)
	}
	// An "auto" override cannot lift the untrusted-content rule.
	g = gateWith(t, "[permissions]\nact = \"confirm\"\n[plugins.mail.permissions]\nact = \"auto\"\n", conf)
	if how, err := g.Decide(ctx, pid, nil, false); err != nil || how != permissions.HowAuto {
		t.Errorf("act with the plugin's act = auto: %q, %v", how, err)
	}
	conf.reqs = nil
	if _, err := g.Decide(ctx, pid, nil, true); err != nil || len(conf.reqs) != 1 {
		t.Errorf("act with untrusted content: %v, asked %d, want it to ask", err, len(conf.reqs))
	}
}

func TestPerPluginPolicyIsValidated(t *testing.T) {
	for _, tc := range []struct{ toml, want string }{
		{"[plugins.mail.permissions]\nact = \"sometimes\"\n", `must be "auto", "confirm" or "deny"`},
		{"[plugins.mail.permissions]\nsend = \"auto\"\n", "unknown level"},
		{"[plugins.mail]\npermissions = \"auto\"\n", "must be a table"},
	} {
		_, err := config.Parse([]byte("version = 1\n" + tc.toml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: error = %v, want %q", tc.toml, err, tc.want)
		}
	}
	if _, err := config.Parse([]byte("version = 1\n[plugins.mail.permissions]\nact = \"deny\"\noutward = \"confirm\"\n")); err != nil {
		t.Errorf("valid override rejected: %v", err)
	}
}
