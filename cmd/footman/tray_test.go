package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/platform"
	platformfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
	speechfake "github.com/irobinson010/footman/internal/speech/fake"
)

type trayRig struct {
	host   *trayHost
	p      *core.Pipeline
	broker *permissions.Broker
	b      *bus.Bus
	quit   chan struct{}
	url    string
	launch *recordLauncher
	logged chan string
}

// recordLauncher is a platform.Launcher that records the URLs it is asked to
// open, and never touches the desktop.
type recordLauncher struct {
	platform.Launcher
	urls chan string

	mu  sync.Mutex
	err error
}

func (l *recordLauncher) setErr(err error) {
	l.mu.Lock()
	l.err = err
	l.mu.Unlock()
}

func (l *recordLauncher) OpenURL(_ context.Context, u string) error {
	l.mu.Lock()
	err := l.err
	l.mu.Unlock()
	l.urls <- u
	return err
}

func newTrayRig(t *testing.T, withWake bool) *trayRig {
	t.Helper()
	plat, err := platformfake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	stt, _ := speechfake.NewSTT(registry.Map(nil))
	b := bus.New()
	t.Cleanup(b.Close)
	deps := core.Deps{Bus: b, Platform: plat, STT: stt}
	if withWake {
		w, _ := speechfake.NewWakeWord(registry.Map(nil))
		deps.Wake = w
	}
	p, err := core.New(deps, core.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	broker := &permissions.Broker{Bus: b, Timeout: time.Minute}
	t.Cleanup(broker.Close)
	r := &trayRig{p: p, broker: broker, b: b, quit: make(chan struct{}), launch: &recordLauncher{urls: make(chan string, 4)}, logged: make(chan string, 8)}
	r.host = &trayHost{
		p: p, broker: broker, launcher: r.launch,
		settings: func() string { return r.url },
		quit:     func() { close(r.quit) },
		logf: func(f string, _ ...any) {
			select {
			case r.logged <- f:
			default:
			}
		},
	}
	return r
}

func TestTrayHostState(t *testing.T) {
	r := newTrayRig(t, true)
	r.p.SetPersona(core.Persona{ID: "ashford", Name: "Ashford"})
	st := r.host.State()
	if st.Persona != "Ashford" || !st.WakeAvailable || !st.Listening || st.Quiet || st.SettingsAvailable || st.Busy != platform.TrayIdle || len(st.Pending) != 0 {
		t.Errorf("state = %+v", st)
	}
	r.url = "http://127.0.0.1:7878/"
	r.p.SetQuiet(true)
	if st := r.host.State(); !st.SettingsAvailable || !st.Quiet {
		t.Errorf("state = %+v", st)
	}
}

func TestTrayHostWithoutWakeEngine(t *testing.T) {
	r := newTrayRig(t, false)
	if st := r.host.State(); st.WakeAvailable || st.Listening {
		t.Errorf("state = %+v", st)
	}
}

func TestTrayHostListeningSwitchAndStop(t *testing.T) {
	r := newTrayRig(t, true)
	r.host.SetListening(false)
	if st := r.host.State(); st.Listening {
		t.Error("still listening after SetListening(false)")
	}
	r.host.SetListening(true)
	if st := r.host.State(); !st.Listening {
		t.Error("not listening after SetListening(true)")
	}
	// A stop mutes the microphone: not listening, though the switch is on.
	r.host.StopEverything()
	if !r.p.Muted() || r.host.State().Listening {
		t.Errorf("after a stop: muted %v, state %+v", r.p.Muted(), r.host.State())
	}
	// Switching listening on opens it again; the switch itself was never off.
	r.host.SetListening(true)
	if r.p.Muted() || !r.host.State().Listening {
		t.Errorf("after switching on: muted %v, state %+v", r.p.Muted(), r.host.State())
	}
}

func TestTrayHostQuietPublishesAChange(t *testing.T) {
	r := newTrayRig(t, true)
	sub := bus.Subscribe(r.b, core.ListeningChanged, 8)
	defer sub.Close()
	next := func() core.ListenSettings {
		t.Helper()
		select {
		case ev := <-sub.C():
			return ev.Data
		case <-time.After(5 * time.Second):
			t.Fatal("no pipeline.listening event")
		}
		return core.ListenSettings{}
	}
	r.host.SetQuiet(true)
	if got := next(); !got.Quiet || !got.Wake {
		t.Errorf("event = %+v", got)
	}
	r.host.SetListening(false)
	if got := next(); !got.Quiet || got.Wake {
		t.Errorf("event = %+v", got)
	}
	// Setting what already is publishes nothing.
	r.host.SetQuiet(true)
	r.host.SetListening(false)
	select {
	case ev := <-sub.C():
		t.Errorf("unexpected event %+v", ev.Data)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestTrayHostPendingAndAnswer(t *testing.T) {
	r := newTrayRig(t, true)
	done := make(chan permissions.Decision, 1)
	id, err := r.broker.Ask(permissions.Request{Kind: permissions.KindTool, Title: "Allow delete?", Detail: "delete /tmp/x"}, func(d permissions.Decision) { done <- d })
	if err != nil {
		t.Fatal(err)
	}
	st := r.host.State()
	if len(st.Pending) != 1 || st.Pending[0].ID != id || st.Pending[0].Title != "Allow delete?" || st.Pending[0].Detail != "delete /tmp/x" {
		t.Fatalf("pending = %+v", st.Pending)
	}
	r.host.Answer(id, true)
	select {
	case d := <-done:
		if !d.Allowed || d.How != permissions.HowClick {
			t.Errorf("decision = %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not answered")
	}
	if st := r.host.State(); len(st.Pending) != 0 {
		t.Errorf("still pending: %+v", st.Pending)
	}
	// An unknown ID is logged, not fatal.
	r.host.Answer("nope", true)
}

func TestTrayHostAnswersClickOnlyWithAClick(t *testing.T) {
	r := newTrayRig(t, true)
	done := make(chan permissions.Decision, 1)
	id, err := r.broker.Ask(permissions.Request{Kind: permissions.KindSetting, Title: "Allow it?", ClickOnly: true}, func(d permissions.Decision) { done <- d })
	if err != nil {
		t.Fatal(err)
	}
	r.host.Answer(id, false)
	select {
	case d := <-done:
		if d.Allowed || d.How != permissions.HowClick {
			t.Errorf("decision = %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not answered")
	}
}

func TestTrayHostQuit(t *testing.T) {
	r := newTrayRig(t, true)
	r.host.Quit()
	select {
	case <-r.quit:
	default:
		t.Error("Quit did not call quit")
	}
}

func TestTrayHostOpenSettings(t *testing.T) {
	r := newTrayRig(t, true)
	// No settings page: nothing is opened.
	r.host.OpenSettings(platform.TrayPageSettings)
	r.host.OpenSettings(platform.TrayPagePlugins)
	select {
	case u := <-r.launch.urls:
		t.Fatalf("opened %q with no settings page", u)
	case <-time.After(50 * time.Millisecond):
	}

	r.url = "http://127.0.0.1:7878/"
	for page, want := range map[string]string{
		platform.TrayPageSettings: "http://127.0.0.1:7878/",
		platform.TrayPagePlugins:  "http://127.0.0.1:7878/#plugins",
	} {
		r.host.OpenSettings(page)
		select {
		case u := <-r.launch.urls:
			if u != want {
				t.Errorf("page %q opened %q, want %q", page, u, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("page %q: nothing opened", page)
		}
	}

	// A launcher failure is logged, not fatal.
	r.launch.setErr(errors.New("no browser"))
	r.host.OpenSettings(platform.TrayPageSettings)
	<-r.launch.urls
	select {
	case l := <-r.logged:
		if !strings.Contains(l, "could not open the settings page") {
			t.Errorf("logged %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the failure was not logged")
	}
}

func TestSettingsPageURL(t *testing.T) {
	for _, c := range []struct{ base, page, want string }{
		{"", "", ""},
		{"", "plugins", ""},
		{"http://127.0.0.1:7878/", "", "http://127.0.0.1:7878/"},
		{"http://127.0.0.1:7878/", "plugins", "http://127.0.0.1:7878/#plugins"},
		{"http://127.0.0.1:7878", "plugins", "http://127.0.0.1:7878/#plugins"},
	} {
		if got := settingsPageURL(c.base, c.page); got != c.want {
			t.Errorf("settingsPageURL(%q, %q) = %q, want %q", c.base, c.page, got, c.want)
		}
	}
}

func TestSettingsURLFollowsTheServer(t *testing.T) {
	if got := settingsURL(nil); got != "" {
		t.Errorf("settingsURL with no server = %q, want \"\" (the tray items stay greyed out)", got)
	}
}

// With the real settings page the tray opens a signed-in link through the
// pipeline's hook, not the bare address.
func TestTrayHostOpensTheSettingsPageSignedIn(t *testing.T) {
	r := newTrayRig(t, true)
	r.url = "http://127.0.0.1:7381/"
	got := make(chan string, 4)
	r.host.open = func(page string) error { got <- page; return nil }
	r.host.OpenSettings(platform.TrayPagePlugins)
	r.host.OpenSettings(platform.TrayPageSettings)
	// The two opens run in the background, in either order.
	seen := map[string]int{}
	for range 2 {
		select {
		case page := <-got:
			seen[page]++
		case <-time.After(5 * time.Second):
			t.Fatal("the settings hook was not called")
		}
	}
	if seen["plugins"] != 1 || seen[""] != 1 {
		t.Errorf("opened sections %v, want plugins and the main page once each", seen)
	}
	select {
	case u := <-r.launch.urls:
		t.Errorf("the tray launched %q itself instead of using the signed-in link", u)
	case <-time.After(50 * time.Millisecond):
	}
	r.host.open = func(string) error { return errors.New("no browser") }
	r.host.OpenSettings(platform.TrayPageSettings)
	select {
	case l := <-r.logged:
		if !strings.Contains(l, "could not open the settings page") {
			t.Errorf("logged %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the failure was not logged")
	}
}

func TestTrayBusyMapping(t *testing.T) {
	want := map[core.State]platform.TrayBusy{
		core.Idle: platform.TrayIdle, core.Listening: platform.TrayIdle, core.FollowUp: platform.TrayIdle,
		core.Transcribing: platform.TrayWorking, core.Routing: platform.TrayWorking, core.Cleaning: platform.TrayWorking,
		core.Inserting: platform.TrayWorking, core.Acknowledging: platform.TrayWorking, core.FastPath: platform.TrayWorking,
		core.Thinking: platform.TrayWorking, core.RunningTool: platform.TrayWorking,
		core.Replying: platform.TraySpeaking,
	}
	for s := core.Idle; s <= core.FollowUp; s++ {
		if got, ok := want[s]; !ok {
			t.Errorf("state %s is not in the table", s)
		} else if trayBusy(s) != got {
			t.Errorf("trayBusy(%s) = %v, want %v", s, trayBusy(s), got)
		}
	}
}

// fakeTrayNotifier is a notifier with a tray.
type fakeTrayNotifier struct {
	platform.Notifier
	started int
	err     error
	refresh chan struct{}
}

func (n *fakeTrayNotifier) StartTray(_ context.Context, _ platform.TrayHost) (func(), error) {
	n.started++
	if n.err != nil {
		return nil, n.err
	}
	return func() { n.refresh <- struct{}{} }, nil
}

func TestStartTray(t *testing.T) {
	cfg := func(on bool) *config.Config {
		c, err := config.Parse(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !c.Bool("ui.tray") {
			t.Fatal("ui.tray is not on by default")
		}
		if !on {
			c, err = config.Parse([]byte("[ui]\ntray = false\n"))
			if err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	r := newTrayRig(t, true)
	var wg sync.WaitGroup
	logged := make(chan string, 4)
	logf := func(f string, a ...any) { logged <- f }

	// Off: not started.
	n := &fakeTrayNotifier{refresh: make(chan struct{}, 8)}
	if got := startTray(context.Background(), &wg, cfg(false), r.b, r.host, n, logf); got != nil || n.started != 0 {
		t.Errorf("ui.tray off: refresh %v, started %d", got != nil, n.started)
	}
	// A notifier with no tray: nothing.
	if got := startTray(context.Background(), &wg, cfg(true), r.b, r.host, &platformfake.Notifier{}, logf); got != nil {
		t.Error("a tray started on a notifier without one")
	}
	// A failure is logged and costs only the icon.
	bad := &fakeTrayNotifier{err: errors.New("no bus")}
	if got := startTray(context.Background(), &wg, cfg(true), r.b, r.host, bad, logf); got != nil {
		t.Error("refresh returned for a failed tray")
	}
	if l := <-logged; !strings.Contains(l, "tray icon unavailable") {
		t.Errorf("logged %q", l)
	}

	// On: bus events that change the menu refresh it; others do not.
	ctx, cancel := context.WithCancel(context.Background())
	refresh := startTray(ctx, &wg, cfg(true), r.b, r.host, n, logf)
	if refresh == nil || n.started != 1 {
		t.Fatalf("refresh %v, started %d", refresh != nil, n.started)
	}
	r.p.SetQuiet(true) // pipeline.listening
	select {
	case <-n.refresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh after quiet mode changed")
	}
	bus.Publish(r.b, core.Failed, core.Failure{Err: "x"}) // not a menu change
	bus.Publish(r.b, core.StopDone, core.Stopped{})
	select {
	case <-n.refresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh after a stop")
	}
	select {
	case <-n.refresh:
		t.Error("an unrelated topic refreshed the tray")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	wg.Wait()
}
