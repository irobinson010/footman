//go:build linux

package linux

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

// A scripted accessibility bus with AT-SPI-shaped replies: roles as numbers,
// states as two-word bitsets, children as a(so), extents as (iiii), offsets
// in the unit the simulated toolkit counts (code points, or UTF-16 units for
// "Qt"). It never touches D-Bus.

const (
	fakeRoot = "/org/a11y/atspi/accessible/root"
)

type fakeNode struct {
	ref      a11yRef
	role     uint32
	states   []int
	name     string
	ifaces   []string
	children []a11yRef
	text     string // UTF-8
	caret    int    // in the toolkit's unit
	sels     [][2]int
	actions  []string
	extents  [4]int
	// application root fields
	toolkit string
	pid     int
}

type fakeA11y struct {
	mu       sync.Mutex
	nodes    map[a11yRef]*fakeNode
	apps     []a11yRef
	units    map[string]textUnit // per bus: how the toolkit counts text
	calls    []string
	gone     map[string]bool // bus names that vanished
	enabled  bool
	setCalls []bool
	dials    int
	dialErr  error
	conn     *fakeConn
	clock    time.Time
	cost     time.Duration
	refuse   map[string]bool // methods that return false
	seq      int
}

func newFakeA11y() *fakeA11y {
	return &fakeA11y{
		nodes:  map[a11yRef]*fakeNode{},
		units:  map[string]textUnit{},
		gone:   map[string]bool{},
		refuse: map[string]bool{},
		clock:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func (f *fakeA11y) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock
}

// addApp registers an application root on the bus.
func (f *fakeA11y) addApp(bus, name, toolkit string, pid int, unit textUnit) a11yRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := a11yRef{Bus: bus, Path: fakeRoot}
	f.nodes[r] = &fakeNode{ref: r, role: roleApplication, name: name, toolkit: toolkit, pid: pid,
		states: []int{stEnabled, stShowing}, ifaces: []string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Application"}}
	f.apps = append(f.apps, r)
	f.units[bus] = unit
	return r
}

// add creates a child of parent and returns its ref.
func (f *fakeA11y) add(parent a11yRef, role uint32, name string, states []int, ifaces ...string) a11yRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	r := a11yRef{Bus: parent.Bus, Path: fmt.Sprintf("/org/a11y/atspi/accessible/%d", f.seq)}
	full := []string{"org.a11y.atspi.Accessible"}
	for _, i := range ifaces {
		full = append(full, "org.a11y.atspi."+i)
	}
	f.nodes[r] = &fakeNode{ref: r, role: role, name: name, states: states, ifaces: full}
	p := f.nodes[parent]
	p.children = append(p.children, r)
	return r
}

func (f *fakeA11y) node(r a11yRef) *fakeNode {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nodes[r]
}

func (f *fakeA11y) setText(r a11yRef, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[r].text = text
}

func (f *fakeA11y) called(s string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, s) {
			n++
		}
	}
	return n
}

func (f *fakeA11y) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

// emit sends a signal as if from the app.
func (f *fakeA11y) emit(sig a11ySignal) {
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	c.events <- sig
}

// kill drops the connection as a bus restart would.
func (f *fakeA11y) kill() {
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	c.kill()
}

// ---- transport ----

type fakeTransport struct{ f *fakeA11y }

func (t fakeTransport) Dial(ctx context.Context) (a11yConn, error) {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.dials++
	if t.f.dialErr != nil {
		return nil, t.f.dialErr
	}
	c := &fakeConn{f: t.f, events: make(chan a11ySignal, 64), dead: make(chan struct{})}
	t.f.conn = c
	return c, nil
}

func (t fakeTransport) Enabled(ctx context.Context) (bool, error) {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	return t.f.enabled, nil
}

func (t fakeTransport) SetEnabled(ctx context.Context, on bool) error {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.enabled = on
	t.f.setCalls = append(t.f.setCalls, on)
	return nil
}

type fakeConn struct {
	f      *fakeA11y
	events chan a11ySignal
	dead   chan struct{}
	once   sync.Once
}

func (c *fakeConn) kill() {
	c.once.Do(func() { close(c.dead); close(c.events) })
}

func (c *fakeConn) Alive() bool {
	select {
	case <-c.dead:
		return false
	default:
		return true
	}
}

func (c *fakeConn) Close() error { c.kill(); return nil }

func (c *fakeConn) Events(ctx context.Context) (<-chan a11ySignal, error) {
	out := make(chan a11ySignal, 64)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case s, ok := <-c.events:
				if !ok {
					return
				}
				out <- s
			}
		}
	}()
	return out, nil
}

func unknownObject() error {
	return dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}
}

func (c *fakeConn) Prop(ctx context.Context, r a11yRef, iface, name string) (any, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "prop "+iface+"."+name)
	f.clock = f.clock.Add(f.cost)
	if f.gone[r.Bus] {
		return nil, unknownObject()
	}
	n := f.nodes[r]
	if n == nil {
		return nil, unknownObject()
	}
	u := f.units[r.Bus]
	switch iface + "." + name {
	case ifaceAccessible + ".Name":
		return n.name, nil
	case ifaceApplic + ".ToolkitName":
		return n.toolkit, nil
	case ifaceText + ".CharacterCount":
		return int32(unitLen(n.text, u)), nil
	case ifaceText + ".CaretOffset":
		return int32(n.caret), nil
	case ifaceAction + ".NActions":
		return int32(len(n.actions)), nil
	}
	return nil, fmt.Errorf("fake: no property %s.%s", iface, name)
}

func unitLen(s string, u textUnit) int {
	if u == unitUTF16 {
		return utf16Len(s)
	}
	return len([]rune(s))
}

// sliceUnits slices s by the toolkit's offsets.
func sliceUnits(s string, u textUnit, a, b int) string {
	if u == unitUTF16 {
		w := utf16.Encode([]rune(s))
		if a < 0 || b > len(w) || a > b {
			return ""
		}
		return string(utf16.Decode(w[a:b]))
	}
	r := []rune(s)
	if a < 0 || b > len(r) || a > b {
		return ""
	}
	return string(r[a:b])
}

func bitset(bits []int) []uint32 {
	w := []uint32{0, 0}
	for _, b := range bits {
		w[b/32] |= 1 << (uint(b) % 32)
	}
	return w
}

func (c *fakeConn) Call(ctx context.Context, r a11yRef, iface, method string, args ...any) ([]any, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, iface+"."+method)
	f.clock = f.clock.Add(f.cost)
	if !c.Alive() {
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.Disconnected"}
	}
	if r == a11yRegistryRoot && iface == ifaceAccessible && method == "GetChildren" {
		return []any{refList(f.apps)}, nil
	}
	if r == a11yDaemon && method == "GetConnectionUnixProcessID" {
		bus := args[0].(string)
		root := f.nodes[a11yRef{Bus: bus, Path: fakeRoot}]
		if root == nil {
			return nil, unknownObject()
		}
		return []any{uint32(root.pid)}, nil
	}
	if f.gone[r.Bus] {
		return nil, unknownObject()
	}
	n := f.nodes[r]
	if n == nil {
		return nil, unknownObject()
	}
	u := f.units[r.Bus]
	arg := func(i int) int { v, _ := toInt(args[i]); return v }
	switch iface + "." + method {
	case ifaceAccessible + ".GetChildren":
		return []any{refList(n.children)}, nil
	case ifaceAccessible + ".GetRole":
		return []any{n.role}, nil
	case ifaceAccessible + ".GetState":
		return []any{bitset(n.states)}, nil
	case ifaceAccessible + ".GetInterfaces":
		return []any{append([]string(nil), n.ifaces...)}, nil
	case ifaceComponent + ".GetExtents":
		return []any{[]any{int32(n.extents[0]), int32(n.extents[1]), int32(n.extents[2]), int32(n.extents[3])}}, nil
	case ifaceComponent + ".GrabFocus", ifaceComponent + ".ScrollTo":
		return []any{!f.refuse[method]}, nil
	case ifaceText + ".GetText":
		return []any{sliceUnits(n.text, u, arg(0), arg(1))}, nil
	case ifaceText + ".GetNSelections":
		return []any{int32(len(n.sels))}, nil
	case ifaceText + ".GetSelection":
		i := arg(0)
		if i >= len(n.sels) {
			return nil, fmt.Errorf("fake: no selection %d", i)
		}
		return []any{int32(n.sels[i][0]), int32(n.sels[i][1])}, nil
	case ifaceText + ".RemoveSelection":
		i := arg(0)
		n.sels = append(n.sels[:i], n.sels[i+1:]...)
		return []any{true}, nil
	case ifaceText + ".SetCaretOffset":
		n.caret = arg(0)
		return []any{!f.refuse[method]}, nil
	case ifaceText + ".SetSelection":
		n.sels[arg(0)] = [2]int{arg(1), arg(2)}
		n.caret = arg(2)
		return []any{true}, nil
	case ifaceText + ".AddSelection":
		n.sels = append(n.sels, [2]int{arg(0), arg(1)})
		n.caret = arg(1)
		return []any{true}, nil
	case ifaceText + ".ScrollSubstringTo":
		return []any{true}, nil
	case ifaceText + ".GetStringAtOffset":
		// Words split on spaces, in the toolkit's unit.
		off := arg(0)
		all := sliceUnits(n.text, u, 0, unitLen(n.text, u))
		start, end := wordAt(all, u, off)
		return []any{sliceUnits(n.text, u, start, end), int32(start), int32(end)}, nil
	case ifaceEditable + ".InsertText":
		pos, text, ln := arg(0), args[1].(string), arg(2)
		if ln != unitLen(text, u) {
			return nil, fmt.Errorf("fake: InsertText length %d, want %d", ln, unitLen(text, u))
		}
		whole := sliceUnits(n.text, u, 0, unitLen(n.text, u))
		n.text = sliceUnits(whole, u, 0, pos) + text + sliceUnits(whole, u, pos, unitLen(whole, u))
		return []any{true}, nil
	case ifaceEditable + ".DeleteText":
		a, b := arg(0), arg(1)
		whole := sliceUnits(n.text, u, 0, unitLen(n.text, u))
		n.text = sliceUnits(whole, u, 0, a) + sliceUnits(whole, u, b, unitLen(whole, u))
		return []any{true}, nil
	case ifaceAction + ".GetName":
		return []any{n.actions[arg(0)]}, nil
	case ifaceAction + ".DoAction":
		f.calls = append(f.calls, fmt.Sprintf("did %s#%d", r.Path, arg(0)))
		return []any{true}, nil
	}
	return nil, fmt.Errorf("fake: no method %s.%s", iface, method)
}

// wordAt returns the [start,end) of the space-delimited word containing off,
// in the toolkit's unit.
func wordAt(text string, u textUnit, off int) (int, int) {
	var units []rune
	if u == unitUTF16 {
		for _, w := range utf16.Encode([]rune(text)) {
			units = append(units, rune(w))
		}
	} else {
		units = []rune(text)
	}
	if off >= len(units) {
		return len(units), len(units)
	}
	s, e := off, off
	for s > 0 && units[s-1] != ' ' {
		s--
	}
	for e < len(units) && units[e] != ' ' {
		e++
	}
	return s, e
}

func refList(refs []a11yRef) [][]any {
	out := make([][]any, 0, len(refs))
	for _, r := range refs {
		out = append(out, []any{r.Bus, dbus.ObjectPath(r.Path)})
	}
	return out
}

// ---- test fixtures ----

// fixture is a Kate-like Qt app, a Brave-like Chromium app and a GTK app.
type fixture struct {
	f   *fakeA11y
	a   *Atspi
	win platform.Window
	mu  sync.Mutex
}

func (x *fixture) setWindow(w platform.Window) {
	x.mu.Lock()
	x.win = w
	x.mu.Unlock()
}

func (x *fixture) active(context.Context) (platform.Window, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.win.ID == "" {
		return platform.Window{}, fmt.Errorf("no window: %w", platform.ErrNotFound)
	}
	return x.win, nil
}

func newFixture(t *testing.T, mod func(*AtspiOptions)) *fixture {
	t.Helper()
	f := newFakeA11y()
	x := &fixture{f: f}
	opts := AtspiOptions{
		ActiveWindow:   x.active,
		Now:            f.now,
		PollEvery:      -1,
		Settle:         10 * time.Millisecond,
		ReconnectEvery: 5 * time.Millisecond,
		Sensitive: func(app, role, name string) bool {
			return strings.Contains(name, "PIN") || strings.Contains(app, "keepassxc")
		},
	}
	if mod != nil {
		mod(&opts)
	}
	x.a = newAtspi(fakeTransport{f}, opts)
	t.Cleanup(func() { _ = x.a.Close() })
	return x
}

var (
	stEditableLine = []int{stEnabled, stSensitive, stShowing, stFocusable, stEditable}
)

// kate builds a Qt app (UTF-16 offsets) with a window and a multi-line editor.
func (x *fixture) kate() (frame, editor a11yRef) {
	root := x.f.addApp(":1.10", "kate", "Qt", 100, unitUTF16)
	frame = x.f.add(root, roleFrame, "Kate", []int{stEnabled, stShowing, stActive})
	editor = x.f.add(frame, roleText, "Editor", append([]int{stMultiLine, stFocused}, stEditableLine...), "Text", "EditableText", "Component")
	x.setWindow(platform.Window{ID: "w-kate", App: "org.kde.kate", PID: 100})
	return frame, editor
}
