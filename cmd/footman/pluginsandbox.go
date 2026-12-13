package main

import (
	"os"
	"os/user"
	"path/filepath"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/sandbox"
)

// pluginSandbox is the plugin sandbox the config asks for (ADR-0080):
// plugin_host.sandbox and plugin_host.unsandboxed. Footman's own data, config
// and cache folders are hidden from a plugin even when a folder it is given
// holds them. It is a variable so tests run plugins without bubblewrap,
// whether or not the computer has it.
var pluginSandbox = func(cfg *config.Config, dataDir, configPath, cacheDir string, logf func(string, ...any)) *sandbox.Policy {
	home, _ := os.UserHomeDir()
	if home == "" {
		// Without it no granted path would be checked against the home
		// folder, and an absolute /home/<owner> would pass.
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	var protect []string
	for _, d := range []string{dataDir, filepath.Dir(configPath), cacheDir} {
		if d == "" {
			continue
		}
		if a, err := filepath.Abs(d); err == nil {
			protect = append(protect, a)
		}
	}
	return &sandbox.Policy{
		Mode:        sandbox.Mode(cfg.String("plugin_host.sandbox")),
		Unsandboxed: cfg.Strings("plugin_host.unsandboxed"),
		Home:        home,
		Protect:     protect,
		// Beside the plugins' folders, inside the tree the install receipt
		// records, under a name no plugin id can have.
		Identity: filepath.Join(dataDir, "plugins", ".sandbox"),
		Logf:     logf,
	}
}
