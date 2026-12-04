//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/irobinson010/footman/internal/platform"
)

// The tray icon is a StatusNotifierItem (org.kde.StatusNotifierItem) with a
// com.canonical.dbusmenu menu, in pure Go over D-Bus: KDE Plasma's system tray
// (and any other that hosts StatusNotifierItems) draws it. The item registers
// with org.kde.StatusNotifierWatcher and registers again if the watcher
// restarts, as it does when plasmashell is restarted.
const (
	sniWatcherDest  = "org.kde.StatusNotifierWatcher"
	sniWatcherPath  = "/StatusNotifierWatcher"
	sniWatcherIface = "org.kde.StatusNotifierWatcher"
	sniItemPath     = "/StatusNotifierItem"
	sniItemIface    = "org.kde.StatusNotifierItem"
	menuPath        = "/MenuBar"
	menuIface       = "com.canonical.dbusmenu"
)

// sniToolTip is (sa(iiay)ss): icon name, icon pixmaps, title and text.
type sniToolTip struct {
	IconName string
	Icons    []sniPixmap
	Title    string
	Text     string
}

var _ platform.TrayMenu = (*Notifier)(nil)

// tray is a running StatusNotifierItem.
type tray struct {
	host platform.TrayHost
	conn *dbus.Conn
	name string
	// props are the item's properties, which they emit changes of.
	props *prop.Properties
	menu  *dbusMenu

	kick chan struct{} // asks the loop to read the state again

	regMu sync.Mutex // serializes registering with the watcher

	micMu sync.Mutex // guards mic alone, so SetTray never waits on a refresh
	mic   platform.TrayStatus

	mu    sync.Mutex // guards the fields below
	view  trayView
	shown bool // view holds what the properties say
	slots slotTable
}

// itemMethods are the methods of org.kde.StatusNotifierItem. The panel calls
// them in their own goroutines.
type itemMethods struct{ t *tray }

// Activate is a left click: it switches wake-word listening on or off, which
// is what the icon is mostly for. The menu is on the right click.
func (m itemMethods) Activate(int32, int32) *dbus.Error {
	m.t.act(menuItem{act: actToggleListening})
	return nil
}

// SecondaryActivate is a middle click: nothing, so a stray click does no harm.
func (m itemMethods) SecondaryActivate(int32, int32) *dbus.Error { return nil }

// ContextMenu is asked for by hosts that do not draw the dbusmenu themselves;
// Plasma does, so there is nothing to do.
func (m itemMethods) ContextMenu(int32, int32) *dbus.Error { return nil }

// Scroll is ignored.
func (m itemMethods) Scroll(int32, string) *dbus.Error { return nil }

// StartTray implements platform.TrayMenu.
func (nt *Notifier) StartTray(ctx context.Context, host platform.TrayHost) (func(), error) {
	nt.mu.Lock()
	defer nt.mu.Unlock()
	if nt.trayRun != nil {
		return nil, errors.New("linux tray: already running")
	}
	conn, err := nt.bus.dial()
	if err != nil {
		return nil, fmt.Errorf("linux tray: no D-Bus session bus: %w", err)
	}
	t := &tray{host: host, conn: conn, kick: make(chan struct{}, 1), mic: nt.tray}
	t.name = fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid())
	if err := t.export(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("linux tray: %w", err)
	}
	rctx, cancel := context.WithCancel(ctx)
	run := &trayRun{t: t, cancel: cancel, done: make(chan struct{})}
	nt.trayRun = run
	go func() {
		defer close(run.done)
		t.loop(rctx)
		_ = conn.Close() // releases the name, so the panel drops the item
		nt.mu.Lock()
		if nt.trayRun == run {
			nt.trayRun = nil
		}
		nt.mu.Unlock()
	}()
	return t.refreshSoon, nil
}

// trayRun is the running tray of a Notifier.
type trayRun struct {
	t      *tray
	cancel context.CancelFunc
	done   chan struct{}
}

// stopTray removes the tray icon, if shown, and waits for it to go.
func (nt *Notifier) stopTray() {
	nt.mu.Lock()
	run := nt.trayRun
	nt.mu.Unlock()
	if run != nil {
		run.cancel()
		<-run.done
	}
}

// export puts the item and its menu on the bus and claims the item's name.
func (t *tray) export() error {
	t.menu = &dbusMenu{t: t}
	item := itemMethods{t: t}
	initial := newTrayView(t.mic, platform.TrayState{})
	itemProps, err := prop.Export(t.conn, sniItemPath, map[string]map[string]*prop.Prop{
		sniItemIface: {
			"Category":            {Value: "ApplicationStatus", Emit: prop.EmitTrue},
			"Id":                  {Value: "footman", Emit: prop.EmitTrue},
			"Title":               {Value: "Footman", Emit: prop.EmitTrue},
			"Status":              {Value: initial.status, Emit: prop.EmitTrue},
			"WindowId":            {Value: uint32(0), Emit: prop.EmitTrue},
			"IconThemePath":       {Value: "", Emit: prop.EmitTrue},
			"IconName":            {Value: iconTheme[initial.icon], Emit: prop.EmitTrue},
			"IconPixmap":          {Value: clonePixmaps(iconPixmaps(initial.icon)), Emit: prop.EmitTrue},
			"OverlayIconName":     {Value: "", Emit: prop.EmitTrue},
			"OverlayIconPixmap":   {Value: []sniPixmap{}, Emit: prop.EmitTrue},
			"AttentionIconName":   {Value: iconTheme[iconRecording], Emit: prop.EmitTrue},
			"AttentionIconPixmap": {Value: clonePixmaps(iconPixmaps(iconRecording)), Emit: prop.EmitTrue},
			"AttentionMovieName":  {Value: "", Emit: prop.EmitTrue},
			"ToolTip":             {Value: sniToolTip{Icons: []sniPixmap{}, Title: initial.title, Text: initial.text}, Emit: prop.EmitTrue},
			"ItemIsMenu":          {Value: false, Emit: prop.EmitTrue},
			"Menu":                {Value: dbus.ObjectPath(menuPath), Emit: prop.EmitTrue},
		},
	})
	if err != nil {
		return err
	}
	t.props = itemProps
	if err := t.conn.Export(item, sniItemPath, sniItemIface); err != nil {
		return err
	}
	menuProps, err := prop.Export(t.conn, menuPath, map[string]map[string]*prop.Prop{
		menuIface: {
			"Version":       {Value: uint32(3)},
			"TextDirection": {Value: "ltr"},
			"Status":        {Value: "normal"},
			"IconThemePath": {Value: []string{}},
		},
	})
	if err != nil {
		return err
	}
	if err := t.conn.Export(t.menu, menuPath, menuIface); err != nil {
		return err
	}
	for _, e := range []struct {
		path  string
		iface string
		obj   any
		props *prop.Properties
	}{{sniItemPath, sniItemIface, item, itemProps}, {menuPath, menuIface, t.menu, menuProps}} {
		node := &introspect.Node{Name: e.path, Interfaces: []introspect.Interface{
			introspect.IntrospectData, prop.IntrospectData,
			{Name: e.iface, Methods: introspect.Methods(e.obj), Properties: e.props.Introspection(e.iface)},
		}}
		if err := t.conn.Export(introspect.NewIntrospectable(node), dbus.ObjectPath(e.path), "org.freedesktop.DBus.Introspectable"); err != nil {
			return err
		}
	}
	reply, err := t.conn.RequestName(t.name, dbus.NameFlagDoNotQueue)
	if err != nil {
		return err
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return fmt.Errorf("the name %s is taken", t.name)
	}
	return nil
}

// loop runs until ctx ends: it registers with the watcher, registers again
// whenever a watcher appears, and reads the state when asked.
func (t *tray) loop(ctx context.Context) {
	sigs := make(chan *dbus.Signal, 16)
	t.conn.Signal(sigs)
	defer t.conn.RemoveSignal(sigs)
	// Without the match a restarted watcher is not noticed; the icon is still
	// shown for the one that was there.
	_ = t.conn.AddMatchSignal(
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, sniWatcherDest),
	)
	// The menu is built before the item is registered, so the first thing
	// the panel reads is complete.
	t.refresh()
	go t.register(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.kick:
			t.refresh()
		case s, ok := <-sigs:
			if !ok {
				return
			}
			if s.Name == "org.freedesktop.DBus.NameOwnerChanged" && len(s.Body) == 3 {
				if name, _ := s.Body[0].(string); name == sniWatcherDest {
					if owner, _ := s.Body[2].(string); owner != "" {
						go t.register(ctx)
					}
				}
			}
		}
	}
}

// register tells the watcher about the item. A desktop with no watcher is not
// an error: the NameOwnerChanged for the watcher starting registers it then.
func (t *tray) register(ctx context.Context) {
	t.regMu.Lock()
	defer t.regMu.Unlock()
	// A watcher that has just claimed its name may not be ready to answer, so
	// a failure is tried again a few times.
	for attempt := range 5 {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := t.conn.Object(sniWatcherDest, sniWatcherPath).CallWithContext(cctx, sniWatcherIface+".RegisterStatusNotifierItem", 0, t.name).Err
		cancel()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt+1) * 200 * time.Millisecond):
		}
	}
}

// refreshSoon asks the loop to read the state again. It never blocks.
func (t *tray) refreshSoon() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// setTrayMic records the microphone status and asks the tray, if shown, to
// refresh.
func (nt *Notifier) setTrayMic(s platform.TrayStatus) {
	nt.mu.Lock()
	run := nt.trayRun
	nt.mu.Unlock()
	if run == nil {
		return
	}
	run.t.micMu.Lock()
	run.t.mic = s
	run.t.micMu.Unlock()
	run.t.refreshSoon()
}

// refresh reads the state and tells the panel what changed.
func (t *tray) refresh() {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.host.State()
	t.micMu.Lock()
	mic := t.mic
	t.micMu.Unlock()
	v := newTrayView(mic, st)
	old, shown := t.view, t.shown
	t.view, t.shown = v, true
	if !shown || old.icon != v.icon {
		t.setProp("IconName", iconTheme[v.icon])
		t.setProp("IconPixmap", clonePixmaps(iconPixmaps(v.icon)))
		t.emit("NewIcon")
	}
	if !shown || old.status != v.status {
		t.setProp("Status", v.status)
		t.emitArgs("NewStatus", v.status)
	}
	if !shown || old.title != v.title || old.text != v.text || old.icon != v.icon {
		t.setProp("ToolTip", sniToolTip{IconName: iconTheme[v.icon], Icons: []sniPixmap{}, Title: v.title, Text: v.text})
		t.emit("NewToolTip")
	}
	if rev, changed := t.menu.set(buildMenu(v, st, &t.slots)); changed {
		_ = t.conn.Emit(menuPath, menuIface+".LayoutUpdated", rev, idRoot)
	}
}

// setProp changes a property and emits PropertiesChanged. It panics if the
// connection has closed; that is a shutdown, so it is dropped.
func (t *tray) setProp(name string, v any) {
	defer func() { _ = recover() }()
	t.props.SetMust(sniItemIface, name, v)
}

func (t *tray) emit(signal string) {
	_ = t.conn.Emit(sniItemPath, sniItemIface+"."+signal)
}

func (t *tray) emitArgs(signal string, args ...any) {
	_ = t.conn.Emit(sniItemPath, sniItemIface+"."+signal, args...)
}

// act carries out a click on a menu item (or the icon).
func (t *tray) act(it menuItem) {
	switch it.act {
	case actToggleListening:
		st := t.host.State()
		if st.WakeAvailable {
			t.host.SetListening(!st.Listening)
		}
	case actToggleQuiet:
		t.host.SetQuiet(!t.host.State().Quiet)
	case actStop:
		t.host.StopEverything()
	case actSettings:
		t.host.OpenSettings(platform.TrayPageSettings)
	case actPlugins:
		t.host.OpenSettings(platform.TrayPagePlugins)
	case actAllow:
		t.host.Answer(it.arg, true)
	case actDeny:
		t.host.Answer(it.arg, false)
	case actQuit:
		t.host.Quit()
	default:
		return
	}
	t.refreshSoon()
}
