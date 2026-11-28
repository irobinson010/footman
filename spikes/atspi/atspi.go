package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// AT-SPI role numbers the probe needs by value (atspi-constants.h).
const (
	rolePasswordText = 40
)

// stateNames is AtspiStateType by bit index.
var stateNames = []string{
	"invalid", "active", "armed", "busy", "checked", "collapsed", "defunct",
	"editable", "enabled", "expandable", "expanded", "focusable", "focused",
	"has-tooltip", "horizontal", "iconified", "modal", "multi-line",
	"multiselectable", "opaque", "pressed", "resizable", "selectable",
	"selected", "sensitive", "showing", "single-line", "stale", "transient",
	"vertical", "visible", "manages-descendants", "indeterminate", "required",
	"truncated", "animated", "invalid-entry", "supports-autocompletion",
	"selectable-text", "is-default", "visited", "checkable", "has-popup",
	"read-only",
}

// decodeStates turns the two uint32 words of GetState into state names.
func decodeStates(words []uint32) []string {
	var out []string
	for i, name := range stateNames {
		w := i / 32
		if w < len(words) && words[w]&(1<<(uint(i)%32)) != 0 {
			out = append(out, name)
		}
	}
	return out
}

func hasState(states []string, s string) bool {
	for _, x := range states {
		if x == s {
			return true
		}
	}
	return false
}

// shortInterface turns "org.a11y.atspi.Text" into "Text".
func shortInterface(s string) string {
	return strings.TrimPrefix(s, "org.a11y.atspi.")
}

// secretName matches accessible names that look like they label a secret
// (ADR-0046 section 9), whole word, case-insensitive.
var secretName = regexp.MustCompile(`(?i)\b(password|passwd|passcode|pin|secret|token|api[ _-]?key|card[ _-]?number|cvv|cvc|security[ _-]?code)\b`)

// denyApps are applications the probe lists but never walks (ADR-0046 section 9).
var denyApps = []string{"keepassxc", "bitwarden", "1password", "kwalletmanager", "seahorse"}

func isDeniedApp(name, comm string) bool {
	n := strings.ToLower(name + " " + comm)
	for _, d := range denyApps {
		if strings.Contains(n, d) {
			return true
		}
	}
	return false
}

// isSensitive reports whether an element must never have its content, length
// or name shown: the password role, or a secret-looking name.
func isSensitive(roleID uint32, roleName, name string) bool {
	if roleID == rolePasswordText || roleName == "password text" {
		return true
	}
	return secretName.MatchString(name)
}

// client decodes AT-SPI replies from a Caller.
type client struct{ c Caller }

func (a client) children(ctx context.Context, r Ref) ([]Ref, error) {
	body, err := a.c.Call(ctx, r, ifaceAccessible, "GetChildren")
	if err != nil {
		return nil, err
	}
	if len(body) != 1 {
		return nil, fmt.Errorf("GetChildren: %d values in reply", len(body))
	}
	list, ok := body[0].([][]any)
	if !ok {
		return nil, fmt.Errorf("GetChildren: unexpected reply type %T", body[0])
	}
	out := make([]Ref, 0, len(list))
	for _, e := range list {
		if len(e) != 2 {
			continue
		}
		bus, ok1 := e[0].(string)
		path, ok2 := pathString(e[1])
		if !ok1 || !ok2 || bus == "" || path == "" || path == nullPath {
			continue
		}
		out = append(out, Ref{Bus: bus, Path: path})
	}
	return out, nil
}

func pathString(v any) (string, bool) {
	switch p := v.(type) {
	case string:
		return p, true
	case fmt.Stringer:
		return p.String(), true
	}
	// dbus.ObjectPath is a string kind.
	if s := fmt.Sprint(v); strings.HasPrefix(s, "/") {
		return s, true
	}
	return "", false
}

func (a client) str(ctx context.Context, r Ref, iface, method string) (string, error) {
	body, err := a.c.Call(ctx, r, iface, method)
	if err != nil {
		return "", err
	}
	if len(body) != 1 {
		return "", fmt.Errorf("%s: %d values in reply", method, len(body))
	}
	s, ok := body[0].(string)
	if !ok {
		return "", fmt.Errorf("%s: unexpected reply type %T", method, body[0])
	}
	return s, nil
}

func (a client) role(ctx context.Context, r Ref) (uint32, error) {
	body, err := a.c.Call(ctx, r, ifaceAccessible, "GetRole")
	if err != nil {
		return 0, err
	}
	if len(body) != 1 {
		return 0, fmt.Errorf("GetRole: %d values in reply", len(body))
	}
	n, ok := toInt(body[0])
	if !ok {
		return 0, fmt.Errorf("GetRole: unexpected reply type %T", body[0])
	}
	return uint32(n), nil
}

func (a client) states(ctx context.Context, r Ref) ([]string, error) {
	body, err := a.c.Call(ctx, r, ifaceAccessible, "GetState")
	if err != nil {
		return nil, err
	}
	if len(body) != 1 {
		return nil, fmt.Errorf("GetState: %d values in reply", len(body))
	}
	words, ok := body[0].([]uint32)
	if !ok {
		return nil, fmt.Errorf("GetState: unexpected reply type %T", body[0])
	}
	return decodeStates(words), nil
}

func (a client) interfaces(ctx context.Context, r Ref) ([]string, error) {
	body, err := a.c.Call(ctx, r, ifaceAccessible, "GetInterfaces")
	if err != nil {
		return nil, err
	}
	if len(body) != 1 {
		return nil, fmt.Errorf("GetInterfaces: %d values in reply", len(body))
	}
	list, ok := body[0].([]string)
	if !ok {
		return nil, fmt.Errorf("GetInterfaces: unexpected reply type %T", body[0])
	}
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = shortInterface(s)
	}
	return out, nil
}

func (a client) intProp(ctx context.Context, r Ref, iface, name string) (int, error) {
	v, err := a.c.Prop(ctx, r, iface, name)
	if err != nil {
		return 0, err
	}
	n, ok := toInt(v)
	if !ok {
		return 0, fmt.Errorf("%s: unexpected type %T", name, v)
	}
	return n, nil
}

func (a client) strProp(ctx context.Context, r Ref, iface, name string) (string, error) {
	v, err := a.c.Prop(ctx, r, iface, name)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s: unexpected type %T", name, v)
	}
	return s, nil
}

func (a client) boolProp(ctx context.Context, r Ref, iface, name string) (bool, error) {
	v, err := a.c.Prop(ctx, r, iface, name)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s: unexpected type %T", name, v)
	}
	return b, nil
}

// extents returns x, y, width, height for a coordinate type (0 screen, 1
// window, 2 parent).
func (a client) extents(ctx context.Context, r Ref, coord uint32) ([4]int, error) {
	var out [4]int
	body, err := a.c.Call(ctx, r, ifaceComponent, "GetExtents", coord)
	if err != nil {
		return out, err
	}
	if len(body) != 1 {
		return out, fmt.Errorf("GetExtents: %d values in reply", len(body))
	}
	st, ok := body[0].([]any)
	if !ok || len(st) != 4 {
		return out, fmt.Errorf("GetExtents: unexpected reply %T", body[0])
	}
	for i, v := range st {
		n, ok := toInt(v)
		if !ok {
			return out, fmt.Errorf("GetExtents: unexpected element type %T", v)
		}
		out[i] = n
	}
	return out, nil
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint:
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		return int(n), true
	case uint64:
		return int(n), true
	}
	return 0, false
}
