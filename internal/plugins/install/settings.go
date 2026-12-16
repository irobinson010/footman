package install

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// SecretName is the keychain name of a plugin's secret setting. The config
// file holds only "keychain:<name>" (design §29).
func SecretName(id, key string) string { return "plugin." + id + "." + key }

// secretPrefix is what every keychain name of plugin id starts with.
func secretPrefix(id string) string { return "plugin." + id + "." }

// Store is where a plugin's settings are kept: non-secret values in the
// config file under [plugins.<id>], secrets in the OS keychain.
type Store struct {
	// ConfigPath is the config.toml to read and edit.
	ConfigPath string
	Secrets    platform.Secrets
}

// setConfig sets one key in the config file, creating its folder if needed.
func (s Store) setConfig(key string, value any) error {
	if err := os.MkdirAll(filepath.Dir(s.ConfigPath), 0o700); err != nil {
		return err
	}
	return config.SetFile(s.ConfigPath, key, value)
}

// Config reads the config file; a missing file is an empty config.
func (s Store) Config() (*config.Config, error) {
	return config.Load(s.ConfigPath)
}

// Enabled lists the plugins the config switches on.
func Enabled(cfg *config.Config) []string {
	var ids []string
	for _, id := range cfg.PluginIDs() {
		if on, _ := cfg.Plugin(id)["enabled"].(bool); on {
			ids = append(ids, id)
		}
	}
	return ids
}

// EnvFunc returns the host's EnvFor hook. It hands a plugin its own
// settings, and only those, as FOOTMAN_CONFIG_<KEY> variables (ADR-0056):
//
//   - the key is upper-cased and every character that is not a letter or a
//     digit becomes "_" (manifest.EnvName);
//   - secrets are read from the keychain and included;
//   - a bool is "true" or "false", numbers are decimal, a string-list is a
//     JSON array of strings, a string is itself;
//   - a key with no value and no default is left out; if it is required the
//     plugin does not load, and the error says how to fix that.
func EnvFunc(cfg *config.Config, secrets platform.Secrets) func(ctx context.Context, man *manifest.Manifest) ([]string, error) {
	return func(ctx context.Context, man *manifest.Manifest) ([]string, error) {
		return ConfigEnv(ctx, man, cfg.Plugin(man.Plugin.ID), secrets)
	}
}

// ConfigEnv builds the FOOTMAN_CONFIG_* variables for man from the plugin's
// table in the config file.
func ConfigEnv(ctx context.Context, man *manifest.Manifest, table map[string]any, secrets platform.Secrets) ([]string, error) {
	id := man.Plugin.ID
	keys := sortedKeys(man.Config)
	var env []string
	for _, key := range keys {
		spec := man.Config[key]
		raw, set := table[key]
		var val string
		switch {
		case spec.Type == "secret":
			ref, _ := raw.(string)
			name, isRef := strings.CutPrefix(ref, "keychain:")
			if set && (!isRef || !strings.HasPrefix(name, secretPrefix(id))) {
				// Only the plugin's own keychain entries: a hand-edited
				// reference to another secret (an API key) is refused.
				return nil, fmt.Errorf("setting %q must be a keychain:%s reference; run `footman plugin setup %s`", key, SecretName(id, key), id)
			}
			if !set {
				break
			}
			v, err := secrets.Get(ctx, name)
			if err != nil {
				if errors.Is(err, platform.ErrNotFound) {
					set = false
					break
				}
				// Likely the keychain not running or still locked at
				// login: the host reads it again when the plugin starts.
				return nil, fmt.Errorf("read the keychain for %q: %w", key, keychainNotReady{err})
			}
			val = v
		case set:
			v, err := formatValue(spec.Type, raw)
			if err != nil {
				return nil, fmt.Errorf("setting %q in [plugins.%s]: %w", key, id, err)
			}
			val = v
		case spec.Default != nil:
			v, err := formatValue(spec.Type, spec.Default)
			if err != nil {
				return nil, fmt.Errorf("default of %q: %w", key, err)
			}
			val, set = v, true
		}
		if !set {
			if spec.Required {
				return nil, fmt.Errorf("the setting %q has no value; run `footman plugin setup %s`", key, id)
			}
			continue
		}
		env = append(env, manifest.EnvName(key)+"="+val)
	}
	return env, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// formatValue turns a TOML value into the text of an environment variable.
func formatValue(typ string, v any) (string, error) {
	switch typ {
	case "string", "secret":
		if s, ok := v.(string); ok {
			return s, nil
		}
	case "bool":
		if b, ok := v.(bool); ok {
			return strconv.FormatBool(b), nil
		}
	case "int":
		switch n := v.(type) {
		case int64:
			return strconv.FormatInt(n, 10), nil
		case int:
			return strconv.Itoa(n), nil
		}
	case "float":
		switch n := v.(type) {
		case float64:
			return strconv.FormatFloat(n, 'g', -1, 64), nil
		case int64:
			return strconv.FormatInt(n, 10), nil
		}
	case "string-list":
		var l []string
		switch x := v.(type) {
		case []string:
			l = x
		case []any:
			for _, e := range x {
				s, ok := e.(string)
				if !ok {
					return "", errors.New("a list of text was expected")
				}
				l = append(l, s)
			}
		default:
			return "", errors.New("a list of text was expected")
		}
		if l == nil {
			l = []string{}
		}
		b, _ := json.Marshal(l)
		return string(b), nil
	}
	return "", fmt.Errorf("the value does not fit type %q", typ)
}

// Asker asks for a plugin's required settings in the terminal.
type Asker struct {
	In  *bufio.Reader
	Out io.Writer
	// ReadSecret reads a secret without echoing it (a terminal). Nil reads a
	// plain line from In, for piped input.
	ReadSecret func() (string, error)
}

// ErrNoInput is returned when a question gets no answer because the input
// ended.
var ErrNoInput = errors.New("no answer: the input ended")

// AskSettings asks for every required key of the manifest, stores the
// answers (secrets in the keychain, the rest in config.toml) and returns the
// keychain names it wrote. A key that already has a value is offered back:
// Enter keeps it. A key with a default takes it on Enter.
func (a *Asker) AskSettings(ctx context.Context, man *manifest.Manifest, st Store) ([]string, error) {
	id := man.Plugin.ID
	cfg, err := st.Config()
	if err != nil {
		return nil, err
	}
	table := cfg.Plugin(id)
	var stored []string
	// have records which keys have a value, so a key that needs another is
	// asked only once that one is set (an optional group such as a second
	// email account).
	have := map[string]bool{}
	for _, key := range man.AskedKeys() {
		spec := man.Config[key]
		if spec.Needs != "" && !have[spec.Needs] {
			continue
		}
		optional := !spec.Required && spec.Needs == ""
		label := firstNonEmpty(spec.Prompt, spec.Description, key)
		if spec.Type == "secret" {
			name := SecretName(id, key)
			_, got := st.Secrets.Get(ctx, name)
			hasValue := got == nil
			val, err := a.askSecret(label, hasValue, optional)
			if err != nil {
				return stored, err
			}
			if val == "" && !hasValue {
				continue // offered and skipped
			}
			if val != "" {
				if err := st.Secrets.Set(ctx, name, val); err != nil {
					return stored, fmt.Errorf("store %q in the keychain: %w", key, err)
				}
			}
			have[key] = true
			stored = append(stored, name)
			if err := st.setConfig("plugins."+id+"."+key, "keychain:"+name); err != nil {
				return stored, err
			}
			continue
		}
		cur := ""
		if raw, ok := table[key]; ok {
			cur, _ = formatValue(spec.Type, raw)
		} else if spec.Default != nil {
			cur, _ = formatValue(spec.Type, spec.Default)
		}
		val, err := a.askValue(label, spec.Type, cur, optional)
		if err != nil {
			return stored, err
		}
		if val == nil {
			continue // offered and skipped
		}
		have[key] = true
		if err := st.setConfig("plugins."+id+"."+key, val); err != nil {
			return stored, err
		}
	}
	return stored, nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return strings.TrimSpace(x)
		}
	}
	return ""
}

func (a *Asker) readLine() (string, error) {
	line, err := a.In.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		if errors.Is(err, io.EOF) {
			return "", ErrNoInput
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// askSecret asks until it gets a value (or, when one is stored, Enter).
func (a *Asker) askSecret(label string, have, optional bool) (string, error) {
	for {
		if have {
			_, _ = fmt.Fprintf(a.Out, "%s (already stored; press Enter to keep it): ", label)
		} else if optional {
			_, _ = fmt.Fprintf(a.Out, "%s (optional, press Enter to skip; typing is hidden): ", label)
		} else {
			_, _ = fmt.Fprintf(a.Out, "%s (typing is hidden): ", label)
		}
		var v string
		var err error
		if a.ReadSecret != nil {
			v, err = a.ReadSecret()
			_, _ = fmt.Fprintln(a.Out)
			if errors.Is(err, io.EOF) {
				err = ErrNoInput
			}
		} else {
			v, err = a.readLine()
		}
		if err != nil {
			if optional && errors.Is(err, ErrNoInput) {
				return "", nil // piped input that ends before an optional question skips it
			}
			return "", err
		}
		v = strings.TrimSpace(v)
		if v != "" || have || optional {
			return v, nil
		}
		_, _ = fmt.Fprintln(a.Out, "  This one is needed.")
	}
}

// askValue asks until the answer fits the type. cur is offered as the
// default. An optional question may be left empty, which returns nil.
func (a *Asker) askValue(label, typ, cur string, optional bool) (any, error) {
	hint := ""
	switch typ {
	case "bool":
		hint = " (yes or no)"
	case "string-list":
		hint = " (separate with commas)"
	}
	if typ == "string-list" && cur != "" {
		var l []string
		if json.Unmarshal([]byte(cur), &l) == nil {
			cur = strings.Join(l, ", ")
		}
	}
	for {
		if cur != "" {
			_, _ = fmt.Fprintf(a.Out, "%s%s [%s]: ", label, hint, cur)
		} else if optional {
			_, _ = fmt.Fprintf(a.Out, "%s%s (optional, press Enter to skip): ", label, hint)
		} else {
			_, _ = fmt.Fprintf(a.Out, "%s%s: ", label, hint)
		}
		line, err := a.readLine()
		if err != nil {
			if optional && errors.Is(err, ErrNoInput) {
				return nil, nil // piped input that ends before an optional question skips it
			}
			return nil, err
		}
		if line == "" {
			line = cur
		}
		if line == "" && optional {
			return nil, nil
		}
		if line == "" {
			_, _ = fmt.Fprintln(a.Out, "  This one is needed.")
			continue
		}
		v, err := parseAnswer(typ, line)
		if err != nil {
			_, _ = fmt.Fprintf(a.Out, "  %v\n", err)
			continue
		}
		return v, nil
	}
}

// answerError is a message for the person typing, not a Go error.
type answerError string

func (e answerError) Error() string { return string(e) }

func parseAnswer(typ, s string) (any, error) {
	switch typ {
	case "bool":
		switch strings.ToLower(s) {
		case "y", "yes", "true", "on":
			return true, nil
		case "n", "no", "false", "off":
			return false, nil
		}
		return nil, answerError("Please answer yes or no.")
	case "int":
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, answerError("Please type a whole number.")
		}
		return n, nil
	case "float":
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, answerError("Please type a number.")
		}
		return n, nil
	case "string-list":
		var l []string
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				l = append(l, p)
			}
		}
		if len(l) == 0 {
			return nil, answerError("Please type at least one item.")
		}
		return l, nil
	}
	return s, nil
}

// MissingSettings lists the required keys that have no value yet.
func MissingSettings(ctx context.Context, man *manifest.Manifest, st Store) []string {
	cfg, err := st.Config()
	var table map[string]any
	if err == nil {
		table = cfg.Plugin(man.Plugin.ID)
	}
	var missing []string
	for _, key := range sortedKeys(man.Config) {
		spec := man.Config[key]
		if !spec.Required || spec.Default != nil {
			continue
		}
		if spec.Type == "secret" {
			if _, err := st.Secrets.Get(ctx, SecretName(man.Plugin.ID, key)); err != nil {
				missing = append(missing, key)
			}
			continue
		}
		if _, ok := table[key]; !ok {
			missing = append(missing, key)
		}
	}
	return missing
}

// keychainNotReady is a keychain read that failed for a reason other than a
// missing entry. It is also host.ErrEnvNotReady, so the plugin is loaded and
// its settings are read again when it starts.
type keychainNotReady struct{ err error }

func (e keychainNotReady) Error() string   { return e.err.Error() }
func (e keychainNotReady) Unwrap() []error { return []error{e.err, host.ErrEnvNotReady} }
