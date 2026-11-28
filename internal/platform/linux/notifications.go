//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

// Watching other applications' notifications (ADR-0054).
//
// Notifications are method calls to org.freedesktop.Notifications.Notify, so
// the only way to see what other applications post is to be a bus monitor
// (org.freedesktop.DBus.Monitoring.BecomeMonitor) with a match rule for that
// one method. A monitor connection is read-only: the bus delivers copies of
// matching messages and refuses everything else it sends, and this code sends
// nothing but the setup call. The connection is private to the watcher, never
// the shared session connection, and ends when the watch does.

// monitorSetupTimeout bounds the one call that sets the monitor up.
const monitorSetupTimeout = 10 * time.Second

const (
	monitoringIface = "org.freedesktop.DBus.Monitoring"
	// notifyRule is the whole of what the monitor asks the bus to copy: the
	// Notify method call, and nothing else.
	notifyRule = "type='method_call',interface='" + notifIface + "',member='Notify'"
)

// WatchNotifications implements platform.Notifications.
func (p *Platform) WatchNotifications(ctx context.Context) (<-chan platform.IncomingNotification, error) {
	return watchNotifications(ctx, p.bus.dial, time.Now)
}

func watchNotifications(ctx context.Context, dial func(...dbus.ConnOption) (*dbus.Conn, error), now func() time.Time) (<-chan platform.IncomingNotification, error) {
	conn, err := dial()
	if err != nil {
		return nil, fmt.Errorf("linux notifications: %w: no D-Bus session bus: %w", platform.ErrUnsupported, err)
	}
	setup, stop := context.WithTimeout(ctx, monitorSetupTimeout)
	defer stop()
	call := conn.BusObject().CallWithContext(setup, monitoringIface+".BecomeMonitor", 0, []string{notifyRule}, uint(0))
	if call.Err != nil {
		_ = conn.Close()
		if errors.Is(call.Err, context.Canceled) || errors.Is(call.Err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("linux notifications: %w", call.Err)
		}
		return nil, fmt.Errorf("linux notifications: %w: the bus refused monitoring: %w", platform.ErrUnsupported, call.Err)
	}
	// The monitor is on. From here godbus hands every message to this channel
	// and answers none of them (it would only be refused).
	msgs := make(chan *dbus.Message, 64)
	conn.Eavesdrop(msgs)
	out := make(chan platform.IncomingNotification, 16)
	go func() {
		defer close(out)
		defer func() { _ = conn.Close() }()
		for {
			select {
			case <-ctx.Done():
				return
			case m, ok := <-msgs:
				if !ok {
					return // the bus went away
				}
				n, ok := parseNotify(m, now())
				if !ok {
					continue
				}
				select {
				case out <- n:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

// parseNotify turns a monitored message into a notification, or reports false
// when it is not a well-formed Notify call. Arguments, in order: app_name
// (string), replaces_id (uint32), app_icon (string), summary (string), body
// (string), actions (array of strings), hints (dict of variants) and
// expire_timeout (int32). Only the strings and the hints named below are
// read.
func parseNotify(m *dbus.Message, at time.Time) (platform.IncomingNotification, bool) {
	var zero platform.IncomingNotification
	if m == nil || m.Type != dbus.TypeMethodCall {
		return zero, false
	}
	if member, _ := m.Headers[dbus.FieldMember].Value().(string); member != "Notify" {
		return zero, false
	}
	if iface, _ := m.Headers[dbus.FieldInterface].Value().(string); iface != notifIface {
		return zero, false
	}
	if len(m.Body) < 5 {
		return zero, false
	}
	app, ok1 := m.Body[0].(string)
	summary, ok2 := m.Body[3].(string)
	body, ok3 := m.Body[4].(string)
	if !ok1 || !ok2 || !ok3 {
		return zero, false
	}
	var hints map[string]dbus.Variant
	if len(m.Body) > 6 {
		hints, _ = m.Body[6].(map[string]dbus.Variant)
	}
	n := platform.IncomingNotification{
		App:     platform.StripMarkup(app),
		Summary: platform.StripMarkup(summary),
		Urgency: platform.UrgencyNormal,
		At:      at,
	}
	if v, ok := hints["desktop-entry"]; ok {
		n.DesktopEntry, _ = v.Value().(string)
		n.DesktopEntry = strings.TrimSuffix(strings.TrimSpace(n.DesktopEntry), ".desktop")
	}
	if v, ok := hints["urgency"]; ok {
		switch u := v.Value().(type) {
		case byte:
			n.Urgency = urgencyOf(int(u))
		case int32:
			n.Urgency = urgencyOf(int(u))
		case uint32:
			n.Urgency = urgencyOf(int(u))
		}
	}
	hint := ""
	if v, ok := hints["x-kde-origin-name"]; ok {
		hint, _ = v.Value().(string)
	}
	n.Body, n.Origin = splitOrigin(body, hint, platform.IsBrowser(n.App, n.DesktopEntry))
	return n, true
}

func urgencyOf(v int) platform.Urgency {
	switch {
	case v <= 0:
		return platform.UrgencyLow
	case v >= 2:
		return platform.UrgencyCritical
	}
	return platform.UrgencyNormal
}

var (
	anchorRE = regexp.MustCompile(`(?is)<a\b[^>]*?\bhref\s*=\s*"([^"]+)"`)
	// hostRE matches a bare host name, which is how a browser names the site:
	// "teams.microsoft.com", optionally with a scheme and a path.
	hostRE = regexp.MustCompile(`^(?:https?://)?((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,})(?::\d+)?(?:/\S*)?$`)
)

// splitOrigin separates the web site from a browser notification's body.
// Browsers vary in how they say which site a web notification came from, so
// this takes what is typical, in order: the x-kde-origin-name hint; a link in
// the markup body (Chromium-based browsers write the site as one when the
// desktop supports body hyperlinks); or a first or last body line that is
// only a host name. A line that is only the site is removed from the body.
// Outside browsers nothing is taken from the body, since a link in an email
// is not where the email came from. The returned body is plain text.
func splitOrigin(rawBody, hint string, browser bool) (body, origin string) {
	if h := hostOf(hint); h != "" {
		return platform.StripMarkup(rawBody), h
	}
	if !browser {
		return platform.StripMarkup(rawBody), ""
	}
	// An anchor whose own text is the site (or a line holding only it) is the
	// origin line; take the host from the link's address.
	lines := strings.Split(strings.ReplaceAll(rawBody, "\r", ""), "\n")
	for i, l := range lines {
		if m := anchorRE.FindStringSubmatch(l); m != nil && strings.TrimSpace(platform.StripMarkup(l)) != "" {
			if h := hostOf(m[1]); h != "" && hostOf(platform.StripMarkup(l)) != "" {
				return platform.StripMarkup(strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")), h
			}
		}
	}
	plain := strings.Split(platform.StripMarkup(rawBody), "\n")
	if len(plain) > 1 {
		if h := hostOf(plain[len(plain)-1]); h != "" {
			return strings.Join(plain[:len(plain)-1], "\n"), h
		}
		if h := hostOf(plain[0]); h != "" {
			return strings.Join(plain[1:], "\n"), h
		}
	}
	// No line is only the site: still use a link's host if the body has one.
	if m := anchorRE.FindStringSubmatch(rawBody); m != nil {
		if h := hostOf(m[1]); h != "" {
			return platform.StripMarkup(rawBody), h
		}
	}
	return strings.Join(plain, "\n"), ""
}

// hostOf returns the lower-case host of s, which is a host name or a URL, or
// "" when it is neither.
func hostOf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 253 {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			s = u.Hostname()
		}
	}
	if m := hostRE.FindStringSubmatch(s); m != nil {
		return strings.TrimPrefix(m[1], "www.")
	}
	return ""
}

// DoNotDisturb implements platform.DoNotDisturb. It reads the Inhibited
// property of the notification server, which Plasma sets while Do Not Disturb
// is on; a server without it makes the call fail with ErrUnsupported. It sends
// one read-only property request on the shared session connection.
func (p *Platform) DoNotDisturb(ctx context.Context) (bool, error) {
	conn, err := p.bus.get()
	if err != nil {
		return false, fmt.Errorf("linux notifications: %w: %w", platform.ErrUnsupported, err)
	}
	var v dbus.Variant
	err = conn.Object(notifDest, notifPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, notifIface, "Inhibited").Store(&v)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, err
		}
		return false, fmt.Errorf("linux notifications: %w: no Inhibited property: %w", platform.ErrUnsupported, err)
	}
	b, ok := v.Value().(bool)
	if !ok {
		return false, fmt.Errorf("linux notifications: %w: Inhibited is not a boolean", platform.ErrUnsupported)
	}
	return b, nil
}

var (
	_ platform.Notifications = (*Platform)(nil)
	_ platform.DoNotDisturb  = (*Platform)(nil)
)
