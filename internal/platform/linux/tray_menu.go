//go:build linux

package linux

import (
	"strconv"
	"sync"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

// The menu is a com.canonical.dbusmenu tree. This file is the model (pure
// data, built from the tray state) and its D-Bus encoding; tray.go serves it.

// actionKind is what clicking a menu item does.
type actionKind int

const (
	actNone actionKind = iota
	actToggleListening
	actToggleQuiet
	actStop
	actSettings
	actPlugins
	actAllow
	actDeny
	actQuit
)

// Fixed item IDs; 0 is the root.
const (
	idRoot int32 = iota
	idStatus
	idListen
	idQuiet
	idStop
	idSep1
	idSettings
	idPlugins
	idPending
	idSep2
	idQuit
)

// Confirmation items get IDs from idPendingBase up, four to a confirmation
// (the submenu, its detail line, Allow and Deny). A confirmation keeps its
// slot for as long as it is pending and a slot is never reused, so a click on
// a menu the panel still shows from before a change cannot land on another
// confirmation: its ID is simply unknown by then.
const (
	idPendingBase int32 = 1000
	idPerPending  int32 = 4
	// maxPending is how many confirmations the menu lists.
	maxPending = 20
)

type itemKind int

const (
	kindStandard itemKind = iota
	kindSeparator
	kindCheck
)

type menuItem struct {
	id      int32
	label   string
	kind    itemKind
	checked bool
	enabled bool
	icon    string
	// children is the submenu; a nil slice means a plain item.
	children []menuItem
	act      actionKind
	// arg is the confirmation ID of an Allow or Deny item.
	arg string
}

// slotTable hands out the slots of pending confirmations.
type slotTable struct {
	next  int32
	slots map[string]int32
}

// slot returns the slot of confirmation id, giving it a new one if needed.
func (s *slotTable) slot(id string) int32 {
	if n, ok := s.slots[id]; ok {
		return n
	}
	if s.slots == nil {
		s.slots = map[string]int32{}
	}
	n := s.next
	s.next++
	s.slots[id] = n
	return n
}

// keep forgets the slots of confirmations that are no longer pending.
func (s *slotTable) keep(pending []platform.TrayConfirmation) {
	live := make(map[string]bool, len(pending))
	for _, p := range pending {
		live[p.ID] = true
	}
	for id := range s.slots {
		if !live[id] {
			delete(s.slots, id)
		}
	}
}

// menuLabelMax and menuDetailMax cut the text of a confirmation to what a menu
// can show. The full text is in the notification and `footman confirm list`.
const (
	menuLabelMax  = 60
	menuDetailMax = 90
)

// buildMenu returns the items under the root, top to bottom.
func buildMenu(v trayView, st platform.TrayState, slots *slotTable) []menuItem {
	items := []menuItem{
		{id: idStatus, label: v.line, enabled: false},
		{id: idListen, label: "Listening for wake word", kind: kindCheck, checked: st.Listening, enabled: st.WakeAvailable, act: actToggleListening, icon: "audio-input-microphone"},
		{id: idQuiet, label: "Quiet mode", kind: kindCheck, checked: st.Quiet, enabled: true, act: actToggleQuiet, icon: "player-volume-muted"},
		{id: idStop, label: "Stop everything", enabled: true, act: actStop, icon: "process-stop"},
		{id: idSep1, kind: kindSeparator, enabled: true},
		{id: idSettings, label: "Settings…", enabled: st.SettingsAvailable, act: actSettings, icon: "configure"},
		{id: idPlugins, label: "Plugins…", enabled: st.SettingsAvailable, act: actPlugins, icon: "preferences-plugin"},
	}
	slots.keep(st.Pending)
	if n := len(st.Pending); n > 0 {
		sub := make([]menuItem, 0, n)
		for i, p := range st.Pending {
			if i == maxPending {
				break
			}
			base := idPendingBase + slots.slot(p.ID)*idPerPending
			sub = append(sub, menuItem{
				id: base, label: trimLabel(p.Title, menuLabelMax), enabled: true,
				children: []menuItem{
					{id: base + 1, label: trimLabel(p.Detail, menuDetailMax), enabled: false},
					{id: base + 2, label: "Allow", enabled: true, act: actAllow, arg: p.ID, icon: "dialog-ok-apply"},
					{id: base + 3, label: "Deny", enabled: true, act: actDeny, arg: p.ID, icon: "dialog-cancel"},
				},
			})
		}
		label := "Pending confirmations"
		if n > 1 {
			label += " (" + strconv.Itoa(n) + ")"
		}
		items = append(items, menuItem{id: idPending, label: label, enabled: true, children: sub, icon: "dialog-question"})
	}
	return append(items,
		menuItem{id: idSep2, kind: kindSeparator, enabled: true},
		menuItem{id: idQuit, label: "Quit Footman", enabled: true, act: actQuit, icon: "application-exit"},
	)
}

// find returns the item with the ID in items, searching submenus.
func find(items []menuItem, id int32) (menuItem, bool) {
	for _, it := range items {
		if it.id == id {
			return it, true
		}
		if sub, ok := find(it.children, id); ok {
			return sub, true
		}
	}
	return menuItem{}, false
}

// equalItems reports whether two menus look and act the same.
func equalItems(a, b []menuItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.id != y.id || x.label != y.label || x.kind != y.kind || x.checked != y.checked || x.enabled != y.enabled ||
			x.icon != y.icon || x.act != y.act || x.arg != y.arg || (x.children == nil) != (y.children == nil) ||
			!equalItems(x.children, y.children) {
			return false
		}
	}
	return true
}

// ---- dbusmenu encoding ----

// menuLayout is (ia{sv}av): an item, its properties and its children, each
// child a variant holding a menuLayout.
type menuLayout struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// menuProps is (ia{sv}), for GetGroupProperties.
type menuProps struct {
	ID    int32
	Props map[string]dbus.Variant
}

// menuEvent is (isvu), for EventGroup.
type menuEvent struct {
	ID      int32
	EventID string
	Data    dbus.Variant
	Time    uint32
}

// props is the dbusmenu property map of an item; only the names asked for
// (all, if none) and only those that differ from the protocol default.
func (it menuItem) props(want []string) map[string]dbus.Variant {
	all := map[string]dbus.Variant{}
	switch it.kind {
	case kindSeparator:
		all["type"] = dbus.MakeVariant("separator")
	default:
		all["label"] = dbus.MakeVariant(it.label)
	}
	if !it.enabled {
		all["enabled"] = dbus.MakeVariant(false)
	}
	if it.kind == kindCheck {
		all["toggle-type"] = dbus.MakeVariant("checkmark")
		state := int32(0)
		if it.checked {
			state = 1
		}
		all["toggle-state"] = dbus.MakeVariant(state)
	}
	if it.icon != "" {
		all["icon-name"] = dbus.MakeVariant(it.icon)
	}
	if it.children != nil {
		all["children-display"] = dbus.MakeVariant("submenu")
	}
	if len(want) == 0 {
		return all
	}
	out := make(map[string]dbus.Variant, len(want))
	for _, n := range want {
		if v, ok := all[n]; ok {
			out[n] = v
		}
	}
	return out
}

// layout encodes the item and, to depth levels below it (-1 for all), its
// children.
func (it menuItem) layout(depth int32, want []string) menuLayout {
	l := menuLayout{ID: it.id, Props: it.props(want), Children: []dbus.Variant{}}
	if depth == 0 {
		return l
	}
	for _, c := range it.children {
		l.Children = append(l.Children, dbus.MakeVariant(c.layout(depth-1, want)))
	}
	return l
}

// dbusMenu is the com.canonical.dbusmenu object. Its methods are called by
// the panel, each in its own goroutine.
type dbusMenu struct {
	t *tray

	mu    sync.Mutex
	items []menuItem
	rev   uint32
}

func (m *dbusMenu) snapshot() ([]menuItem, uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.items, m.rev
}

// set replaces the menu and reports whether it changed (and so the revision
// went up).
func (m *dbusMenu) set(items []menuItem) (rev uint32, changed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rev != 0 && equalItems(m.items, items) {
		return m.rev, false
	}
	m.items = items
	m.rev++
	return m.rev, true
}

func (m *dbusMenu) root() menuItem {
	items, _ := m.snapshot()
	return menuItem{id: idRoot, enabled: true, children: items}
}

// GetLayout implements com.canonical.dbusmenu.
func (m *dbusMenu) GetLayout(parent, depth int32, props []string) (uint32, menuLayout, *dbus.Error) {
	items, rev := m.snapshot()
	it, ok := find([]menuItem{{id: idRoot, enabled: true, children: items}}, parent)
	if !ok {
		return rev, menuLayout{}, dbus.MakeFailedError(errNoItem(parent))
	}
	return rev, it.layout(depth, props), nil
}

// GetGroupProperties implements com.canonical.dbusmenu.
func (m *dbusMenu) GetGroupProperties(ids []int32, props []string) ([]menuProps, *dbus.Error) {
	root := []menuItem{m.root()}
	out := []menuProps{}
	if len(ids) == 0 { // all of them
		var walk func(items []menuItem)
		walk = func(items []menuItem) {
			for _, it := range items {
				out = append(out, menuProps{ID: it.id, Props: it.props(props)})
				walk(it.children)
			}
		}
		walk(root[0].children)
		return out, nil
	}
	for _, id := range ids {
		if it, ok := find(root, id); ok {
			out = append(out, menuProps{ID: id, Props: it.props(props)})
		}
	}
	return out, nil
}

// GetProperty implements com.canonical.dbusmenu.
func (m *dbusMenu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	it, ok := find([]menuItem{m.root()}, id)
	if !ok {
		return dbus.Variant{}, dbus.MakeFailedError(errNoItem(id))
	}
	v, ok := it.props([]string{name})[name]
	if !ok {
		return dbus.Variant{}, dbus.MakeFailedError(errNoProp(name))
	}
	return v, nil
}

// Event implements com.canonical.dbusmenu: a click on an item. Opening and
// closing a menu and hovering over an item are ignored.
func (m *dbusMenu) Event(id int32, event string, _ dbus.Variant, _ uint32) *dbus.Error {
	if event != "clicked" {
		return nil
	}
	items, _ := m.snapshot()
	it, ok := find(items, id)
	if !ok {
		return dbus.MakeFailedError(errNoItem(id))
	}
	if it.enabled {
		m.t.act(it)
	}
	return nil
}

// EventGroup implements com.canonical.dbusmenu.
func (m *dbusMenu) EventGroup(events []menuEvent) ([]int32, *dbus.Error) {
	var bad []int32
	for _, e := range events {
		if err := m.Event(e.ID, e.EventID, e.Data, e.Time); err != nil {
			bad = append(bad, e.ID)
		}
	}
	if len(bad) > 0 && len(bad) == len(events) {
		return bad, dbus.MakeFailedError(errNoItem(bad[0]))
	}
	return bad, nil
}

// AboutToShow implements com.canonical.dbusmenu: the panel is about to show
// the item's submenu. The state is read again, and the answer says whether the
// layout changed since the panel last asked.
func (m *dbusMenu) AboutToShow(int32) (bool, *dbus.Error) {
	_, before := m.snapshot()
	m.t.refresh()
	_, after := m.snapshot()
	return before != after, nil
}

// AboutToShowGroup implements com.canonical.dbusmenu.
func (m *dbusMenu) AboutToShowGroup(ids []int32) (updates, errs []int32, _ *dbus.Error) {
	_, before := m.snapshot()
	m.t.refresh()
	_, after := m.snapshot()
	if before != after && len(ids) > 0 {
		updates = []int32{ids[0]}
	}
	return updates, nil, nil
}

type menuError string

func (e menuError) Error() string { return string(e) }

func errNoItem(id int32) error { return menuError("no menu item " + strconv.Itoa(int(id))) }
func errNoProp(name string) error {
	return menuError("no property " + name)
}
