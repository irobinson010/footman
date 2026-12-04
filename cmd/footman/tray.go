package main

import (
	"context"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/webui"
)

// settingsURL is the address of the local settings page, such as
// "http://127.0.0.1:7381/", or "" while the daemon serves none (ui.web off, or
// the port was busy). The tray's Settings and Plugins items stay disabled
// while this returns "" and otherwise open the page (ADR-0072).
func settingsURL(web *webui.Server) string {
	if web == nil {
		return ""
	}
	return web.URL()
}

// trayHost is what the tray icon reads and does (platform.TrayHost), over the
// pipeline, the confirmation broker and the platform launcher.
type trayHost struct {
	p        *core.Pipeline
	broker   *permissions.Broker
	launcher platform.Launcher
	// settings returns the settings page address, or "" for none.
	settings func() string
	// open, if set, opens the settings page at a section, signed in with a
	// one-time link (Pipeline.OpenSettings). Without it OpenSettings opens
	// the address settings gives, as it is.
	open func(page string) error
	// quit stops the daemon, cleanly.
	quit func()
	logf func(string, ...any)
}

var _ platform.TrayHost = (*trayHost)(nil)

// State implements platform.TrayHost.
func (h *trayHost) State() platform.TrayState {
	st := platform.TrayState{
		Persona:           h.p.Persona().Name,
		Busy:              trayBusy(h.p.State()),
		WakeAvailable:     h.p.WakeAvailable(),
		Listening:         h.p.WakeListening() && !h.p.Muted(),
		Quiet:             h.p.Quiet(),
		SettingsAvailable: h.settings() != "",
	}
	for _, c := range h.broker.Pending() {
		st.Pending = append(st.Pending, platform.TrayConfirmation{ID: c.ID, Title: c.Title, Detail: c.Detail})
	}
	return st
}

// trayBusy is what the tray shows of the pipeline's state: working from the
// moment speech is transcribed until the reply, then speaking it.
func trayBusy(s core.State) platform.TrayBusy {
	switch s {
	case core.Transcribing, core.Routing, core.Cleaning, core.Inserting, core.Acknowledging,
		core.FastPath, core.Thinking, core.RunningTool:
		return platform.TrayWorking
	case core.Replying:
		return platform.TraySpeaking
	}
	return platform.TrayIdle
}

// SetListening implements platform.TrayHost. Switching on also opens the
// microphone again after a stop, as pressing a push-to-talk key does.
func (h *trayHost) SetListening(on bool) {
	h.p.SetWakeListening(on)
	if on {
		h.p.Unmute()
	}
}

// SetQuiet implements platform.TrayHost.
func (h *trayHost) SetQuiet(on bool) { h.p.SetQuiet(on) }

// StopEverything implements platform.TrayHost.
func (h *trayHost) StopEverything() { h.p.Stop() }

// Answer implements platform.TrayHost. A click on the tray menu is a physical
// click (ADR-0039), so it answers a click-only confirmation too.
func (h *trayHost) Answer(id string, allow bool) {
	if err := h.broker.Answer(id, allow, permissions.HowClick); err != nil {
		h.logf("tray: confirmation %s: %v", id, err)
	}
}

// OpenSettings implements platform.TrayHost: it opens the settings page with
// the platform launcher, if settingsURL gives one, and does nothing if not.
// The launcher can wait a few seconds for the browser, so it runs in the
// background.
func (h *trayHost) OpenSettings(page string) {
	u := settingsPageURL(h.settings(), page)
	if u == "" {
		return
	}
	if h.open != nil {
		go func() {
			if err := h.open(page); err != nil {
				h.logf("tray: could not open the settings page: %v", err)
			}
		}()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := h.launcher.OpenURL(ctx, u); err != nil {
			h.logf("tray: could not open the settings page: %v", err)
		}
	}()
}

// settingsPageURL is base with the page's fragment: base for the settings page
// itself, base + "#plugins" for the plugins section. "" if there is no base.
func settingsPageURL(base, page string) string {
	if base == "" {
		return ""
	}
	if page == "" {
		return base
	}
	if base[len(base)-1] != '/' {
		base += "/"
	}
	return base + "#" + page
}

// Quit implements platform.TrayHost.
func (h *trayHost) Quit() { h.quit() }

// trayRefreshTopics are the bus topics after which the tray reads its state
// again. The microphone status needs none: it arrives through SetTray.
var trayRefreshTopics = map[string]bool{
	core.StateChanged.Name():            true,
	core.ListeningChanged.Name():        true,
	core.StopDone.Name():                true,
	permissions.ConfirmRequested.Name(): true,
	permissions.ConfirmResolved.Name():  true,
}

// startTray shows the tray icon when the platform has one and ui.tray is on.
// It returns a function that asks for a refresh (for a change the bus does not
// carry, such as the persona), or nil with no tray. The icon goes when ctx ends.
// A failure only costs the icon, so it is logged.
func startTray(ctx context.Context, bg *sync.WaitGroup, cfg *config.Config, b *bus.Bus, host platform.TrayHost, n platform.Notifier, logf func(string, ...any)) func() {
	if !cfg.Bool("ui.tray") {
		return nil
	}
	tm, ok := n.(platform.TrayMenu)
	if !ok {
		return nil
	}
	refresh, err := tm.StartTray(ctx, host)
	if err != nil {
		logf("tray icon unavailable: %v", err)
		return nil
	}
	sub := bus.SubscribeAll(b, 64)
	bg.Go(func() {
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.C():
				if !ok {
					return
				}
				if trayRefreshTopics[ev.Topic] {
					refresh()
				}
			}
		}
	})
	return refresh
}
