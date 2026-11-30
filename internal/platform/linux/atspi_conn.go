//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

// The seam between the AT-SPI backend (atspi.go) and D-Bus. The backend only
// ever calls the handful of methods below, so every rule in it is unit-tested
// against a scripted fake with recorded AT-SPI shapes (atspi_fake_test.go) and
// never needs a bus. The real implementation (dbusTransport) is the only code
// that talks to the session bus and the accessibility bus.

// a11yRef names one accessible object: the unique bus name of the application
// and the object path.
type a11yRef struct {
	Bus  string
	Path string
}

func (r a11yRef) String() string { return r.Bus + r.Path }

// Interface and object names.
const (
	ifaceAccessible = "org.a11y.atspi.Accessible"
	ifaceApplic     = "org.a11y.atspi.Application"
	ifaceAction     = "org.a11y.atspi.Action"
	ifaceComponent  = "org.a11y.atspi.Component"
	ifaceText       = "org.a11y.atspi.Text"
	ifaceEditable   = "org.a11y.atspi.EditableText"
	ifaceDBusDaemon = "org.freedesktop.DBus"
	ifaceProps      = "org.freedesktop.DBus.Properties"
	ifaceRegistry   = "org.a11y.atspi.Registry"
	ifaceEventObj   = "org.a11y.atspi.Event.Object"
	ifaceEventWin   = "org.a11y.atspi.Event.Window"

	a11yNullPath = "/org/a11y/atspi/null"
)

var (
	a11yRegistryRoot = a11yRef{Bus: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"}
	a11yRegistryObj  = a11yRef{Bus: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/registry"}
	a11yDaemon       = a11yRef{Bus: "org.freedesktop.DBus", Path: "/org/freedesktop/DBus"}
)

// a11ySignalKind is what a signal from the bus means. Only focus and window
// activation exist: there is no text, caret or key signal, by design
// (ADR-0046 section 2).
type a11ySignalKind int

const (
	sigFocus      a11ySignalKind = iota + 1 // object:state-changed:focused
	sigWindowOpen                           // window:activate
)

// a11ySignal is a parsed focus or window-activation signal.
type a11ySignal struct {
	Kind a11ySignalKind
	// Ref is the object that emitted it.
	Ref a11yRef
	// Gained is true for focus gained (not lost).
	Gained bool
}

// a11yConn is a live connection to the accessibility bus.
type a11yConn interface {
	// Call invokes an AT-SPI method and returns the reply body.
	Call(ctx context.Context, ref a11yRef, iface, method string, args ...any) ([]any, error)
	// Prop reads one property.
	Prop(ctx context.Context, ref a11yRef, iface, name string) (any, error)
	// Events registers for focus and window-activation signals only and
	// returns them. The channel closes when the connection is lost.
	Events(ctx context.Context) (<-chan a11ySignal, error)
	// Alive reports whether the connection is still usable.
	Alive() bool
	Close() error
}

// a11yTransport opens the accessibility bus and flips the session-wide
// switch (org.a11y.Status).
type a11yTransport interface {
	Dial(ctx context.Context) (a11yConn, error)
	Enabled(ctx context.Context) (bool, error)
	SetEnabled(ctx context.Context, on bool) error
}

// dbusTransport is the real a11yTransport over godbus. It needs the live
// desktop to exercise (see atspi_live_test.go).
type dbusTransport struct{ bus *bus }

const (
	a11yStatusDest = "org.a11y.Bus"
	a11yStatusPath = dbus.ObjectPath("/org/a11y/bus")
	a11yStatusIf   = "org.a11y.Status"
)

func (t dbusTransport) Dial(ctx context.Context) (a11yConn, error) {
	sess, err := t.bus.get()
	if err != nil {
		return nil, err
	}
	var addr string
	call := sess.Object(a11yStatusDest, a11yStatusPath).CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0)
	if call.Err != nil {
		return nil, fmt.Errorf("accessibility bus address: %w", call.Err)
	}
	if err := call.Store(&addr); err != nil {
		return nil, fmt.Errorf("accessibility bus address: bad reply: %w", err)
	}
	if addr == "" {
		return nil, errors.New("accessibility bus address: empty reply")
	}
	conn, err := dbus.Connect(addr)
	if err != nil {
		return nil, fmt.Errorf("connect to the accessibility bus: %w", err)
	}
	return &dbusConn{conn: conn}, nil
}

func (t dbusTransport) Enabled(ctx context.Context) (bool, error) {
	sess, err := t.bus.get()
	if err != nil {
		return false, err
	}
	v, err := sess.Object(a11yStatusDest, a11yStatusPath).GetProperty(a11yStatusIf + ".IsEnabled")
	if err != nil {
		return false, err
	}
	b, ok := v.Value().(bool)
	if !ok {
		return false, fmt.Errorf("IsEnabled: unexpected type %T", v.Value())
	}
	return b, nil
}

func (t dbusTransport) SetEnabled(ctx context.Context, on bool) error {
	sess, err := t.bus.get()
	if err != nil {
		return err
	}
	return sess.Object(a11yStatusDest, a11yStatusPath).SetProperty(a11yStatusIf+".IsEnabled", dbus.MakeVariant(on))
}

// dbusConn is the real a11yConn.
type dbusConn struct{ conn *dbus.Conn }

func (c *dbusConn) Call(ctx context.Context, r a11yRef, iface, method string, args ...any) ([]any, error) {
	call := c.conn.Object(r.Bus, dbus.ObjectPath(r.Path)).CallWithContext(ctx, iface+"."+method, 0, args...)
	if call.Err != nil {
		return nil, call.Err
	}
	return call.Body, nil
}

func (c *dbusConn) Prop(ctx context.Context, r a11yRef, iface, name string) (any, error) {
	call := c.conn.Object(r.Bus, dbus.ObjectPath(r.Path)).CallWithContext(ctx, ifaceProps+".Get", 0, iface, name)
	if call.Err != nil {
		return nil, call.Err
	}
	var v dbus.Variant
	if err := call.Store(&v); err != nil {
		return nil, err
	}
	return v.Value(), nil
}

func (c *dbusConn) Alive() bool { return c.conn.Connected() }

func (c *dbusConn) Close() error { return c.conn.Close() }

// Events asks the registry to make apps emit focus and window-activation
// events (apps only emit what some client registered for), adds match rules
// for those two signals and nothing else, and translates them. No text,
// caret or key event is ever registered.
func (c *dbusConn) Events(ctx context.Context) (<-chan a11ySignal, error) {
	reg := c.conn.Object(a11yRegistryObj.Bus, dbus.ObjectPath(a11yRegistryObj.Path))
	for _, ev := range []string{"object:state-changed:focused", "window:activate"} {
		if call := reg.CallWithContext(ctx, ifaceRegistry+".RegisterEvent", 0, ev, []string{}, ""); call.Err != nil {
			return nil, fmt.Errorf("register %s: %w", ev, call.Err)
		}
	}
	if err := c.conn.AddMatchSignalContext(ctx,
		dbus.WithMatchInterface(ifaceEventObj), dbus.WithMatchMember("StateChanged"), dbus.WithMatchArg(0, "focused")); err != nil {
		return nil, err
	}
	if err := c.conn.AddMatchSignalContext(ctx,
		dbus.WithMatchInterface(ifaceEventWin), dbus.WithMatchMember("Activate")); err != nil {
		return nil, err
	}
	raw := make(chan *dbus.Signal, 64)
	c.conn.Signal(raw)
	out := make(chan a11ySignal, 64)
	go func() {
		defer close(out)
		defer c.conn.RemoveSignal(raw)
		for {
			select {
			case <-ctx.Done():
				return
			case s, ok := <-raw:
				if !ok {
					return
				}
				if sig, ok := parseA11ySignal(s.Sender, string(s.Path), s.Name, s.Body); ok {
					select {
					case out <- sig:
					default: // a slow reader loses events, never blocks the bus
					}
				}
			}
		}
	}()
	return out, nil
}

// parseA11ySignal turns an AT-SPI event signal into an a11ySignal. name is
// "interface.Member". It accepts only object:state-changed:focused and
// window:activate, whatever else arrives. The body is (siiva{sv}): detail,
// detail1, detail2, any_data, properties.
func parseA11ySignal(sender, path, name string, body []any) (a11ySignal, bool) {
	ref := a11yRef{Bus: sender, Path: path}
	switch name {
	case ifaceEventObj + ".StateChanged":
		if len(body) < 2 {
			return a11ySignal{}, false
		}
		detail, ok := body[0].(string)
		if !ok || detail != "focused" {
			return a11ySignal{}, false
		}
		gained, ok := toInt(body[1])
		if !ok {
			return a11ySignal{}, false
		}
		return a11ySignal{Kind: sigFocus, Ref: ref, Gained: gained != 0}, true
	case ifaceEventWin + ".Activate":
		return a11ySignal{Kind: sigWindowOpen, Ref: ref, Gained: true}, true
	}
	return a11ySignal{}, false
}

// isGone reports whether err means the object, or its application, no longer
// exists: a stale ref (platform.ErrNotFound).
func isGone(err error) bool {
	var de dbus.Error
	if errors.As(err, &de) {
		return goneNames[de.Name]
	}
	var pe *dbus.Error
	if errors.As(err, &pe) && pe != nil {
		return goneNames[pe.Name]
	}
	return false
}

var goneNames = map[string]bool{
	"org.freedesktop.DBus.Error.UnknownObject":  true,
	"org.freedesktop.DBus.Error.ServiceUnknown": true,
	"org.freedesktop.DBus.Error.NameHasNoOwner": true,
	"org.freedesktop.DBus.Error.Disconnected":   true,
}
