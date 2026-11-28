package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

// Ref names one accessible object: a unique bus name and an object path.
type Ref struct {
	Bus  string
	Path string
}

func (r Ref) String() string { return r.Bus + r.Path }

// Well-known names used by the probe.
const (
	ifaceAccessible = "org.a11y.atspi.Accessible"
	ifaceApp        = "org.a11y.atspi.Application"
	ifaceAction     = "org.a11y.atspi.Action"
	ifaceComponent  = "org.a11y.atspi.Component"
	ifaceText       = "org.a11y.atspi.Text"
	ifaceStatus     = "org.a11y.Status"
	ifaceBus        = "org.a11y.Bus"
	ifaceDBus       = "org.freedesktop.DBus"
	ifaceProps      = "org.freedesktop.DBus.Properties"
	nullPath        = "/org/a11y/atspi/null"
)

var (
	busRef      = Ref{Bus: "org.a11y.Bus", Path: "/org/a11y/bus"}
	registryRef = Ref{Bus: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"}
	dbusRef     = Ref{Bus: "org.freedesktop.DBus", Path: "/org/freedesktop/DBus"}
)

// Caller is the only way the probe talks to D-Bus. The real one wraps godbus;
// the tests use a scripted fake. Call returns the reply body; Prop reads one
// property with org.freedesktop.DBus.Properties.Get.
type Caller interface {
	Call(ctx context.Context, r Ref, iface, method string, args ...any) ([]any, error)
	Prop(ctx context.Context, r Ref, iface, name string) (any, error)
}

// ErrNotAllowed is returned by the read-only guard for any call that is not on
// the allow list. Reaching it in a test or at run time is a bug in the probe.
var ErrNotAllowed = errors.New("atspi probe: call is not on the read-only allow list")

type callKey struct{ iface, name string }

// readOnly wraps a Caller and refuses everything except an explicit list of
// getters. There is no way to invoke an action, edit text, move focus or set a
// property through it. GetText is allowed only when text sampling was asked
// for (--include-text).
type readOnly struct {
	inner Caller
	calls map[callKey]bool
	props map[callKey]bool
}

func newReadOnly(inner Caller, allowText bool) *readOnly {
	g := &readOnly{
		inner: inner,
		calls: map[callKey]bool{
			{ifaceBus, "GetAddress"}:                  true,
			{ifaceDBus, "GetConnectionUnixProcessID"}: true,
			{ifaceAccessible, "GetChildren"}:          true,
			{ifaceAccessible, "GetRole"}:              true,
			{ifaceAccessible, "GetRoleName"}:          true,
			{ifaceAccessible, "GetState"}:             true,
			{ifaceAccessible, "GetInterfaces"}:        true,
			{ifaceAction, "GetName"}:                  true,
			{ifaceComponent, "GetExtents"}:            true,
		},
		props: map[callKey]bool{
			{ifaceAccessible, "Name"}:            true,
			{ifaceAccessible, "ChildCount"}:      true,
			{ifaceText, "CharacterCount"}:        true,
			{ifaceAction, "NActions"}:            true,
			{ifaceApp, "ToolkitName"}:            true,
			{ifaceApp, "Version"}:                true,
			{ifaceApp, "AtspiVersion"}:           true,
			{ifaceStatus, "IsEnabled"}:           true,
			{ifaceStatus, "ScreenReaderEnabled"}: true,
		},
	}
	if allowText {
		g.calls[callKey{ifaceText, "GetText"}] = true
	}
	return g
}

func (g *readOnly) Call(ctx context.Context, r Ref, iface, method string, args ...any) ([]any, error) {
	if !g.calls[callKey{iface, method}] {
		return nil, fmt.Errorf("%w: %s.%s", ErrNotAllowed, iface, method)
	}
	return g.inner.Call(ctx, r, iface, method, args...)
}

func (g *readOnly) Prop(ctx context.Context, r Ref, iface, name string) (any, error) {
	if !g.props[callKey{iface, name}] {
		return nil, fmt.Errorf("%w: property %s.%s", ErrNotAllowed, iface, name)
	}
	return g.inner.Prop(ctx, r, iface, name)
}

// dbusCaller is the real Caller.
type dbusCaller struct{ conn *dbus.Conn }

func (c dbusCaller) Call(ctx context.Context, r Ref, iface, method string, args ...any) ([]any, error) {
	call := c.conn.Object(r.Bus, dbus.ObjectPath(r.Path)).CallWithContext(ctx, iface+"."+method, 0, args...)
	if call.Err != nil {
		return nil, call.Err
	}
	return call.Body, nil
}

func (c dbusCaller) Prop(ctx context.Context, r Ref, iface, name string) (any, error) {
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

// connectSession opens the session bus (a private connection, closed by the
// returned func).
func connectSession() (Caller, func(), error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the session bus: %w", err)
	}
	return dbusCaller{conn}, func() { _ = conn.Close() }, nil
}

// connectBus opens the accessibility bus at the address org.a11y.Bus gave.
func connectBus(addr string) (Caller, func(), error) {
	conn, err := dbus.Connect(addr)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the accessibility bus: %w", err)
	}
	return dbusCaller{conn}, func() { _ = conn.Close() }, nil
}
