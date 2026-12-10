//go:build linux

package linux

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

// fakeTrayHost is a platform.TrayHost that records what the tray does.
type fakeTrayHost struct {
	mu    sync.Mutex
	state platform.TrayState
	calls []string
}

func (h *fakeTrayHost) record(c string) {
	h.mu.Lock()
	h.calls = append(h.calls, c)
	h.mu.Unlock()
}

func (h *fakeTrayHost) set(f func(*platform.TrayState)) {
	h.mu.Lock()
	f(&h.state)
	h.mu.Unlock()
}

func (h *fakeTrayHost) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *fakeTrayHost) State() platform.TrayState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func (h *fakeTrayHost) SetListening(on bool) {
	h.record(map[bool]string{true: "listening on", false: "listening off"}[on])
	h.set(func(s *platform.TrayState) { s.Listening = on })
}

func (h *fakeTrayHost) SetQuiet(on bool) {
	h.record(map[bool]string{true: "quiet on", false: "quiet off"}[on])
	h.set(func(s *platform.TrayState) { s.Quiet = on })
}

func (h *fakeTrayHost) StopEverything() { h.record("stop") }

func (h *fakeTrayHost) Answer(id string, allow bool) {
	h.record(map[bool]string{true: "allow " + id, false: "deny " + id}[allow])
	h.set(func(s *platform.TrayState) {
		s.Pending = slices.DeleteFunc(slices.Clone(s.Pending), func(c platform.TrayConfirmation) bool { return c.ID == id })
	})
}

func (h *fakeTrayHost) OpenSettings(page string) { h.record("open " + page) }
func (h *fakeTrayHost) Quit()                    { h.record("quit") }

// fakeWatcher is org.kde.StatusNotifierWatcher.
type fakeWatcher struct{ registered chan string }

func (w *fakeWatcher) RegisterStatusNotifierItem(service string) *dbus.Error {
	w.registered <- service
	return nil
}

func startWatcher(t *testing.T, addr string) (*dbus.Conn, *fakeWatcher) {
	t.Helper()
	// The object is exported before the name is claimed, as a real watcher
	// does, so whoever sees the name appear can call it.
	c := serve(t, addr, "")
	w := &fakeWatcher{registered: make(chan string, 8)}
	if err := c.Export(w, sniWatcherPath, sniWatcherIface); err != nil {
		t.Fatal(err)
	}
	if r, err := c.RequestName(sniWatcherDest, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName = %v, %v", r, err)
	}
	return c, w
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitRegistered(t *testing.T, w *fakeWatcher) string {
	t.Helper()
	select {
	case s := <-w.registered:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the tray did not register with the watcher")
		return ""
	}
}

// trayFixture is a tray on a private bus with a fake watcher and a client.
type trayFixture struct {
	addr    string
	p       *Platform
	n       *Notifier
	host    *fakeTrayHost
	refresh func()
	client  *dbus.Conn
	service string
	watcher *fakeWatcher
	wconn   *dbus.Conn
}

func newTrayFixture(t *testing.T, st platform.TrayState) *trayFixture {
	t.Helper()
	f := &trayFixture{addr: startBus(t), host: &fakeTrayHost{state: st}}
	f.wconn, f.watcher = startWatcher(t, f.addr)
	f.p = newTestPlatform(t, f.addr, defaultRun)
	f.n = f.p.notifier
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var err error
	f.refresh, err = f.n.StartTray(ctx, f.host)
	if err != nil {
		t.Fatal(err)
	}
	f.service = waitRegistered(t, f.watcher)
	f.client = serve(t, f.addr, "")
	return f
}

func (f *trayFixture) item() dbus.BusObject { return f.client.Object(f.service, sniItemPath) }
func (f *trayFixture) menu() dbus.BusObject { return f.client.Object(f.service, menuPath) }

func (f *trayFixture) prop(t *testing.T, name string) dbus.Variant {
	t.Helper()
	v, err := f.item().GetProperty(sniItemIface + "." + name)
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return v
}

func (f *trayFixture) layout(t *testing.T) (uint32, menuLayout) {
	t.Helper()
	var rev uint32
	var l menuLayout
	if err := f.menu().Call(menuIface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &l); err != nil {
		t.Fatal(err)
	}
	return rev, l
}

func (l menuLayout) child(t *testing.T, i int) menuLayout {
	t.Helper()
	if i >= len(l.Children) {
		t.Fatalf("layout of %d has %d children, wanted #%d", l.ID, len(l.Children), i)
	}
	var c menuLayout
	if err := dbus.Store([]any{l.Children[i].Value()}, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *trayFixture) click(t *testing.T, id int32) {
	t.Helper()
	if err := f.menu().Call(menuIface+".Event", 0, id, "clicked", dbus.MakeVariant(""), uint32(0)).Err; err != nil {
		t.Fatalf("click %d: %v", id, err)
	}
}

func TestTrayRegistersAndExportsTheItem(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{Persona: "Ashford", WakeAvailable: true})
	if f.service == "" || f.service[:len("org.kde.StatusNotifierItem-")] != "org.kde.StatusNotifierItem-" {
		t.Errorf("registered as %q", f.service)
	}
	for name, want := range map[string]any{
		"Category": "ApplicationStatus", "Id": "footman", "Title": "Footman", "Status": "Active",
		"IconName": "microphone-sensitivity-muted", "ItemIsMenu": false, "Menu": dbus.ObjectPath(menuPath),
	} {
		if got := f.prop(t, name).Value(); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	var pm []sniPixmap
	if err := dbus.Store([]any{f.prop(t, "IconPixmap").Value()}, &pm); err != nil || len(pm) != len(pixmapSizes) {
		t.Errorf("IconPixmap = %v, %v", pm, err)
	}
	// The tooltip is (sa(iiay)ss).
	tip := f.prop(t, "ToolTip")
	if tip.Signature().String() != "(sa(iiay)ss)" {
		t.Errorf("ToolTip signature %s", tip.Signature())
	}
	if got, ok := tip.Value().([]any); !ok || got[2] != "Footman" || got[3] != "Ashford: Microphone off" {
		t.Errorf("ToolTip = %v", tip.Value())
	}
	// And the item is introspectable.
	var xml string
	if err := f.item().Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml); err != nil || !contains(xml, "Activate") {
		t.Errorf("introspection = %q, %v", xml, err)
	}
}

func TestTrayMenuOverDBus(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{Persona: "Ashford", WakeAvailable: true, Listening: true, SettingsAvailable: true})
	f.refresh()
	eventually(t, "the menu", func() bool { rev, _ := f.layout(t); return rev > 0 })
	_, root := f.layout(t)
	if root.ID != 0 || len(root.Children) != 9 {
		t.Fatalf("root = %d with %d children", root.ID, len(root.Children))
	}
	status := root.child(t, 0)
	if status.ID != idStatus || status.Props["label"].Value() != "Microphone off" || status.Props["enabled"].Value() != false {
		t.Errorf("status line = %+v", status)
	}
	listen := root.child(t, 1)
	if listen.Props["toggle-type"].Value() != "checkmark" || listen.Props["toggle-state"].Value() != int32(1) {
		t.Errorf("listening item = %+v", listen)
	}
	if sep := root.child(t, 4); sep.Props["type"].Value() != "separator" {
		t.Errorf("item 4 = %+v", sep)
	}

	// GetGroupProperties and GetProperty.
	var gp []menuProps
	if err := f.menu().Call(menuIface+".GetGroupProperties", 0, []int32{idQuit, 9999}, []string{"label"}).Store(&gp); err != nil {
		t.Fatal(err)
	}
	if len(gp) != 1 || gp[0].ID != idQuit || gp[0].Props["label"].Value() != "Quit Footman" {
		t.Errorf("GetGroupProperties = %+v", gp)
	}
	if v, err := f.menu().GetProperty(menuIface + ".Version"); err != nil || v.Value() != uint32(3) {
		t.Errorf("Version = %v, %v", v, err)
	}
	if err := f.menu().Call(menuIface+".GetProperty", 0, int32(9999), "label").Err; err == nil {
		t.Error("GetProperty of a missing item did not fail")
	}
}

func TestTrayMenuClicks(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true, Listening: true, SettingsAvailable: true})
	f.refresh()
	for _, c := range []struct {
		id   int32
		want string
	}{
		{idListen, "listening off"}, {idListen, "listening on"}, {idQuiet, "quiet on"}, {idQuiet, "quiet off"},
		{idStop, "stop"}, {idSettings, "open "}, {idPlugins, "open plugins"}, {idQuit, "quit"},
	} {
		f.click(t, c.id)
		if got := f.host.got(); got[len(got)-1] != c.want {
			t.Errorf("click %d: host saw %v, want last %q", c.id, got, c.want)
		}
	}
	n := len(f.host.got())
	// The status line, a separator, an unknown item and hover and open
	// events do nothing.
	f.click(t, idStatus)
	f.click(t, idSep1)
	if err := f.menu().Call(menuIface+".Event", 0, int32(9999), "clicked", dbus.MakeVariant(""), uint32(0)).Err; err == nil {
		t.Error("a click on an unknown item did not fail")
	}
	for _, ev := range []string{"opened", "closed", "hovered"} {
		if err := f.menu().Call(menuIface+".Event", 0, idQuit, ev, dbus.MakeVariant(""), uint32(0)).Err; err != nil {
			t.Errorf("%s: %v", ev, err)
		}
	}
	if got := f.host.got(); len(got) != n {
		t.Errorf("host saw extra calls: %v", got[n:])
	}
}

func TestTrayDisabledItemsDoNothing(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{}) // no wake engine, no settings page
	f.refresh()
	f.click(t, idListen)
	f.click(t, idSettings)
	f.click(t, idPlugins)
	if got := f.host.got(); len(got) != 0 {
		t.Errorf("disabled items acted: %v", got)
	}
}

func TestTrayEventGroup(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true})
	f.refresh()
	evs := []menuEvent{{idStop, "clicked", dbus.MakeVariant(""), 0}, {idQuiet, "clicked", dbus.MakeVariant(""), 0}}
	var bad []int32
	if err := f.menu().Call(menuIface+".EventGroup", 0, evs).Store(&bad); err != nil || len(bad) != 0 {
		t.Fatalf("EventGroup = %v, %v", bad, err)
	}
	if got := f.host.got(); !slices.Equal(got, []string{"stop", "quiet on"}) {
		t.Errorf("host saw %v", got)
	}
}

func TestTrayLeftClickTogglesListening(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true, Listening: true})
	if err := f.item().Call(sniItemIface+".Activate", 0, int32(1), int32(2)).Err; err != nil {
		t.Fatal(err)
	}
	if err := f.item().Call(sniItemIface+".Activate", 0, int32(1), int32(2)).Err; err != nil {
		t.Fatal(err)
	}
	// Middle click, scroll and the context-menu request do nothing.
	for _, m := range []string{"SecondaryActivate", "ContextMenu"} {
		if err := f.item().Call(sniItemIface+"."+m, 0, int32(1), int32(2)).Err; err != nil {
			t.Errorf("%s: %v", m, err)
		}
	}
	if err := f.item().Call(sniItemIface+".Scroll", 0, int32(1), "vertical").Err; err != nil {
		t.Error(err)
	}
	if got := f.host.got(); !slices.Equal(got, []string{"listening off", "listening on"}) {
		t.Errorf("host saw %v", got)
	}
}

func TestTrayLeftClickWithoutWakeEngineDoesNothing(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{})
	if err := f.item().Call(sniItemIface+".Activate", 0, int32(0), int32(0)).Err; err != nil {
		t.Fatal(err)
	}
	if got := f.host.got(); len(got) != 0 {
		t.Errorf("host saw %v", got)
	}
}

func TestTrayPendingConfirmations(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{})
	f.host.set(func(s *platform.TrayState) { s.Pending = pending("3", "4") })
	f.refresh()
	eventually(t, "the pending submenu", func() bool { _, l := f.layout(t); return len(l.Children) == 10 })
	_, root := f.layout(t)
	var sub menuLayout
	for i := range root.Children {
		if c := root.child(t, i); c.ID == idPending {
			sub = c
		}
	}
	if sub.Props["label"].Value() != "Pending confirmations (2)" || sub.Props["children-display"].Value() != "submenu" {
		t.Fatalf("pending submenu = %+v", sub)
	}
	second := sub.child(t, 1)
	if second.Props["label"].Value() != "Run 4?" {
		t.Fatalf("second confirmation = %+v", second)
	}
	allow := second.child(t, 1)
	if allow.Props["label"].Value() != "Allow" {
		t.Fatalf("allow item = %+v", allow)
	}
	deny := sub.child(t, 0).child(t, 2)
	f.click(t, allow.ID)
	f.click(t, deny.ID)
	if got := f.host.got(); !slices.Equal(got, []string{"allow 4", "deny 3"}) {
		t.Errorf("host saw %v", got)
	}
	// Both answered: the submenu goes, and a click on the stale menu fails
	// rather than answering anything.
	eventually(t, "the submenu to go", func() bool { _, l := f.layout(t); return len(l.Children) == 9 })
	if err := f.menu().Call(menuIface+".Event", 0, allow.ID, "clicked", dbus.MakeVariant(""), uint32(0)).Err; err == nil {
		t.Error("a click on an answered confirmation's old item did not fail")
	}
	if got := f.host.got(); len(got) != 2 {
		t.Errorf("host saw %v", got)
	}
}

// watchSignals returns the signals the item and menu send to the client.
func watchSignals(t *testing.T, f *trayFixture) <-chan *dbus.Signal {
	t.Helper()
	for _, path := range []dbus.ObjectPath{sniItemPath, menuPath} {
		if err := f.client.AddMatchSignal(dbus.WithMatchSender(f.service), dbus.WithMatchObjectPath(path)); err != nil {
			t.Fatal(err)
		}
	}
	ch := make(chan *dbus.Signal, 64)
	f.client.Signal(ch)
	t.Cleanup(func() { f.client.RemoveSignal(ch) })
	return ch
}

func waitSignal(t *testing.T, ch <-chan *dbus.Signal, name string) *dbus.Signal {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case s := <-ch:
			if s.Name == name {
				return s
			}
		case <-timeout:
			t.Fatalf("no %s signal", name)
		}
	}
}

func TestTrayFollowsTheMicrophoneStatus(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true})
	f.refresh()
	sigs := watchSignals(t, f)

	if err := f.n.SetTray(context.Background(), platform.WakeListening); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sigs, sniItemIface+".NewIcon")
	waitSignal(t, sigs, sniItemIface+".NewToolTip")
	if got := f.prop(t, "IconName").Value(); got != "audio-input-microphone" {
		t.Errorf("IconName = %v", got)
	}
	if got := f.prop(t, "Status").Value(); got != "Active" {
		t.Errorf("Status = %v", got)
	}

	if err := f.n.SetTray(context.Background(), platform.Recording); err != nil {
		t.Fatal(err)
	}
	if s := waitSignal(t, sigs, sniItemIface+".NewStatus"); s.Body[0] != "NeedsAttention" {
		t.Errorf("NewStatus = %v", s.Body)
	}
	if got := f.prop(t, "IconName").Value(); got != "media-record" {
		t.Errorf("IconName = %v", got)
	}
	if got := f.prop(t, "Status").Value(); got != "NeedsAttention" {
		t.Errorf("Status = %v", got)
	}
	// The status line of the menu changed too.
	waitSignal(t, sigs, menuIface+".LayoutUpdated")
	_, root := f.layout(t)
	if got := root.child(t, 0).Props["label"].Value(); got != "Recording" {
		t.Errorf("status line = %v", got)
	}
}

func TestTrayFollowsTheHostState(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true, Persona: "Ashford"})
	f.refresh()
	sigs := watchSignals(t, f)
	f.host.set(func(s *platform.TrayState) { s.Busy = platform.TraySpeaking; s.Persona = "Alfred"; s.Quiet = true })
	f.refresh()
	waitSignal(t, sigs, sniItemIface+".NewIcon")
	if got := f.prop(t, "IconName").Value(); got != "audio-volume-high" {
		t.Errorf("IconName = %v", got)
	}
	tip := f.prop(t, "ToolTip").Value().([]any)
	if tip[3] != "Alfred: Speaking\nMicrophone: off\nQuiet mode" {
		t.Errorf("tooltip text = %q", tip[3])
	}
	_, root := f.layout(t)
	if got := root.child(t, 2).Props["toggle-state"].Value(); got != int32(1) {
		t.Errorf("quiet check = %v", got)
	}
	// Changing the IconPixmap property must not write into the cached
	// pixmaps (the properties package stores into the old value's memory).
	for _, k := range []iconKind{iconOff, iconSpeaking} {
		if !bytes.Equal(iconPixmaps(k)[0].Data, drawIcon(k, pixmapSizes[0])) {
			t.Errorf("the cached pixmap of icon %d changed", k)
		}
	}
}

func TestTrayUnchangedStateSendsNoSignals(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{WakeAvailable: true})
	f.refresh()
	rev, _ := f.layout(t)
	sigs := watchSignals(t, f)
	for range 5 {
		f.refresh()
	}
	// A different state to flush: when its signal arrives, none of the
	// refreshes before it sent one.
	f.host.set(func(s *platform.TrayState) { s.Quiet = true })
	f.refresh()
	s := waitSignal(t, sigs, menuIface+".LayoutUpdated")
	if r := s.Body[0].(uint32); r != rev+1 {
		t.Fatalf("revision %d after %d: an unchanged state bumped it", r, rev)
	}
}

func TestTrayRegistersAgainWhenTheWatcherRestarts(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{})
	// plasmashell goes away and comes back.
	if err := f.wconn.Close(); err != nil {
		t.Fatal(err)
	}
	_, w2 := startWatcher(t, f.addr)
	if got := waitRegistered(t, w2); got != f.service {
		t.Errorf("registered again as %q, was %q", got, f.service)
	}
}

func TestTrayWaitsForAWatcher(t *testing.T) {
	addr := startBus(t)
	host := &fakeTrayHost{}
	p := newTestPlatform(t, addr, defaultRun)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// No watcher yet: not an error.
	if _, err := p.notifier.StartTray(ctx, host); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	_, w := startWatcher(t, addr)
	if got := waitRegistered(t, w); got == "" {
		t.Error("registered with an empty name")
	}
}

func TestTrayGoesWhenTheContextEnds(t *testing.T) {
	addr := startBus(t)
	_, w := startWatcher(t, addr)
	p := newTestPlatform(t, addr, defaultRun)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := p.notifier.StartTray(ctx, &fakeTrayHost{}); err != nil {
		t.Fatal(err)
	}
	service := waitRegistered(t, w)
	client := serve(t, addr, "")
	owned := func() bool {
		var has bool
		if err := client.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, service).Store(&has); err != nil {
			t.Fatal(err)
		}
		return has
	}
	if !owned() {
		t.Fatal("the tray does not own its name")
	}
	cancel()
	eventually(t, "the name to go", func() bool { return !owned() })
	// It can be started again.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	eventually(t, "a second start", func() bool {
		_, err := p.notifier.StartTray(ctx2, &fakeTrayHost{})
		return err == nil
	})
}

func TestTrayStartsOnlyOnce(t *testing.T) {
	f := newTrayFixture(t, platform.TrayState{})
	if _, err := f.n.StartTray(context.Background(), f.host); err == nil {
		t.Error("a second tray started")
	}
}

func TestTrayPlatformCloseRemovesIt(t *testing.T) {
	addr := startBus(t)
	_, w := startWatcher(t, addr)
	p := newTestPlatform(t, addr, defaultRun)
	if _, err := p.notifier.StartTray(context.Background(), &fakeTrayHost{}); err != nil {
		t.Fatal(err)
	}
	service := waitRegistered(t, w)
	client := serve(t, addr, "")
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// The bus releases the name when it sees the connection close, which
	// can be a moment after Close returns.
	eventually(t, "the name released after Close", func() bool {
		var has bool
		err := client.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, service).Store(&has)
		return err == nil && !has
	})
}

func TestTrayNoSessionBus(t *testing.T) {
	p := newPlatform(func(...dbus.ConnOption) (*dbus.Conn, error) { return nil, context.DeadlineExceeded }, defaultRun)
	if _, err := p.notifier.StartTray(context.Background(), &fakeTrayHost{}); err == nil {
		t.Error("StartTray without a bus did not fail")
	}
}
