//go:build linux

package linux

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"

	"github.com/irobinson010/footman/internal/platform"
)

var noteTime = time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)

// notifyCall builds a monitored Notify call the way the bus delivers it.
func notifyCall(app, summary, body string, hints map[string]dbus.Variant) *dbus.Message {
	if hints == nil {
		hints = map[string]dbus.Variant{}
	}
	return &dbus.Message{
		Type: dbus.TypeMethodCall,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldInterface: dbus.MakeVariant(notifIface),
			dbus.FieldMember:    dbus.MakeVariant("Notify"),
		},
		Body: []any{app, uint32(0), "", summary, body, []string{}, hints, int32(-1)},
	}
}

func TestParseNotifyShapes(t *testing.T) {
	cases := []struct {
		name string
		msg  *dbus.Message
		want platform.IncomingNotification
	}{
		{
			name: "web notification, site as a link line",
			msg: notifyCall("Brave", "Sam Lee", "can you look at the deploy?\n<a href=\"https://teams.microsoft.com/\">teams.microsoft.com</a>",
				map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("brave-browser"), "urgency": dbus.MakeVariant(byte(1))}),
			want: platform.IncomingNotification{App: "Brave", DesktopEntry: "brave-browser", Summary: "Sam Lee",
				Body: "can you look at the deploy?", Urgency: platform.UrgencyNormal, At: noteTime, Origin: "teams.microsoft.com"},
		},
		{
			name: "web notification, site as the last plain line",
			msg: notifyCall("Brave", "Sam Lee", "can you look at the deploy?\nteams.microsoft.com",
				map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("brave-browser")}),
			want: platform.IncomingNotification{App: "Brave", DesktopEntry: "brave-browser", Summary: "Sam Lee",
				Body: "can you look at the deploy?", Urgency: platform.UrgencyNormal, At: noteTime, Origin: "teams.microsoft.com"},
		},
		{
			name: "web notification, site as the first line with a scheme",
			msg: notifyCall("Chromium", "Alex Kim", "https://app.slack.com\nLunch at noon?",
				map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("chromium.desktop")}),
			want: platform.IncomingNotification{App: "Chromium", DesktopEntry: "chromium", Summary: "Alex Kim",
				Body: "Lunch at noon?", Urgency: platform.UrgencyNormal, At: noteTime, Origin: "app.slack.com"},
		},
		{
			name: "site from the KDE origin hint",
			msg: notifyCall("Brave", "Sam Lee", "can you look at the deploy?",
				map[string]dbus.Variant{"x-kde-origin-name": dbus.MakeVariant("Teams.Microsoft.com")}),
			want: platform.IncomingNotification{App: "Brave", Summary: "Sam Lee", Body: "can you look at the deploy?",
				Urgency: platform.UrgencyNormal, At: noteTime, Origin: "teams.microsoft.com"},
		},
		{
			name: "installed web app: the entry carries the browser's name",
			msg: notifyCall("Microsoft Teams", "Sam Lee", "ok\nteams.microsoft.com",
				map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("brave-cifhbcnohmdccbgoicgdjpfamggdegmo-Default")}),
			want: platform.IncomingNotification{App: "Microsoft Teams", DesktopEntry: "brave-cifhbcnohmdccbgoicgdjpfamggdegmo-Default",
				Summary: "Sam Lee", Body: "ok", Urgency: platform.UrgencyNormal, At: noteTime, Origin: "teams.microsoft.com"},
		},
		{
			name: "desktop client, critical, markup in the body",
			msg: notifyCall("teams-for-linux", "Sam Lee", "<b>Urgent</b>: R&amp;D review at 3 &lt;now&gt;",
				map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("teams-for-linux"), "urgency": dbus.MakeVariant(byte(2))}),
			want: platform.IncomingNotification{App: "teams-for-linux", DesktopEntry: "teams-for-linux", Summary: "Sam Lee",
				Body: "Urgent: R&D review at 3 <now>", Urgency: platform.UrgencyCritical, At: noteTime},
		},
		{
			name: "a link in a mail client is not the origin",
			msg: notifyCall("Thunderbird", "Re: plans", "see <a href=\"https://example.com/x\">this page</a>",
				map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(0))}),
			want: platform.IncomingNotification{App: "Thunderbird", Summary: "Re: plans", Body: "see this page",
				Urgency: platform.UrgencyLow, At: noteTime},
		},
		{
			name: "a browser notification that names no site",
			msg:  notifyCall("Firefox", "Download finished", "report.pdf", nil),
			want: platform.IncomingNotification{App: "Firefox", Summary: "Download finished", Body: "report.pdf",
				Urgency: platform.UrgencyNormal, At: noteTime},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseNotify(c.msg, noteTime)
			if !ok {
				t.Fatal("not parsed")
			}
			if got != c.want {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestParseNotifyIgnoresOtherMessages(t *testing.T) {
	good := func() *dbus.Message { return notifyCall("App", "s", "b", nil) }
	cases := map[string]*dbus.Message{
		"nil": nil,
		"signal": func() *dbus.Message {
			m := good()
			m.Type = dbus.TypeSignal
			return m
		}(),
		"other member": func() *dbus.Message {
			m := good()
			m.Headers[dbus.FieldMember] = dbus.MakeVariant("CloseNotification")
			return m
		}(),
		"other interface": func() *dbus.Message {
			m := good()
			m.Headers[dbus.FieldInterface] = dbus.MakeVariant("org.example.Notify")
			return m
		}(),
		"short body":  {Type: dbus.TypeMethodCall, Headers: good().Headers, Body: []any{"App", uint32(0)}},
		"wrong types": {Type: dbus.TypeMethodCall, Headers: good().Headers, Body: []any{"App", uint32(0), "", 5, "b"}},
	}
	for name, m := range cases {
		if _, ok := parseNotify(m, noteTime); ok {
			t.Errorf("%s: parsed", name)
		}
	}
	// Hints are optional: a call with five arguments still gives the text.
	m := &dbus.Message{Type: dbus.TypeMethodCall, Headers: good().Headers, Body: []any{"App", uint32(0), "", "title", "text"}}
	if n, ok := parseNotify(m, noteTime); !ok || n.Summary != "title" || n.Urgency != platform.UrgencyNormal {
		t.Errorf("five arguments: %+v %v", n, ok)
	}
}

// The watcher against a private bus: it becomes a monitor, sees the Notify
// calls other applications make, and nothing else.
func TestWatchNotifications(t *testing.T) {
	addr := startBus(t)
	srv := serve(t, addr, "org.freedesktop.Notifications")
	if err := srv.Export(&fakeNotifd{}, notifPath, notifIface); err != nil {
		t.Fatal(err)
	}
	p := newTestPlatform(t, addr, defaultRun)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, err := p.WatchNotifications(ctx)
	if err != nil {
		t.Fatal(err)
	}

	app := serve(t, addr, "")
	call := app.Object(notifDest, notifPath)
	// A property read is not a notification: the monitor's rule excludes it.
	_ = call.Call("org.freedesktop.DBus.Properties.Get", 0, notifIface, "Inhibited").Err
	hints := map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("brave-browser")}
	if err := call.Call(notifIface+".Notify", 0, "Brave", uint32(0), "", "Sam Lee", "hello\nteams.microsoft.com", []string{}, hints, int32(-1)).Err; err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-ch:
		if n.Summary != "Sam Lee" || n.Body != "hello" || n.Origin != "teams.microsoft.com" || n.App != "Brave" {
			t.Errorf("got %+v", n)
		}
	case <-ctx.Done():
		t.Fatal("no notification seen")
	}
	select {
	case n, ok := <-ch:
		t.Errorf("a second message arrived: %+v %v", n, ok)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	for range ch { // the channel closes when the watch ends
	}
}

func TestWatchNotificationsNoBus(t *testing.T) {
	p := newPlatform(func(...dbus.ConnOption) (*dbus.Conn, error) { return nil, errors.New("no bus") }, defaultRun)
	if _, err := p.WatchNotifications(context.Background()); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("err = %v, want ErrUnsupported", err)
	}
}

func TestDoNotDisturb(t *testing.T) {
	addr := startBus(t)
	p := newTestPlatform(t, addr, defaultRun)
	// No notification server: the desktop cannot say.
	if _, err := p.DoNotDisturb(context.Background()); !errors.Is(err, platform.ErrUnsupported) {
		t.Errorf("without a server: %v, want ErrUnsupported", err)
	}
	srv := serve(t, addr, "org.freedesktop.Notifications")
	props, err := prop.Export(srv, notifPath, prop.Map{notifIface: {"Inhibited": {Value: true, Writable: false, Emit: prop.EmitFalse}}})
	if err != nil {
		t.Fatal(err)
	}
	on, err := p.DoNotDisturb(context.Background())
	if err != nil || !on {
		t.Errorf("DoNotDisturb = %v, %v; want true", on, err)
	}
	props.SetMust(notifIface, "Inhibited", false)
	on, err = p.DoNotDisturb(context.Background())
	if err != nil || on {
		t.Errorf("DoNotDisturb = %v, %v; want false", on, err)
	}
}
