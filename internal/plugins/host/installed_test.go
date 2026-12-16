package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

// installed puts a plugin where `footman plugin install` would: in
// <state>/<id>/app.
func (r *rig) installed(id string) {
	r.t.Helper()
	dir := host.AppDir(r.state, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	var cmd []string
	for _, c := range testplugin.Command() {
		cmd = append(cmd, strconv.Quote(c))
	}
	toml := fmt.Sprintf("[plugin]\nid = %q\nversion = \"1.0.0\"\n[run]\ncommand = [%s]\n[config]\nhost = { type = \"string\", required = true }\n", id, strings.Join(cmd, ", "))
	if err := os.WriteFile(filepath.Join(dir, "footman.toml"), []byte(toml), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestInstalledPluginGetsItsOwnConfigAsEnvironment(t *testing.T) {
	r := newRig(t)
	r.installed("mail")
	var asked []string
	h := r.host(nil, func(c *host.Config) {
		c.Installed = []string{"mail"}
		c.EnvFor = func(_ context.Context, man *manifest.Manifest) ([]string, error) {
			asked = append(asked, man.Plugin.ID)
			return []string{manifest.EnvName("host") + "=mail.example.com", manifest.EnvName("api.token") + "=s3cret-value"}, nil
		}
	})
	r.load(h)
	for name, want := range map[string]string{
		"FOOTMAN_CONFIG_HOST":      "mail.example.com",
		"FOOTMAN_CONFIG_API_TOKEN": "s3cret-value",
		"FOOTMAN_PLUGIN_ID":        "mail",
	} {
		res, err := run(t, h, "mail__env", fmt.Sprintf(`{"name":%q}`, name))
		if err != nil || res.Text != want {
			t.Errorf("%s = %q, %v; want %q", name, res.Text, err, want)
		}
	}
	if len(asked) != 1 || asked[0] != "mail" {
		t.Errorf("EnvFor was asked for %v, want just the plugin itself, once", asked)
	}
}

func TestOnePluginNeverSeesAnotherOnesConfig(t *testing.T) {
	r := newRig(t)
	r.installed("one")
	r.installed("two")
	h := r.host(nil, func(c *host.Config) {
		c.Installed = []string{"one", "two"}
		c.EnvFor = func(_ context.Context, man *manifest.Manifest) ([]string, error) {
			return []string{"FOOTMAN_CONFIG_" + strings.ToUpper(man.Plugin.ID) + "_ONLY=yes"}, nil
		}
	})
	r.load(h)
	res, err := run(t, h, "one__env", `{"name":"FOOTMAN_CONFIG_TWO_ONLY"}`)
	if err != nil || res.Text != "" {
		t.Errorf("plugin one saw two's config: %q %v", res.Text, err)
	}
	res, err = run(t, h, "two__env", `{"name":"FOOTMAN_CONFIG_TWO_ONLY"}`)
	if err != nil || res.Text != "yes" {
		t.Errorf("plugin two lacks its own config: %q %v", res.Text, err)
	}
}

func TestDepsFolderComesFirstOnThePluginPath(t *testing.T) {
	r := newRig(t)
	r.installed("mail")
	deps := host.DepsDir(r.state, "mail")
	if err := os.MkdirAll(deps, 0o700); err != nil {
		t.Fatal(err)
	}
	h := r.host(nil, func(c *host.Config) { c.Installed = []string{"mail"} })
	r.load(h)
	res, err := run(t, h, "mail__env", `{"name":"PATH"}`)
	if err != nil || !strings.HasPrefix(res.Text, deps+string(os.PathListSeparator)) {
		t.Errorf("PATH = %q, %v; want it to start with %s", res.Text, err, deps)
	}
}

func TestInstalledPluginIsNotLoadedWhenVerifyRefuses(t *testing.T) {
	r := newRig(t)
	r.installed("mail")
	r.installed("ok")
	h := r.host(nil, func(c *host.Config) {
		c.Installed = []string{"mail", "ok"}
		c.Verify = func(id string, manifestText []byte) error {
			if id == "mail" {
				return errors.New("its footman.toml changed after you approved it")
			}
			if !strings.Contains(string(manifestText), `id = "ok"`) {
				t.Errorf("Verify got the wrong manifest text: %s", manifestText)
			}
			return nil
		}
	})
	err := h.Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), `plugin "mail"`) || !strings.Contains(err.Error(), "changed after you approved") {
		t.Fatalf("Load error = %v", err)
	}
	if got := toolNames(h); len(got) == 0 || !strings.HasPrefix(got[0], "ok__") {
		t.Errorf("tools = %v, want only the approved plugin's", got)
	}
}

func TestPluginWithMissingRequiredConfigDoesNotLoad(t *testing.T) {
	r := newRig(t)
	r.installed("mail")
	h := r.host(nil, func(c *host.Config) {
		c.Installed = []string{"mail"}
		c.EnvFor = func(context.Context, *manifest.Manifest) ([]string, error) {
			return nil, errors.New(`the setting "host" has no value; run ` + "`footman plugin setup mail`")
		}
	})
	err := h.Load(context.Background())
	if err == nil || !strings.Contains(err.Error(), "footman plugin setup mail") {
		t.Errorf("Load error = %v", err)
	}
	if len(h.Status()) != 0 {
		t.Errorf("status = %+v, want nothing loaded", h.Status())
	}
}

func TestDevPluginWinsOverInstalledWithTheSameID(t *testing.T) {
	r := newRig(t)
	r.plugin("mail", nil, "")
	r.installed("mail")
	h := r.host([]string{"mail"}, func(c *host.Config) { c.Installed = []string{"mail"} })
	r.load(h)
	if got := len(h.Status()); got != 1 {
		t.Errorf("loaded %d plugins, want one", got)
	}
	res, err := run(t, h, "mail__cwd", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(r.dev, "mail"))
	got, _ := filepath.EvalSymlinks(res.Text)
	if got != want {
		t.Errorf("loaded from %q, want the development folder %q", got, want)
	}
}

func TestInstalledPluginNeedsAStateFolder(t *testing.T) {
	if _, err := host.New(host.Config{Installed: []string{"mail"}}); err == nil {
		t.Error("host.New accepted installed plugins with no state folder")
	}
}

// Just after login the keychain may not be running or may still be locked.
// A plugin whose settings cannot be read yet is loaded anyway (its tools come
// from the cache) and reads them when it is started, until that works.
func TestPluginSettingsReadAgainWhenTheKeychainWasNotReady(t *testing.T) {
	r := newRig(t)
	r.installed("mail")
	good := func(context.Context, *manifest.Manifest) ([]string, error) {
		return []string{manifest.EnvName("host") + "=mail.example.com"}, nil
	}
	first := r.host(nil, func(c *host.Config) { c.Installed = []string{"mail"}; c.EnvFor = good })
	r.load(first) // caches the tool list
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	locked := 2
	h := r.host(nil, func(c *host.Config) {
		c.Installed = []string{"mail"}
		c.EnvFor = func(ctx context.Context, man *manifest.Manifest) ([]string, error) {
			if locked > 0 {
				locked--
				return nil, fmt.Errorf("read the keychain for %q: %w", "password", errors.Join(errors.New("the collection is locked"), host.ErrEnvNotReady))
			}
			return good(ctx, man)
		}
	})
	r.load(h)
	if _, err := run(t, h, "mail__env", `{"name":"FOOTMAN_CONFIG_HOST"}`); !errors.Is(err, host.ErrEnvNotReady) {
		t.Fatalf("first call err = %v, want the settings not ready", err)
	}
	res, err := run(t, h, "mail__env", `{"name":"FOOTMAN_CONFIG_HOST"}`)
	if err != nil || res.Text != "mail.example.com" {
		t.Errorf("once the keychain opened: %q, %v", res.Text, err)
	}
	if !strings.Contains(r.journal(), "its settings could be read now") {
		t.Errorf("journal:\n%s", r.journal())
	}
}
