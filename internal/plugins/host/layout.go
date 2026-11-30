package host

import (
	"os"
	"path/filepath"
	"runtime"
)

// The folders of one plugin under the state folder (<data>/plugins), shared
// by the host and by `footman plugin` (ADR-0056):
//
//	<state>/<id>/app/        the installed plugin: footman.toml and its program
//	<state>/<id>/deps/       programs the plugin needs, fetched at install
//	<state>/<id>/data/       the plugin's private data (its HOME); removal can keep it
//	<state>/<id>/tools.json  the cached tool list (ADR-0053)
//	<state>/<id>/install.json  what was approved and installed

// AppDir is where an installed plugin lives.
func AppDir(stateDir, id string) string { return filepath.Join(stateDir, id, "app") }

// DepsDir is where the programs a plugin requires are kept. It is put in
// front of the plugin's PATH.
func DepsDir(stateDir, id string) string { return filepath.Join(stateDir, id, "deps") }

// DataDir is the plugin's private data folder (its HOME).
func DataDir(stateDir, id string) string { return filepath.Join(stateDir, id, "data") }

// EnvInput is what the plugin's environment is made from.
type EnvInput struct {
	ID          string
	Dir         string // the plugin's own folder
	DataDir     string
	DepsDir     string // put in front of PATH when it exists
	CoreVersion string
	// Extra is added last ("KEY=value"): the plugin's own config.
	Extra []string
}

// Environment is the whole environment of a plugin process, and of the
// plugin's setup command. Nothing is inherited except what a program needs
// to run: the user's secrets (API keys, tokens) never reach a plugin by
// accident (design §29).
func Environment(in EnvInput) []string {
	env := []string{
		"HOME=" + in.DataDir,
		"FOOTMAN_PLUGIN_ID=" + in.ID,
		"FOOTMAN_PLUGIN_DIR=" + in.Dir,
		"FOOTMAN_PLUGIN_DATA=" + in.DataDir,
		"FOOTMAN_VERSION=" + in.CoreVersion,
	}
	keep := []string{"LANG", "LC_ALL", "TZ"}
	if runtime.GOOS == "windows" {
		keep = append(keep, "SystemRoot", "windir", "TEMP", "TMP", "PATHEXT", "COMSPEC")
	}
	if path := PathWithDeps(in.DepsDir, os.Getenv("PATH")); path != "" {
		env = append(env, "PATH="+path)
	}
	for _, k := range keep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, in.Extra...)
}

// PathWithDeps puts depsDir in front of path when the folder exists.
func PathWithDeps(depsDir, path string) string {
	if depsDir == "" {
		return path
	}
	if st, err := os.Stat(depsDir); err != nil || !st.IsDir() {
		return path
	}
	if path == "" {
		return depsDir
	}
	return depsDir + string(os.PathListSeparator) + path
}
