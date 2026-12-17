package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/audio"
	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/coaching"
	shellcmd "github.com/irobinson010/footman/internal/commands"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/filefind"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/inbox"
	"github.com/irobinson010/footman/internal/install"
	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/jobs/claudecode"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/claude"
	"github.com/irobinson010/footman/internal/llm/gemini"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/persona"
	"github.com/irobinson010/footman/internal/persona/clipbank"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins/host"
	plugininstall "github.com/irobinson010/footman/internal/plugins/install"
	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speaker"
	"github.com/irobinson010/footman/internal/speech"
	"github.com/irobinson010/footman/internal/speech/accel"
	"github.com/irobinson010/footman/internal/speech/sherpa"
	"github.com/irobinson010/footman/internal/store"
)

func init() {
	register(command{name: "daemon", summary: "run the footman service (normally started by the service manager)", run: cmdDaemon})
}

// fakeName is the registry name every area's fake registers under (ADR-0021).
const fakeName = "fake"

// defaultWake is the wake-word engine (no config key yet): the sherpa-onnx
// keyword spotter.
const defaultWake = sherpa.KWSName

// daemonOptions configure runDaemon.
type daemonOptions struct {
	socket     string
	configPath string
	dataDir    string
	// cacheDir is the cache folder (the Vulkan shader cache goes in it);
	// empty means the default.
	cacheDir string
	// modelsDir is the speech models folder; empty means <data>/models.
	modelsDir string
	// devFakes lets areas without a registered real implementation fall
	// back to their fakes, so the daemon runs on a machine (or in a build)
	// without platform or speech support. For development and tests only.
	devFakes bool

	// liveConfig, if set, returns the config as it is now, after reloads;
	// run sets it for the parts wired at start that follow live settings.
	liveConfig func() *config.Config

	// webPort overrides ui.web_port; 0 uses the config (or, with fakesOnly,
	// any free port, so a test never takes the real one).
	webPort int

	// Test hooks.
	// fakesOnly uses the fakes even where a real implementation is
	// registered, so tests never touch the desktop.
	fakesOnly bool
	// realSpeech, with fakesOnly, still uses the real speech-to-text and
	// VAD engines (for the native tests).
	realSpeech bool
	// hardware, if set, replaces accelerator detection.
	hardware func() accel.Hardware
	// deps, if set, edits the pipeline's dependencies after wiring, so a
	// test can swap in scripted fakes.
	deps func(*core.Deps)
	// ready, if set, is called once the socket is accepting connections.
	ready func()
}

func cmdDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	paths := defaultPaths()
	fs := flag.NewFlagSet("footman daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o daemonOptions
	fs.StringVar(&o.socket, "socket", defaultSocket(), "Unix socket to serve the local API on (or set $"+socketEnv+")")
	fs.StringVar(&o.configPath, "config", filepath.Join(paths.Config, "config.toml"), "config file")
	fs.StringVar(&o.dataDir, "data", paths.Data, "data directory (footman.db, models/)")
	o.cacheDir = paths.Cache
	fs.BoolVar(&o.devFakes, "dev-fakes", false, "DEVELOPMENT ONLY: use fake platform, speech, AI and worker implementations wherever no real one is registered")
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, "Usage: footman daemon [options]\n\nRuns the footman service in the foreground until SIGTERM or Ctrl-C.\n\nOptions:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if err := runDaemon(ctx, o, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "footman daemon:", err)
		return 1
	}
	return 0
}

// runDaemon wires config → store → bus → core pipeline → local API and serves
// until ctx is cancelled, then shuts down in reverse order.
func runDaemon(ctx context.Context, o daemonOptions, logw io.Writer) (err error) {
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(logw, "footman daemon: "+format+"\n", args...) }
	started := time.Now()
	// The tray's Quit ends the daemon the way SIGTERM does.
	ctx, quit := context.WithCancel(ctx)
	defer quit()

	// Refuse a socket path the OS cannot bind before starting anything, so
	// the microphone is not opened for a daemon that cannot serve.
	if err := api.CheckSocketPath(o.socket); err != nil {
		return err
	}
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(o.configPath), 0o700); err != nil {
		return fmt.Errorf("config directory: %w", err)
	}
	cfgFile := api.NewConfigFile(o.configPath, cfg)

	if err := os.MkdirAll(o.dataDir, 0o700); err != nil {
		return fmt.Errorf("data directory: %w", err)
	}
	st, err := store.Open(ctx, filepath.Join(o.dataDir, "footman.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, st.Close()) }()

	b := bus.New()
	defer b.Close()

	// The default persona gives the reply voice, the AI's system prompt and
	// the stock lines; the listening personas give the wake words (S3-07).
	personas := newPersonaWiring(o.dataDir, logf)
	current := personas.load(cfg)
	wakeWords := personaWakeWords(personas.cat, personas.userDir, cfg)
	o.liveConfig = cfgFile.Current
	deps, impl, reload, sttPath, err := wire(cfg, o, wakeWords, logf)
	if err != nil {
		return err
	}
	// Screen control (ADR-0062): with handsfree.accessibility on, the platform
	// carries the accessibility backend and the hands-free tools appear.
	deps.Platform = withAccessibility(deps.Platform, cfgFile.Current, logf)
	// Closed after the pipeline: this ends the desktop sessions (on Linux,
	// the RemoteDesktop portal session and the hotkeys' portal connection).
	defer closeIfCloser(deps.Platform)
	defer closeIfCloser(deps.Wake)
	if deps.Speaker != nil {
		defer closeIfCloser(deps.Speaker.Embedder)
		// The settings are read live, so a change applies at once.
		deps.Speaker.Live = func() speaker.Settings { return speakerSettings(cfgFile.Current()) }
		deps.Speaker.Logf = logf
		if err := deps.Speaker.Load(); err != nil {
			logf("voice profile not used: %v; with speaker.mode limit or owner-only, every voice is treated as unknown until you enroll again (footman voice enroll) or forget it (footman voice forget)", err)
		}
		// The voice profile is Footman's to remove (ADR-0023).
		if err := install.RecordIn(o.dataDir, install.Entry{Kind: install.KindTree, Group: install.GroupData, Path: filepath.Dir(deps.Speaker.Path)}); err != nil {
			logf("could not record the voice folder in the install receipt: %v", err)
		}
	}
	logSpeech(logf, o.dataDir, deps.STT, deps.VAD, deps.Wake)
	// Speech models unload when idle and load again on use
	// (speech.unload_after, ADR-0028).
	after := func() time.Duration { return unloadAfter(cfgFile.Current()) }
	models := manageSpeech(&deps, impl, reload, after)
	defer models.Close()
	// Text-to-speech: the persona's engine and voice, or the engine
	// speech.tts.engine names. Without one, replies are only shown.
	tts := newTTSEngines(reload.tts, idleOptions(after))
	models.addTTS(tts)
	engine, voice := ttsChoice(cfg, current)
	if err := tts.Use(engine, voice); err != nil {
		logf("text-to-speech unavailable, so replies are only shown (fix it and restart): %v", err)
	} else {
		deps.TTS, impl["tts"] = tts, tts.Current()
		personas.tts = tts
	}
	deps.Bus = b
	// The permission gate reads the policy live from the config (ADR-0038)
	// and asks the confirmation broker, which shows a notification with
	// Allow and Deny and answers `footman confirm` (ADR-0039). While it
	// waits, the persona asks the question aloud if the reply is spoken, and
	// a spoken yes or no answers it (ADR-0047).
	broker := &permissions.Broker{Bus: b, Logf: logf, Prompt: promptConfirm}
	defer broker.Close()
	gate := &permissions.Gate{Config: cfgFile.Current, Confirmer: broker}
	deps.Gate = gate
	// A voice refused by speaker recognition can be let in as a guest, by
	// a click only (ADR-0077).
	deps.Guests = broker
	// "open <file> and write" searches the home folder (ADR-0045).
	if home, err := os.UserHomeDir(); err == nil && deps.Finder == nil {
		deps.Finder = filefind.New(home)
	}
	// Commands for the owner (ADR-0076): real child processes, offered to
	// the AI only while commands.shell is not off.
	deps.Commands = shellcmd.Exec{}
	// Settings by voice: tightening applies at once, loosening asks the
	// broker for a click.
	settings := &core.Settings{Store: cfgFile, Bus: b, Confirm: broker}
	deps.Tools = append(deps.Tools, core.SettingsTools(settings)...)
	// Plugins (ADR-0053, ADR-0056): those installed with `footman plugin
	// install` and switched on, and the development plugins the config names.
	// Started on first use. An installed plugin whose approval still matches
	// its files runs at the levels its manifest declares; a development
	// plugin confirms every call unless it also has a matching approval
	// (ADR-0058). Each plugin gets its own settings as FOOTMAN_CONFIG_*
	// variables.
	pluginState := filepath.Join(o.dataDir, "plugins")
	var pipeline atomic.Pointer[core.Pipeline] // set once the pipeline exists
	showNotice := func(title, body string) {
		nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := broker.Notifier.Notify(nctx, platform.Notification{Title: title, Body: body}); err != nil {
			logf("plugins: %s: %s (no notification: %v)", title, body, err)
		}
	}
	plugs, err := host.New(host.Config{
		DevDir: expandHome(cfg.String("plugin_host.dev_dir")), Enabled: cfg.Strings("plugin_host.dev_enabled"),
		Installed: plugininstall.Enabled(cfg), Verify: plugininstall.Verifier(pluginState),
		Approve:  plugininstall.DirVerifier(pluginState),
		EnvFor:   plugininstall.EnvFunc(cfg, deps.Platform.Secrets()),
		StateDir: pluginState, CoreVersion: version, Logf: logf,
		Sandbox: pluginSandbox(cfg, o.dataDir, o.configPath, o.cacheDir, logf),
		Confirm: permissions.PluginConfirm(broker),
		Announce: pluginAnnounce(func(text string) bool {
			if p := pipeline.Load(); p != nil {
				return p.SpeakNotice(text)
			}
			return false
		}, showNotice),
		Events: pluginEvents{b: b},
		Notify: func(text string) { showNotice("Footman", text) },
		// ADR-0087: the notification inbox for a plugin whose manifest names
		// its sources, a page opened during one of its Act calls on a host
		// its manifest names, and the secrets it keeps itself.
		Notifications: pluginInbox(func() inboxReader {
			if p := pipeline.Load(); p != nil {
				return p
			}
			return nil
		}),
		OpenURL: func(ctx context.Context, _ string, u string) error {
			return deps.Platform.Launcher().OpenURL(ctx, u)
		},
		SetSecret: plugininstall.SecretKeeper(plugininstall.Store{ConfigPath: o.configPath, Secrets: deps.Platform.Secrets()}, pluginState, o.dataDir),
	})
	if err != nil {
		return err
	}
	defer func() { _ = plugs.Close() }()
	if err := plugs.Load(ctx); err != nil {
		logf("plugins: %v", err)
	}
	deps.Tools = append(deps.Tools, plugs.Tools()...)
	if len(plugs.Status()) > 0 {
		// The plugins' data folders and tool caches are Footman's to remove.
		if err := install.RecordIn(o.dataDir, install.Entry{Kind: install.KindTree, Group: install.GroupData, Path: filepath.Join(o.dataDir, "plugins")}); err != nil {
			logf("could not record the plugin folder in the install receipt: %v", err)
		}
	}
	if o.deps != nil {
		o.deps(&deps)
	}
	broker.Notifier = deps.Platform.Notifier()
	if o.devFakes {
		logf("WARNING: running with --dev-fakes; fakes stand in for: %v", fakedAreas(impl))
	}

	pcfg := pipelineConfig(cfg)
	if !o.fakesOnly {
		// A daemon started at login may start before the desktop's
		// shortcut service and sound server, and they can restart later:
		// keep registering the hotkeys and opening the microphone rather
		// than stopping for the whole run (the tests' fakes end at once).
		pcfg.Reconnect, pcfg.Logf = time.Second, logf
	}
	// "Ashford, open YouTube" must lose "Ashford", as the spotter heard it.
	pcfg.WakeWords = routerWakeWords(wakeWords)
	pcfg.FastRules = append([]core.FastRule{
		core.SettingsRule(settings),
		core.ProfileRule(settings), // "work mode", "back to normal" (ADR-0085)
		core.PersonaRule(switcher{w: personas, settings: settings}),
		core.SettingsUIRule(), // "open settings", "show plugins" (ADR-0072)
	}, core.DefaultFastRules(nil)...)
	// Phrases from plugins' [[tools]] go after the built-in rules, and never
	// shadow them (ADR-0058). The tool still passes the permission gate.
	toolRules, badPhrases := core.ToolPhraseRules(deps.Tools, pcfg.FastRules)
	logRejected(logf, badPhrases)
	pcfg.FastRules = append(pcfg.FastRules, toolRules...)
	if pcfg.Mic == "" && cfg.Bool("audio.prefer_echo_cancel") {
		if devs, err := deps.Platform.Audio().Inputs(ctx); err == nil {
			if d, ok := echoCancelSource(devs); ok {
				logf("using echo-cancelling microphone %q", d.Name)
				pcfg.Mic = d.ID
			}
		}
	}
	// The clip bank (S3-03, ADR-0040) pre-renders the persona's short
	// lines with the CPU voice into <cache>/clips and plays the
	// acknowledgement from memory.
	bank := clipbank.New(clipbank.Options{
		Dir: clipsDir(o), TTS: deps.TTS,
		Log: slog.New(slog.NewTextHandler(logw, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	defer bank.Close()
	if err := install.RecordIn(o.dataDir, install.Entry{Kind: install.KindTree, Group: install.GroupCache, Path: clipsDir(o)}); err != nil {
		logf("could not record the clip cache in the install receipt: %v", err)
	}
	pcfg.Ack = bank
	// The persona's "done" line is the cue when a dictation session ends.
	pcfg.StopCue = bankLine{bank, persona.Done}
	p, err := core.New(deps, pcfg)
	if err != nil {
		return err
	}
	defer p.Close()
	pipeline.Store(p)
	// A spoken yes or no answers a pending confirmation, unless it is
	// click-only (ADR-0047); the action log records the path as "voice".
	p.SetConfirmAnswerer(func(id string, allow bool) error {
		return broker.Answer(id, allow, permissions.HowVoice)
	})
	p.SetFollowUp(cfg.Bool("speech.followup.enabled"), followUpTimeout(cfg))
	// Speech coaching (ADR-0086): numbers only, in footman.db, while
	// coaching.enabled is on.
	coach := &coaching.Coach{Store: st, Settings: func() coaching.Settings { return coaching.SettingsFrom(cfgFile.Current()) }}
	p.SetCoaching(coachingConfig(cfg, coach))
	// From here on the persona follows the config: the pipeline's voice,
	// prompt and lines, the wake words, and the clip bank.
	personas.OnChange(func(c PersonaChange) {
		bank.Set(clipbank.Target{Pack: c.Pack, Voice: c.Voice, Address: c.Address, Lang: c.Config.String("user.language")})
	})
	personas.pipeline = p
	if ws, ok := deps.Wake.(*wakeSwitch); ok {
		personas.wake = ws
	}
	personas.apply(cfg)
	// What the AI is told about this computer (ADR-0043): collected once,
	// given while context.cloud (or .local) includes "system".
	facts := &lateFacts{f: machineFacts(ctx, deps.Platform, logf)}
	p.SetSystemContext(systemContext(cfg, facts.get()))
	p.SetWebSearch(cfg.Bool("ai.web_search"))

	var bg sync.WaitGroup
	defer bg.Wait()
	bctx, stopBG := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBG()
	// Started before the desktop imported its variables, the facts lack the
	// desktop and session: look again for a while.
	if f := facts.get(); !o.fakesOnly && (f.Desktop == "" || f.Session == "") {
		bg.Go(func() {
			facts.watch(bctx, lateFactsEvery, lateFactsFor, func() platform.SystemFacts {
				return machineFacts(bctx, deps.Platform, logf)
			}, func(f platform.SystemFacts) {
				p.SetSystemContext(systemContext(cfgFile.Current(), f))
				logf("system facts: desktop %s, %s session (known since start-up finished)", f.Desktop, f.Session)
			})
		})
	}
	// The outcome of a clicked setting change is shown as a notification.
	settings.Told = func(text string) {
		if _, err := broker.Notifier.Notify(bctx, platform.Notification{Title: "Footman", Body: text}); err != nil && bctx.Err() == nil {
			logf("settings: %s (no notification: %v)", text, err)
		}
	}

	// The action log records every action from the bus; it stops (writing
	// what it has received) before the store closes.
	actionLog := &permissions.Log{Store: st, Config: cfgFile.Current, Logf: logf}
	defer actionLog.Watch(b)()
	// Retention: prune old history and action-log rows now and daily.
	bg.Go(func() { permissions.Retain(bctx, st, cfgFile.Current, permissions.PruneEvery, logf) })

	// Coaching: keep the numbers of each of the owner's dictations, and
	// count corrections against the last one; old numbers are pruned daily.
	samples := bus.Subscribe(b, core.Coached, 64)
	defer samples.Close()
	bg.Go(func() {
		for ev := range samples.C() {
			if err := recordCoaching(bctx, coach, ev.Data); err != nil && bctx.Err() == nil {
				logf("coaching: %v", err)
			}
		}
	})
	bg.Go(func() { coach.Retain(bctx, coaching.PruneEvery, logf) })

	// History: keep transcripts when the config says so.
	transcripts := bus.Subscribe(b, core.Transcribed, 64)
	defer transcripts.Close()
	bg.Go(func() {
		for ev := range transcripts.C() {
			if ev.Data.Audio > 0 {
				logf("turn %d: transcribed %.1f s of speech in %d ms", ev.Data.Turn, ev.Data.Audio.Seconds(), ev.Data.Took.Milliseconds())
			}
			if cfgFile.Current().Bool("history.transcripts") {
				if _, err := st.AddHistory(bctx, "transcript", ev.Data.Text); err != nil {
					logf("history: %v", err)
				}
			}
		}
	})
	// Timings of each dictation, for the log (never the text).
	inserts := bus.Subscribe(b, core.Inserted, 64)
	defer inserts.Close()
	bg.Go(func() {
		for ev := range inserts.C() {
			d := ev.Data
			line := fmt.Sprintf("turn %d: %s %d characters in %d ms", d.Turn, d.Method, len([]rune(d.Text)), d.Took.Milliseconds())
			if d.Latency > 0 {
				line += fmt.Sprintf("; key up to text %d ms", d.Latency.Milliseconds())
			}
			logf("%s", line)
		}
	})
	// Whose voice each checked turn was (ADR-0077): who and the score.
	voices := bus.Subscribe(b, core.SpeakerChecked, 64)
	defer voices.Close()
	bg.Go(func() {
		for ev := range voices.C() {
			logf("%s", speakerLine(ev.Data))
		}
	})
	failures := bus.Subscribe(b, core.Failed, 64)
	defer failures.Close()
	bg.Go(func() {
		for ev := range failures.C() {
			logf("turn %d: %s", ev.Data.Turn, ev.Data.Err)
		}
	})
	// The wake word and how each turn ended, for the journal (never the
	// text).
	wakes := bus.Subscribe(b, core.WakeHeard, 64)
	defer wakes.Close()
	bg.Go(func() {
		for ev := range wakes.C() {
			logf("wake word heard: %s", ev.Data.Keyword)
		}
	})
	expired := bus.Subscribe(b, core.WakeExpired, 64)
	defer expired.Close()
	bg.Go(func() {
		for range expired.C() {
			logf("wake word not followed by a command; dropped")
		}
	})
	rejected := bus.Subscribe(b, core.WakeRejected, 64)
	defer rejected.Close()
	bg.Go(func() {
		for ev := range rejected.C() {
			logf("%s", wakeRejectedLine(ev.Data))
		}
	})
	timings := bus.Subscribe(b, core.Timing, 64)
	defer timings.Close()
	bg.Go(func() {
		for ev := range timings.C() {
			logf("%s", timingLine(ev.Data))
		}
	})
	outcomes := bus.Subscribe(b, core.TurnDone, 64)
	defer outcomes.Close()
	bg.Go(func() {
		for ev := range outcomes.C() {
			logf("%s", outcomeLine(ev.Data))
		}
	})
	// Notifications (ADR-0054): only counts are logged, never the text.
	inboxes := bus.Subscribe(b, core.InboxChanged, 64)
	defer inboxes.Close()
	bg.Go(func() {
		for ev := range inboxes.C() {
			logf("notification from %s kept (%d kept, %d unread)", ev.Data.Source, ev.Data.Total, ev.Data.Unread)
		}
	})
	announced := bus.Subscribe(b, core.InboxAnnounced, 64)
	defer announced.Close()
	bg.Go(func() {
		for ev := range announced.C() {
			a := ev.Data
			if a.Reason != "" {
				logf("notifications: %d not announced (%s)", a.Count, a.Reason)
			} else {
				logf("notifications: %d announced (%s)", a.Count, a.Result)
			}
		}
	})
	applyNotifications := func(c *config.Config) {
		if err := p.SetNotifications(notifyConfig(c)); err != nil {
			logf("notifications are on but cannot be watched here: %v", err)
		}
	}
	applyNotifications(cfg)

	// Pick up edits to the config file (by hand, config.set or voice): the
	// reply policy and the persona apply at once; other pipeline settings
	// are read at start for now. The API sees the new values at once.
	bg.Go(func() {
		config.Watch(bctx, o.configPath, config.WatchOptions{}, func(c *config.Config, err error) {
			if err != nil {
				logf("config not reloaded: %v", err)
				return
			}
			old := cfgFile.Current()
			cfgFile.Replace(c)
			p.SetReplyPolicy(c.String("replies.speak"), c.String("replies.quiet_hours"))
			p.SetReplyNotify(c.Bool("replies.notify"))
			p.SetDictation(dictationConfig(c))
			p.SetKeys(core.KeysConfig{Deny: c.Strings("keys.deny")})
			p.SetHandsFree(handsFreeConfig(c))
			p.SetFiles(filesConfig(c))
			p.SetReading(readingConfig(c))
			p.SetCommands(commandsConfig(c))
			p.SetNet(netConfig(c))
			p.SetFollowUp(c.Bool("speech.followup.enabled"), followUpTimeout(c))
			p.SetCoaching(coachingConfig(c, coach))
			// A shorter coaching.retention_days takes effect now, not at
			// the next daily prune.
			if _, err := coach.Prune(bctx); err != nil && bctx.Err() == nil {
				logf("coaching retention: %v", err)
			}
			p.SetContext(contextTurns(c), contextTTL(c))
			applyNotifications(c)
			p.SetEarcon(c.Bool("speech.wake.earcon"))
			p.SetWakeDebug(c.Bool("speech.wake.debug"))
			personas.apply(c)
			p.SetSystemContext(systemContext(c, facts.get()))
			p.SetWebSearch(c.Bool("ai.web_search"))
			// Changes made through config.set or by voice are already in
			// old, so only hand edits show up here.
			permissions.PublishConfigChanges(b, old, c, core.ActorOwner, permissions.HowAuto, "config file edited")
		})
	})

	// Get the permission to type and paste, and the session that does it,
	// now rather than at the first dictation (ADR-0030).
	if is, ok := deps.Platform.Input().(platform.InputSetup); ok && deps.VAD != nil {
		bg.Go(func() {
			if err := is.PrepareInsert(bctx); err != nil && bctx.Err() == nil {
				logf("text insertion not ready yet (it is tried again at the first dictation): %v", err)
			}
		})
	}

	// The settings page, on 127.0.0.1 only (ADR-0072), reached by voice
	// ("open settings"), `footman ui` and the tray menu.
	web := startWebUI(bctx, &bg, cfg, o, deps.Platform.Secrets(), logf)
	p.SetSettingsOpener(settingsOpener(web, deps.Platform.Launcher))

	// The tray icon (ADR-0071): the microphone status, a menu and the stop.
	host := &trayHost{
		p: p, broker: broker, launcher: deps.Platform.Launcher(), quit: quit, logf: logf,
		settings: func() string { return settingsURL(web) },
		// Settings and Plugins open the page signed in, with a one-time link.
		open: func(page string) error { return p.OpenSettings(page) },
	}
	if refresh := startTray(bctx, &bg, cfg, b, host, deps.Platform.Notifier(), logf); refresh != nil {
		personas.OnChange(func(PersonaChange) { refresh() })
	}

	// The microphone and hotkeys, when there is a VAD to split speech.
	if deps.VAD != nil {
		bg.Go(func() {
			if err := p.Run(bctx); err != nil && !errors.Is(err, context.Canceled) {
				logf("pipeline stopped: %v", err)
			} else if err == nil {
				logf("microphone stream ended; the API keeps serving")
			}
		})
	} else {
		logf("no VAD available: the microphone is not used; text commands still work")
	}

	srv := api.NewServer()
	apiDeps := api.Deps{Pipeline: p, Bus: b, Config: cfgFile, Actions: st, Confirm: broker, STT: deps.STT, VAD: deps.VAD, Models: models.Status, Info: api.Info{
		Version: version, Started: started, DevFakes: o.devFakes, Implementations: impl, STTPath: sttPath,
		Socket: o.socket, ConfigPath: o.configPath, Hotkeys: hotkeyInfo(pcfg),
		Accessibility: accessibilityStatus(deps.Platform, cfgFile.Current, a11yEnvFor(deps.Platform)),
	}}
	if web != nil {
		apiDeps.UI = web
	}
	if deps.Speaker != nil {
		apiDeps.Voice = deps.Speaker
	}
	apiDeps.Coach = coach
	api.Register(srv, apiDeps)
	l, err := api.Listen(o.socket)
	if err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	logf("listening on %s", o.socket)
	if o.ready != nil {
		o.ready()
	}

	select {
	case <-ctx.Done():
		logf("shutting down")
	case err := <-served:
		srv.Close()
		return fmt.Errorf("local API stopped: %w", err)
	}
	// Reverse order: stop taking requests (cancelling those in flight),
	// then the microphone loop and background work; the deferred calls
	// close the pipeline (cancelling jobs), the bus and the store.
	srv.Close()
	if err := <-served; !errors.Is(err, api.ErrServerClosed) {
		logf("local API: %v", err)
	}
	stopBG()
	return nil
}

// wire picks an implementation for every area from the registries: the one
// the config names when it is registered, otherwise (with devFakes) the fake.
// Speech-to-text "auto" (the default) is resolved by planSTT. It returns the
// pipeline dependencies (without the bus), per area the name of what it
// chose ("" for none), and a function giving a line saying which speech-to-text path it took
// (engine, model, accelerator, and the fallback if the GPU did not open),
// as a function because a reload can change it.
func wire(cfg *config.Config, o daemonOptions, wakeWords []string, logf func(string, ...any)) (d core.Deps, impl map[string]string, rl reloaders, sttPath func() string, err error) {
	impl = map[string]string{}
	devFakes, fakesOnly := o.devFakes || o.fakesOnly, o.fakesOnly
	name := func(want string) string {
		if fakesOnly {
			return fakeName
		}
		return want
	}
	speechName := name
	if o.realSpeech {
		speechName = func(want string) string { return want }
	}
	dirs := speechDirs{models: o.modelsDir, cache: o.cacheDir}
	if dirs.models == "" {
		dirs.models = modelsDir(o.dataDir)
	}
	if dirs.cache == "" {
		dirs.cache = defaultPaths().Cache
	}
	hw := o.hardware
	if hw == nil {
		hw = accel.Detect
	}
	defer func() {
		if err != nil {
			closeIfCloser(d.STT)
			closeIfCloser(d.VAD)
			closeIfCloser(d.Wake)
		}
	}()

	// Only the speech engines take options from config so far; every other
	// factory gets none.
	if d.Platform, impl["platform"], err = pick(platform.Platforms, name(runtime.GOOS), nil, devFakes); err != nil {
		return d, nil, rl, nil, err
	}

	// Speech-to-text: "auto" and the native engines go through planSTT.
	sttWhat := "speech-to-text engine " + cfg.String("speech.stt.engine")
	plan := sttPlan{name: fakeName}
	if speechName("") != fakeName {
		if p, perr := planSTT(cfg, dirs, hw); perr != nil {
			sttWhat = "speech-to-text engine (" + perr.Error() + ")"
			plan = sttPlan{}
		} else {
			plan = p
			logf("speech-to-text: %s", describePlan(plan))
		}
	}
	src := &sttSource{cfg: cfg, dirs: dirs, hw: hw, avail: accel.Engines(), first: plan, logf: logf,
		open: func(p sttPlan) (speech.STT, string, error) { return pick(speech.STTs, p.name, p.opts, devFakes) }}
	opened, err := src.Open()
	if err != nil {
		return d, nil, rl, nil, fmt.Errorf("%w\n(for development, run with --dev-fakes to use fakes)", err)
	}
	d.STT, impl["stt"], plan, sttPath = opened.stt, opened.impl, opened.plan, src.Path
	// The VAD is optional: without it the microphone is not used.
	vadName := speechName(defaultVAD)
	vadOpts := vadOptions(vadName, dirs, cfg.Float("speech.vad.min_silence"))
	if d.VAD, impl["vad"], err = pick(speech.VADs, vadName, vadOpts, devFakes); err != nil {
		logf("VAD unavailable: %v", err)
		d.VAD, impl["vad"], err = nil, "", nil
	}

	if src.first.choice != nil {
		// Chosen by hardware: reloads fall back to the CPU as the start does.
		rl.stt, rl.sttEngine = src.Reload, src.Engine
	} else {
		rl.stt = reloader(speech.STTs, impl["stt"], plan.opts)
	}
	rl.vad = reloader(speech.VADs, impl["vad"], vadOpts)

	if cfg.Bool("input.wake_word") {
		// Like the VAD, the wake word is optional: without its model the
		// hotkeys still work. Its words change with the personas, so the
		// engine is behind a wakeSwitch that builds a new one then.
		var w speech.WakeWord
		if w, impl["wake"], err = pick(speech.WakeWords, name(defaultWake), wakeOptions(name(defaultWake), dirs, cfg, wakeWords), devFakes); err != nil {
			logf("wake word unavailable: %v", err)
			w, impl["wake"], err = nil, "", nil
		}
		if w != nil {
			wakeImpl := impl["wake"]
			d.Wake = &wakeSwitch{cur: w, words: wakeWords, build: func(words []string) (speech.WakeWord, error) {
				return speech.WakeWords.New(wakeImpl, wakeOptions(wakeImpl, dirs, cfg, words))
			}}
		}
	} else {
		impl["wake"] = ""
	}
	// Speaker recognition (ADR-0077): optional; its model loads on first
	// use.
	var why string
	if d.Speaker, impl["speaker"], why = newRecognizer(name(defaultSpeaker), dirs, o.dataDir, devFakes); d.Speaker == nil {
		logf("speaker recognition unavailable: %s", why)
	} else if why != "" {
		logf("speaker recognition cannot check voices: %s; with a voice profile and speaker.mode limit or owner-only, every voice it cannot check is treated as unknown until this is fixed", why)
	}
	// Text-to-speech is built after wiring, for the persona's engine (see
	// ttsEngines); it is optional, as replies can be shown instead.
	rl.tts = func(engine string, v speech.Voice) (speech.TTS, string, error) {
		return pick(speech.TTSs, name(engine), ttsOptions(name(engine), dirs, v), devFakes)
	}
	if d.LLM, impl["llm"], err = pick(llm.Providers, name(cfg.String("ai.provider")), nil, devFakes); err != nil {
		return d, nil, rl, nil, err
	}
	budget, err := newBudgetWiring(cfg, o, d.Platform, logf)
	if err != nil {
		return d, nil, rl, nil, fmt.Errorf("%w (delete that file to start the month's spend again from zero)", err)
	}
	if cfg.String("ai.provider") == claude.Name && (!devFakes || impl["llm"] != fakeName) {
		d.LLM, impl["llm"] = newClaude(cfg, d.Platform, budget.hook(claude.Name)), claude.Name
	}
	if n := cfg.String("ai.provider"); isHTTPProvider(n) && (!devFakes || impl["llm"] != fakeName) {
		d.LLM, impl["llm"] = newHTTPProvider(n, cfg, o.liveConfig, d.Platform, logf, budget.hook(n)), n
	}
	if cfg.String("ai.provider") == gemini.Name && (!devFakes || impl["llm"] != fakeName) {
		d.LLM, impl["llm"] = newGemini(cfg, d.Platform, budget.hook(gemini.Name)), gemini.Name
	}
	// Every real provider that is not one of the local-capable HTTP ones
	// sends to the cloud, so ai.mode offline and local-first refuse it
	// (ADR-0082); the HTTP ones check each connection themselves.
	if n := impl["llm"]; n != fakeName && !isHTTPProvider(n) {
		d.LLM = cloudOnly(d.LLM, n, liveMode(cfg, o.liveConfig))
	}
	// ai.budget.<provider>.*: a cloud provider stops at its monthly limit.
	d.LLM = budget.guard(d.LLM, impl["llm"])
	if d.Worker, impl["worker"], err = pick(jobs.Workers, name(cfg.String("jobs.worker")), nil, devFakes); err != nil {
		return d, nil, rl, nil, err
	}
	if cfg.String("jobs.worker") == claudecode.Name && (!devFakes || impl["worker"] != fakeName) {
		d.Worker, impl["worker"] = newClaudeCodeWorker(cfg, o.liveConfig, o.dataDir), claudecode.Name
	}
	if d.Worker != nil {
		// At most jobs.max_concurrent jobs run at once; the rest queue
		// (design §19).
		d.Worker = jobs.Limit(d.Worker, func() int { return int(liveCfg(cfg, o.liveConfig)().Int("jobs.max_concurrent")) })
	}

	// The pipeline cannot run without a platform and speech-to-text.
	for _, area := range []struct {
		key, what string
		names     []string
	}{
		{"platform", "platform " + runtime.GOOS, platform.Platforms.Names()},
		{"stt", sttWhat, speech.STTs.Names()},
	} {
		if impl[area.key] == "" {
			return d, nil, rl, nil, fmt.Errorf("this build has no %s (registered: %v); "+
				"for development, run with --dev-fakes to use fakes", area.what, area.names)
		}
	}
	return d, impl, rl, sttPath, nil
}

// pick builds the implementation registered as want, or the fake when want
// is not registered and devFakes is set. It returns the zero T and "" when
// neither is available.
func pick[T any](reg *registry.Registry[T], want string, opts registry.Config, devFakes bool) (T, string, error) {
	name := ""
	switch {
	case want != "" && reg.Has(want):
		name = want
	case devFakes && reg.Has(fakeName):
		name, opts = fakeName, nil
	default:
		var zero T
		return zero, "", nil
	}
	v, err := reg.New(name, opts)
	if err != nil {
		var zero T
		return zero, "", err
	}
	return v, name, nil
}

func fakedAreas(impl map[string]string) []string {
	var out []string
	for _, a := range []string{"platform", "stt", "vad", "wake", "tts", "llm", "worker", "speaker"} {
		if impl[a] == fakeName {
			out = append(out, a)
		}
	}
	return out
}

// pipelineConfig maps config keys to the pipeline's settings.
func pipelineConfig(cfg *config.Config) core.Config {
	mic := cfg.String("input.microphone")
	if mic == "default" {
		mic = ""
	}
	return core.Config{
		DictateHotkey:   cfg.String("input.dictate.key"),
		DictateMode:     core.TalkMode(cfg.String("input.dictate.mode")),
		CommandHotkey:   cfg.String("input.command.key"),
		CommandMode:     core.TalkMode(cfg.String("input.command.mode")),
		Mic:             mic,
		AGC:             cfg.Bool("audio.agc"),
		AGCMaxGainDB:    cfg.Float("audio.agc_max_gain_db"),
		Insert:          dictation.InsertMode(cfg.String("dictation.insert")),
		Language:        cfg.String("user.language"),
		NoCommands:      cfg.String("dictation.commands") == "off",
		NoTerminal:      !cfg.Bool("dictation.terminal_mode"),
		MinCommand:      core.DefaultMinCommand,
		VerifyWake:      cfg.Bool("speech.wake.verify"),
		Quiet:           cfg.Bool("replies.quiet"),
		Earcon:          audio.WakeEarcon(audio.CueRate),
		NotifyChime:     audio.NotifyChime(audio.CueRate),
		MissCue:         audio.MissCue(audio.CueRate),
		NoEarcon:        !cfg.Bool("speech.wake.earcon"),
		WakeDebug:       cfg.Bool("speech.wake.debug"),
		Speak:           cfg.String("replies.speak"),
		Notify:          cfg.Bool("replies.notify"),
		QuietHours:      cfg.String("replies.quiet_hours"),
		Dictation:       dictationConfig(cfg),
		Keys:            core.KeysConfig{Deny: cfg.Strings("keys.deny")},
		HandsFree:       handsFreeConfig(cfg),
		Files:           filesConfig(cfg),
		Reading:         readingConfig(cfg),
		Commands:        commandsConfig(cfg),
		Net:             netConfig(cfg),
		FollowUp:        cfg.Bool("speech.followup.enabled"),
		FollowUpTimeout: followUpTimeout(cfg),
		ContextTurns:    contextTurns(cfg),
		ContextTTL:      contextTTL(cfg),
	}
}

// commandsConfig maps the commands.* keys (ADR-0076). Commands run in the
// home folder with this process's environment minus Footman's secrets; a bad
// timeout falls back to the default, and one is never longer than ten
// minutes.
func commandsConfig(cfg *config.Config) core.CommandsConfig {
	timeout, err := time.ParseDuration(cfg.String("commands.timeout"))
	if err != nil || timeout <= 0 {
		timeout = shellcmd.DefaultTimeout
	}
	return core.CommandsConfig{
		Shell:   cfg.String("commands.shell"),
		Allow:   cfg.Strings("commands.allow"),
		Timeout: min(timeout, 10*time.Minute),
	}
}

// netConfig maps the net.* keys (ADR-0076).
func netConfig(cfg *config.Config) core.NetConfig {
	return core.NetConfig{PublicIPURL: cfg.String("net.public_ip_url")}
}

// expandHome turns a leading ~ into the home folder, so a setting can name a
// folder the way a shell would. Anything else is returned as it is.
func expandHome(p string) string {
	rest, ok := strings.CutPrefix(p, "~")
	if !ok || (rest != "" && rest[0] != '/') {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	return filepath.Join(home, rest)
}

// filesConfig maps the files.* keys (ADR-0067): a leading tilde in an extra
// folder is the home folder, and a bad timeout falls back to the default.
func filesConfig(cfg *config.Config) core.FilesConfig {
	fc := core.FilesConfig{Exclude: cfg.Strings("files.exclude"), MaxEntries: int(cfg.Int("files.max_entries"))}
	home, _ := os.UserHomeDir()
	for _, r := range cfg.Strings("files.extra_roots") {
		if rest, ok := strings.CutPrefix(r, "~"); ok && (rest == "" || rest[0] == '/') && home != "" {
			r = filepath.Join(home, rest)
		}
		fc.ExtraRoots = append(fc.ExtraRoots, r)
	}
	if d, err := time.ParseDuration(cfg.String("files.search_timeout")); err == nil && d > 0 {
		fc.Timeout = d
	}
	return fc
}

// readingConfig maps the reading.* keys (ADR-0070) and whether the AI's
// context policy (context.local for a local provider, else context.cloud) lets
// it see highlighted and copied text. Secret-shaped strings are hidden from
// what is spoken and from what the AI is given.
func readingConfig(cfg *config.Config) core.ReadingConfig {
	key := aiContextKey(cfg)
	list := cfg.Strings(key)
	return core.ReadingConfig{
		MaxChars:      int(cfg.Int("reading.max_chars")),
		TerminalLines: int(cfg.Int("reading.terminal_lines")),
		AIMaxChars:    int(cfg.Int("reading.ai_max_chars")),
		AISelection:   config.ContextAllows(list, "selection"),
		AIClipboard:   config.ContextAllows(list, "clipboard"),
		AIKey:         key,
		Redact:        permissions.Redact,
	}
}

// handsFreeConfig maps the handsfree.* keys for spoken text editing (ADR-0046,
// ADR-0060): the sensitive-field guard is built fresh from the config, so a
// change to the secret words or the denied apps applies at once, and so is
// whether the AI's context policy includes the screen item (section 9.3).
func handsFreeConfig(cfg *config.Config) core.HandsFreeConfig {
	// The recipes of ADR-0069: the built-in ones with the owner's file laid
	// over them. A bad file is reported and ignored, not a reason to fail.
	recipes, err := handsfree.LoadRecipes(cfg.String("handsfree.recipes_file"), handsfree.DefaultRecipes(),
		handsfree.NewDenyList(cfg.Strings("keys.deny")))
	if err != nil {
		fmt.Fprintf(os.Stderr, "footman: %v; using the built-in app recipes\n", err)
	}
	return core.HandsFreeConfig{
		Fallback: handsfree.FallbackConfig{Recipes: recipes, ClipboardApps: cfg.Strings("handsfree.clipboard_apps")},
		Edit: handsfree.EditConfig{
			LargeEdit:         int(cfg.Int("handsfree.large_edit_chars")),
			ReplaceAllConfirm: int(cfg.Int("handsfree.replace_all_confirm")),
			Mode:              handsfree.EditMode(cfg.String("handsfree.edit_mode")),
		},
		Numbers:    numbersConfig(cfg),
		Guard:      permissions.NewGuard(cfg),
		IsTerminal: permissions.IsTerminal,
		AIScreen:   config.ContextAllows(cfg.Strings(aiContextKey(cfg)), "screen"),
		Redact:     permissions.Redact,
	}
}

// numbersConfig maps handsfree.max_numbers and handsfree.numbers_timeout for
// the numbered overlay (ADR-0068).
func numbersConfig(cfg *config.Config) handsfree.NumbersConfig {
	nc := handsfree.NumbersConfig{Max: int(cfg.Int("handsfree.max_numbers"))}
	if d, err := time.ParseDuration(cfg.String("handsfree.numbers_timeout")); err == nil && d > 0 {
		nc.TTL = d
	}
	return nc
}

// dictationConfig maps the dictation.* keys for voice-started dictation
// (ADR-0045): a leading tilde in the notes folder is the home folder, and an
// idle timeout of 0s means never.
func dictationConfig(cfg *config.Config) core.DictationConfig {
	dc := core.DictationConfig{
		NotesDir:    cfg.String("dictation.notes_dir"),
		StopPhrases: cfg.Strings("dictation.stop_phrases"),
	}
	if rest, ok := strings.CutPrefix(dc.NotesDir, "~"); ok && (rest == "" || rest[0] == '/') {
		if home, err := os.UserHomeDir(); err == nil {
			dc.NotesDir = filepath.Join(home, rest)
		}
	}
	if d, err := time.ParseDuration(cfg.String("dictation.idle_timeout")); err == nil {
		dc.IdleTimeout = d
		if d == 0 {
			dc.IdleTimeout = -1
		}
	}
	return dc
}

// bankLine is a clip bank's lines of one kind as a core.AckSource.
type bankLine struct {
	bank *clipbank.Bank
	kind persona.Kind
}

func (b bankLine) Ack() (audio.Clip, bool) {
	c, _, ok := b.bank.Pick(b.kind)
	return c, ok
}

// followUpTimeout is speech.followup.timeout (validated as a duration).
func followUpTimeout(cfg *config.Config) time.Duration {
	d, err := time.ParseDuration(cfg.String("speech.followup.timeout"))
	if err != nil || d < 0 {
		return core.DefaultFollowUpTimeout
	}
	return d
}

// notifyConfig maps the notifications.* keys (ADR-0054). The retention is
// validated as a duration; a bad one falls back to the default.
func notifyConfig(cfg *config.Config) core.NotifyConfig {
	keepFor, err := time.ParseDuration(cfg.String("notifications.keep_for"))
	if err != nil || keepFor <= 0 {
		keepFor = inbox.DefaultTTL
	}
	return core.NotifyConfig{
		Enabled:    cfg.Bool("notifications.enabled"),
		Announce:   cfg.String("notifications.announce"),
		Apps:       cfg.Strings("notifications.apps"),
		QuietHours: cfg.String("notifications.quiet_hours"),
		Max:        int(cfg.Int("notifications.keep")),
		Retention:  keepFor,
	}
}

// contextTurns is ai.context.turns: how many exchanges the AI remembers.
func contextTurns(cfg *config.Config) int { return int(cfg.Int("ai.context.turns")) }

// contextTTL is ai.context.ttl (validated as a duration); 0s means the
// memory never expires, which core spells as a negative duration.
func contextTTL(cfg *config.Config) time.Duration {
	d, err := time.ParseDuration(cfg.String("ai.context.ttl"))
	switch {
	case err != nil || d < 0:
		return core.DefaultContextTTL
	case d == 0:
		return -1
	}
	return d
}

// clipsDir is where the clip bank caches its clips: <cache>/clips (in tests
// without a cache folder, <data>/cache/clips).
func clipsDir(o daemonOptions) string {
	cache := o.cacheDir
	if cache == "" {
		cache = filepath.Join(o.dataDir, "cache")
	}
	return filepath.Join(cache, "clips")
}

// promptConfirm is the broker's Prompt: as a confirmation is asked, the
// persona says the question when the reply is spoken, and listens for yes or
// no. Destructive actions are click-only: it says so instead (ADR-0047).
func promptConfirm(ctx context.Context, id string, r permissions.Request) func() {
	return core.PromptConfirm(ctx, core.ConfirmPrompt{
		ID: id, Question: r.Question, ClickOnly: r.ClickOnly, ClickLine: r.ClickLine, Level: r.Level.String(),
	})
}

// hotkeyInfo describes the push-to-talk keys for status.get.
func hotkeyInfo(c core.Config) []api.HotkeyInfo {
	var out []api.HotkeyInfo
	for _, k := range []struct {
		action, key string
		mode        core.TalkMode
	}{{"dictate", c.DictateHotkey, c.DictateMode}, {"command", c.CommandHotkey, c.CommandMode}} {
		if k.key == "" {
			continue
		}
		mode := k.mode
		if mode == "" {
			mode = core.HoldToTalk
		}
		out = append(out, api.HotkeyInfo{Action: k.action, Key: k.key, Mode: string(mode)})
	}
	return out
}

// wakeRejectedLine is the journal line for a wake the second stage dropped.
// With speech.wake.debug on, Text is the transcript, quoted and cut to
// wakeDebugMax characters; otherwise the text is never logged.
func wakeRejectedLine(r core.WakeRejection) string {
	line := fmt.Sprintf("turn %d: wake word not confirmed by speech-to-text (%s; %.1f s checked in %d ms), dropped",
		r.Turn, r.Reason, r.Audio.Seconds(), r.Took.Milliseconds())
	if r.Text != "" {
		line += fmt.Sprintf("; heard %q", truncateRunes(r.Text, wakeDebugMax))
	}
	return line
}

// wakeDebugMax is how many characters of a rejected wake's transcript the
// debug line keeps.
const wakeDebugMax = 60

// truncateRunes cuts s to n characters, ending it with an ellipsis if it was
// longer.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// timingLine is the journal line for where a spoken command's time went:
// wake word to end of speech, speech-to-text, then (counted from the end of
// speech) the acknowledgement, the AI's first token and the first spoken
// audio, and the whole wake-to-first-audio time. Steps that did not happen
// are left out. Never the text.
func timingLine(t core.TurnTiming) string {
	line := fmt.Sprintf("turn %d: timing (ms)", t.Turn)
	sep := ":"
	add := func(name string, d time.Duration) {
		if d > 0 {
			line += fmt.Sprintf("%s %s %d", sep, name, d.Milliseconds())
			sep = ","
		}
	}
	add("wake->speech end", t.WakeToEnd)
	add("transcribe", t.Transcribe)
	add("ack", t.Ack)
	add("first token", t.FirstToken)
	add("first audio", t.FirstAudio)
	if w := t.WakeToAudio(); w > 0 {
		line += fmt.Sprintf("; wake->first audio %d", w.Milliseconds())
	}
	return line
}

// outcomeLine is the journal line for how a turn ended: the trigger, the
// route, what handled a command, and the error, if any. Never the text.
func outcomeLine(o core.Outcome) string {
	line := fmt.Sprintf("turn %d: %s -> %s", o.Turn, o.Trigger, o.Route)
	if o.Handler != "" {
		line += " via " + o.Handler
	}
	if o.Err != "" {
		return line + ", failed: " + o.Err
	}
	return line + ", ok"
}
