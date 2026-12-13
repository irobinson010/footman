package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/platform"
	plugininstall "github.com/irobinson010/footman/internal/plugins/install"
	"github.com/irobinson010/footman/internal/webui"
)

// socketRPC calls the daemon's own local API over its socket, one connection
// per call, so the settings page uses the same methods as every other client
// (ADR-0018, ADR-0072).
type socketRPC struct{ path string }

func (s socketRPC) Call(ctx context.Context, method string, params, result any) error {
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := api.Dial(dctx, s.path)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return c.Call(ctx, method, params, result)
}

// startWebUI starts the settings page when ui.web is on: an HTTP server on
// 127.0.0.1 only (ADR-0072). It returns nil when the page is off or could not
// start; the daemon runs fine without it. The server ends with ctx; wg is
// waited on at shutdown.
func startWebUI(ctx context.Context, wg *sync.WaitGroup, cfg *config.Config, o daemonOptions, secrets platform.Secrets, logf func(string, ...any)) *webui.Server {
	if !cfg.Bool("ui.web") {
		return nil
	}
	port := int(cfg.Int("ui.web_port"))
	if o.webPort != 0 {
		port = o.webPort
	} else if o.fakesOnly {
		port = 0 // a test takes any free port, never the real one
	}
	opts := webui.Options{
		RPC:       socketRPC{path: o.socket},
		TokenPath: filepath.Join(o.dataDir, webui.TokenFile),
		Port:      port,
		Logf:      logf,
		Names:     map[string][]string{"ai.providers": aiProviderNames()},
	}
	if !o.fakesOnly {
		opts.Restart = restartHook()
	}
	opts.Plugins = &webui.PluginManager{Base: plugininstall.Installer{
		DataDir: o.dataDir, ConfigPath: o.configPath, Secrets: secrets,
		CoreVersion: version, PluginDirs: pluginDirs(), RestartHint: restartHint(),
		Sandbox: pluginSandbox(cfg, o.dataDir, o.configPath, o.cacheDir, logf),
	}}
	srv, err := webui.New(opts)
	if err != nil {
		logf("settings page not started: %v", err)
		return nil
	}
	l, err := srv.Listen()
	if err != nil {
		logf("settings page not started: %v (change ui.web_port, or set ui.web to false)", err)
		return nil
	}
	logf("settings page on http://%s/ (this computer only; open it with `footman ui` or by voice)", l.Addr())
	wg.Go(func() {
		if err := srv.Serve(ctx, l); err != nil {
			logf("settings page stopped: %v", err)
		}
	})
	return srv
}

// settingsOpener is the pipeline's way to open the settings page: it makes
// the one-time login link and hands it to the platform's launcher.
func settingsOpener(srv *webui.Server, launcher func() platform.Launcher) core.SettingsOpener {
	return func(ctx context.Context, section string) error {
		if srv == nil {
			return core.ErrSettingsOff
		}
		u, err := srv.Link(section)
		if err != nil {
			return err
		}
		return launcher().OpenURL(ctx, u)
	}
}

// restartHint is what to tell the person to type to restart Footman.
func restartHint() string {
	if runtime.GOOS == "linux" {
		return "systemctl --user restart " + install.ServiceName
	}
	return ""
}

// restartHook returns the way the settings page restarts Footman, or nil when
// there is none: only the systemd user service Footman installs can restart
// itself. The restart is started and the call returns at once, because it
// stops this process.
func restartHook() func(context.Context) error {
	if runtime.GOOS != "linux" || os.Getenv("INVOCATION_ID") == "" {
		return nil
	}
	return func(context.Context) error {
		cmd := exec.Command("systemctl", "--user", "--no-block", "restart", install.ServiceName)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("could not ask systemd to restart Footman: %w", err)
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
}
