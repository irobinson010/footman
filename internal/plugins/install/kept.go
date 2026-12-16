package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	coreinstall "github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// A secret the plugin keeps itself is a `type = "secret"` key of its
// [config] that nobody is asked for, such as the refresh token of a sign-in
// (manifest.ConfigKey.PluginKept, ADR-0087). The plugin hands a new value to
// the core, which stores it like a secret the owner typed: in the keychain as
// plugin.<id>.<key>, with a keychain: reference in the config file, in the
// install record and in the install receipt, so `footman plugin remove` and
// `footman uninstall` remove it.
//
// There are two ways in:
//   - while the plugin runs, the footman/secrets.set request (the daemon's
//     host.Config.SetSecret calls KeepSecret);
//   - from its setup step, which runs in the owner's terminal and has no
//     channel to the core: it writes a JSON object of key and value to the
//     file named by SetupSecretsEnv, and the install flow stores what it
//     finds once the step has succeeded, then deletes the file.

// SetupSecretsEnv is the variable that tells a setup step where it may write
// the secrets it keeps.
const SetupSecretsEnv = "FOOTMAN_SETUP_SECRETS"

// setupSecretsFile is that file's name, in the plugin's own data folder (the
// one folder a sandboxed setup step may write).
const setupSecretsFile = ".footman-setup-secrets.json"

// maxSetupSecrets caps the file a setup step leaves.
const maxSetupSecrets = 64 << 10

// KeepSecret stores value as the plugin's own secret key: in the keychain,
// as a keychain: reference in [plugins.<id>] when the file does not hold it
// yet, in the plugin's install record (when it has one) and in the install
// receipt under dataDir (when given). It returns the keychain name. The
// caller has checked that key is one the plugin keeps.
func KeepSecret(ctx context.Context, st Store, stateDir, dataDir, id, key, value string) (string, error) {
	name := SecretName(id, key)
	if err := st.Secrets.Set(ctx, name, value); err != nil {
		return "", fmt.Errorf("store %q in the keychain: %w", key, err)
	}
	cfg, err := st.Config()
	if err != nil {
		return name, err
	}
	if ref, _ := cfg.Plugin(id)[key].(string); ref != "keychain:"+name {
		if err := st.setConfig("plugins."+id+"."+key, "keychain:"+name); err != nil {
			return name, err
		}
	}
	if stateDir != "" {
		rec, err := LoadRecord(stateDir, id)
		switch {
		case err == nil:
			if !contains(rec.Secrets, name) {
				rec.Secrets = append(rec.Secrets, name)
				if err := rec.Save(stateDir); err != nil {
					return name, err
				}
			}
		case errors.Is(err, fs.ErrNotExist):
			// A development plugin with no install record: the receipt
			// still has it.
		default:
			return name, err
		}
	}
	if dataDir != "" {
		if err := coreinstall.RecordIn(dataDir, coreinstall.Entry{Kind: coreinstall.KindSecret, Group: coreinstall.GroupSecrets, Name: name}); err != nil {
			return name, err
		}
	}
	return name, nil
}

// SecretKeeper is the daemon's host.Config.SetSecret: KeepSecret for the
// plugin the host names, after the host checked the key against its
// manifest.
func SecretKeeper(st Store, stateDir, dataDir string) func(ctx context.Context, plugin, key, value string) error {
	return func(ctx context.Context, plugin, key, value string) error {
		_, err := KeepSecret(ctx, st, stateDir, dataDir, plugin, key, value)
		return err
	}
}

// keepSetupSecrets stores what a setup step left in path and deletes the
// file. A key that is not one the plugin keeps is left out with a line in
// out; so is a value that is not text.
func keepSetupSecrets(ctx context.Context, st Store, stateDir, dataDir string, man *manifest.Manifest, path string, out io.Writer) ([]string, error) {
	defer func() { _ = os.Remove(path) }()
	// The step may write in this folder, sandboxed or not: a link left there
	// would have Footman, outside the sandbox, read a file the step cannot
	// see. Only a plain file is read, and the one opened must be it.
	li, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, errors.New("the setup step left its secrets in something other than a plain file")
	}
	f, err := os.Open(path) //nolint:gosec // the plugin's own data folder, a name Footman chose
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !os.SameFile(li, fi) {
		return nil, errors.New("the setup step's secrets file changed while it was read")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSetupSecrets+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSetupSecrets {
		return nil, errors.New("the setup step left more than 64 KiB of secrets")
	}
	var vals map[string]string
	if err := json.Unmarshal(b, &vals); err != nil {
		return nil, errors.New("the setup step left secrets that are not a JSON object of text values")
	}
	var names []string
	for _, key := range sortedKeys(vals) {
		spec, ok := man.Config[key]
		if !ok || !spec.PluginKept() {
			_, _ = fmt.Fprintf(out, "Not stored: %q is not a secret %s keeps itself.\n", key, man.Plugin.Name)
			continue
		}
		if v := vals[key]; v == "" || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
			_, _ = fmt.Fprintf(out, "Not stored: the value of %q is empty or not plain text.\n", key)
			continue
		}
		name, err := KeepSecret(ctx, st, stateDir, dataDir, man.Plugin.ID, key, vals[key])
		if name != "" {
			names = append(names, name)
		}
		if err != nil {
			return names, err
		}
	}
	return names, nil
}

// setupSecretsPath is where the setup step of a plugin whose data folder is
// data may leave its secrets.
func setupSecretsPath(data string) string { return filepath.Join(data, setupSecretsFile) }
