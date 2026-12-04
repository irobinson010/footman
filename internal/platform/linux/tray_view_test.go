//go:build linux

package linux

import (
	"bytes"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/irobinson010/footman/internal/platform"
)

func TestTrayViewMapping(t *testing.T) {
	cases := []struct {
		name   string
		mic    platform.TrayStatus
		st     platform.TrayState
		icon   iconKind
		status string
		line   string
		text   string
	}{
		{"never set is off", 0, platform.TrayState{}, iconOff, sniActive, "Microphone off", "Microphone off"},
		{"off", platform.MicOff, platform.TrayState{Persona: "Ashford"}, iconOff, sniActive, "Microphone off", "Ashford: Microphone off"},
		{"listening", platform.WakeListening, platform.TrayState{Persona: "Ashford"}, iconListening, sniActive,
			"Listening for the wake word", "Ashford: Listening for the wake word"},
		{"recording needs attention", platform.Recording, platform.TrayState{Persona: "Ashford"}, iconRecording, sniNeedsAttention,
			"Recording", "Ashford: Recording"},
		{"recording beats speaking", platform.Recording, platform.TrayState{Busy: platform.TraySpeaking}, iconRecording, sniNeedsAttention,
			"Recording", "Recording"},
		{"speaking, microphone on", platform.WakeListening, platform.TrayState{Persona: "Ashford", Busy: platform.TraySpeaking}, iconSpeaking, sniActive,
			"Speaking", "Ashford: Speaking\nMicrophone: listening for the wake word"},
		{"working, microphone off", platform.MicOff, platform.TrayState{Busy: platform.TrayWorking}, iconWorking, sniActive,
			"Working", "Working\nMicrophone: off"},
		{"quiet mode shows", platform.WakeListening, platform.TrayState{Quiet: true}, iconListening, sniActive,
			"Listening for the wake word", "Listening for the wake word\nQuiet mode"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newTrayView(c.mic, c.st)
			if v.icon != c.icon || v.status != c.status || v.line != c.line || v.text != c.text || v.title != "Footman" {
				t.Errorf("view = %+v, want icon %v status %s line %q text %q", v, c.icon, c.status, c.line, c.text)
			}
		})
	}
}

func TestEveryIconHasAThemeNameAndPixmaps(t *testing.T) {
	seen := map[string][]byte{}
	for _, k := range []iconKind{iconOff, iconListening, iconRecording, iconWorking, iconSpeaking} {
		if iconTheme[k] == "" {
			t.Errorf("icon %d has no theme name", k)
		}
		pm := iconPixmaps(k)
		if len(pm) != len(pixmapSizes) {
			t.Fatalf("icon %d: %d pixmaps", k, len(pm))
		}
		for i, p := range pm {
			n := pixmapSizes[i]
			if int(p.W) != n || int(p.H) != n || len(p.Data) != n*n*4 {
				t.Errorf("icon %d size %d: %dx%d with %d bytes", k, n, p.W, p.H, len(p.Data))
			}
			// The corner is outside the badge (transparent); the centre is
			// inside it (opaque).
			if p.Data[0] != 0 {
				t.Errorf("icon %d size %d: corner alpha %d", k, n, p.Data[0])
			}
			mid := ((n/2)*n + n/2) * 4
			if p.Data[mid] != 255 {
				t.Errorf("icon %d size %d: centre alpha %d", k, n, p.Data[mid])
			}
		}
		for other, data := range seen {
			if bytes.Equal(data, pm[0].Data) {
				t.Errorf("icon %d draws the same as %s", k, other)
			}
		}
		seen[iconTheme[k]] = pm[0].Data
		if again := iconPixmaps(k); &again[0] != &pm[0] {
			t.Errorf("icon %d: pixmaps are not cached", k)
		}
	}
}

func TestBadgeColorsDifferByState(t *testing.T) {
	colors := map[rgb]iconKind{}
	for _, k := range []iconKind{iconOff, iconListening, iconRecording, iconWorking} {
		c := badgeColor(k)
		if prev, dup := colors[c]; dup {
			t.Errorf("icons %d and %d share a badge color", prev, k)
		}
		colors[c] = k
	}
}

func pending(ids ...string) []platform.TrayConfirmation {
	var out []platform.TrayConfirmation
	for _, id := range ids {
		out = append(out, platform.TrayConfirmation{ID: id, Title: "Run " + id + "?", Detail: "rm -rf /tmp/" + id})
	}
	return out
}

func TestBuildMenuShape(t *testing.T) {
	var slots slotTable
	st := platform.TrayState{WakeAvailable: true, Listening: true, Quiet: false, SettingsAvailable: true}
	v := newTrayView(platform.WakeListening, st)
	items := buildMenu(v, st, &slots)
	var labels []string
	for _, it := range items {
		if it.kind == kindSeparator {
			labels = append(labels, "-")
		} else {
			labels = append(labels, it.label)
		}
	}
	want := "Listening for the wake word|Listening for wake word|Quiet mode|Stop everything|-|Settings…|Plugins…|-|Quit Footman"
	if got := strings.Join(labels, "|"); got != want {
		t.Errorf("menu = %s\nwant   %s", got, want)
	}
	byID := func(id int32) menuItem {
		it, ok := find(items, id)
		if !ok {
			t.Fatalf("no item %d", id)
		}
		return it
	}
	if it := byID(idStatus); it.enabled {
		t.Error("the status line is enabled")
	}
	if it := byID(idListen); it.kind != kindCheck || !it.checked || !it.enabled || it.act != actToggleListening {
		t.Errorf("listening item = %+v", it)
	}
	if it := byID(idQuiet); it.kind != kindCheck || it.checked || it.act != actToggleQuiet {
		t.Errorf("quiet item = %+v", it)
	}
	if it := byID(idSettings); !it.enabled || it.act != actSettings {
		t.Errorf("settings item = %+v", it)
	}
	if it := byID(idPlugins); it.act != actPlugins {
		t.Errorf("plugins item = %+v", it)
	}
	if it := byID(idQuit); it.act != actQuit {
		t.Errorf("quit item = %+v", it)
	}
}

func TestBuildMenuDisabledItems(t *testing.T) {
	var slots slotTable
	st := platform.TrayState{} // no wake engine, no settings page
	items := buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	for _, id := range []int32{idListen, idSettings, idPlugins} {
		if it, _ := find(items, id); it.enabled {
			t.Errorf("item %d (%s) is enabled", id, it.label)
		}
	}
	for _, id := range []int32{idQuiet, idStop, idQuit} {
		if it, _ := find(items, id); !it.enabled {
			t.Errorf("item %d (%s) is disabled", id, it.label)
		}
	}
}

func TestBuildMenuPending(t *testing.T) {
	var slots slotTable
	st := platform.TrayState{Pending: pending("7")}
	items := buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	sub, ok := find(items, idPending)
	if !ok || sub.label != "Pending confirmations" || len(sub.children) != 1 {
		t.Fatalf("pending submenu = %+v", sub)
	}
	one := sub.children[0]
	if one.label != "Run 7?" || len(one.children) != 3 {
		t.Fatalf("confirmation item = %+v", one)
	}
	detail, allow, deny := one.children[0], one.children[1], one.children[2]
	if detail.enabled || detail.label != "rm -rf /tmp/7" {
		t.Errorf("detail line = %+v", detail)
	}
	if allow.act != actAllow || allow.arg != "7" || deny.act != actDeny || deny.arg != "7" {
		t.Errorf("allow/deny = %+v %+v", allow, deny)
	}

	// Two pending: the count shows; and the first keeps its item IDs.
	st.Pending = pending("7", "8")
	items = buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	sub, _ = find(items, idPending)
	if sub.label != "Pending confirmations (2)" || len(sub.children) != 2 {
		t.Fatalf("pending submenu = %+v", sub)
	}
	if sub.children[0].id != one.id || sub.children[1].id == one.id {
		t.Errorf("item IDs moved: %d then %d, was %d", sub.children[0].id, sub.children[1].id, one.id)
	}

	// 7 is answered; 8 keeps its ID and 7's ID no longer finds anything, so a
	// click on the stale menu cannot land on 8.
	eight := sub.children[1]
	st.Pending = pending("8")
	items = buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	if _, ok := find(items, allow.id); ok {
		t.Error("the answered confirmation's Allow item is still there")
	}
	if got, ok := find(items, eight.children[1].id); !ok || got.arg != "8" {
		t.Errorf("8's Allow item moved: %+v", got)
	}
	// A new confirmation never takes 7's slot.
	st.Pending = pending("8", "9")
	items = buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	nine, _ := find(items, idPending)
	if nine.children[1].id == one.id {
		t.Error("a new confirmation reused an old slot")
	}

	// No pending, no submenu.
	st.Pending = nil
	items = buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	if _, ok := find(items, idPending); ok {
		t.Error("pending submenu shown with nothing pending")
	}
}

func TestBuildMenuTrimsLongConfirmations(t *testing.T) {
	var slots slotTable
	long := strings.Repeat("word ", 100)
	st := platform.TrayState{Pending: []platform.TrayConfirmation{{ID: "1", Title: long, Detail: long + "\nsecond line"}}}
	items := buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	sub, _ := find(items, idPending)
	title := sub.children[0].label
	detail := sub.children[0].children[0].label
	if r := []rune(title); len(r) != menuLabelMax || r[len(r)-1] != '…' {
		t.Errorf("title = %q (%d runes)", title, len(r))
	}
	if r := []rune(detail); len(r) != menuDetailMax || strings.Contains(detail, "\n") {
		t.Errorf("detail = %q (%d runes)", detail, len(r))
	}
}

func TestBuildMenuCapsPending(t *testing.T) {
	var slots slotTable
	var ids []string
	for i := range maxPending + 5 {
		ids = append(ids, string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	st := platform.TrayState{Pending: pending(ids...)}
	items := buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	sub, _ := find(items, idPending)
	if len(sub.children) != maxPending {
		t.Errorf("%d confirmations listed, want %d", len(sub.children), maxPending)
	}
}

func TestMenuItemProps(t *testing.T) {
	str := func(v dbus.Variant) string { s, _ := v.Value().(string); return s }
	sep := menuItem{id: idSep1, kind: kindSeparator, enabled: true}.props(nil)
	if str(sep["type"]) != "separator" || len(sep) != 1 {
		t.Errorf("separator props = %v", sep)
	}
	chk := menuItem{id: idListen, label: "L", kind: kindCheck, checked: true, enabled: false, icon: "x"}.props(nil)
	if str(chk["label"]) != "L" || str(chk["toggle-type"]) != "checkmark" || chk["toggle-state"].Value() != int32(1) ||
		chk["enabled"].Value() != false || str(chk["icon-name"]) != "x" {
		t.Errorf("check props = %v", chk)
	}
	plain := menuItem{id: idStop, label: "S", enabled: true}.props(nil)
	if _, has := plain["enabled"]; has || len(plain) != 1 {
		t.Errorf("an enabled plain item should carry only its label: %v", plain)
	}
	sub := menuItem{id: idPending, label: "P", enabled: true, children: []menuItem{{id: 1000}}}.props([]string{"children-display", "nope"})
	if str(sub["children-display"]) != "submenu" || len(sub) != 1 {
		t.Errorf("filtered props = %v", sub)
	}
}

func TestMenuLayoutDepth(t *testing.T) {
	var slots slotTable
	st := platform.TrayState{Pending: pending("1")}
	items := buildMenu(newTrayView(platform.MicOff, st), st, &slots)
	root := menuItem{id: idRoot, enabled: true, children: items}
	if l := root.layout(0, nil); len(l.Children) != 0 {
		t.Errorf("depth 0 has %d children", len(l.Children))
	}
	if l := root.layout(1, nil); len(l.Children) != len(items) {
		t.Errorf("depth 1 has %d children, want %d", len(l.Children), len(items))
	} else if sub, _ := l.Children[len(l.Children)-3].Value().(menuLayout); len(sub.Children) != 0 {
		t.Errorf("depth 1 went into a submenu")
	}
	full := root.layout(-1, nil)
	var count func(l menuLayout) int
	count = func(l menuLayout) int {
		n := 1
		for _, c := range l.Children {
			n += count(c.Value().(menuLayout))
		}
		return n
	}
	// root + 8 items + pending submenu + its confirmation + 3 children
	if got := count(full); got != 1+9+1+3+1 {
		t.Errorf("full layout has %d items", got)
	}
}

func TestEqualItems(t *testing.T) {
	var s1, s2 slotTable
	st := platform.TrayState{WakeAvailable: true, Pending: pending("1")}
	v := newTrayView(platform.MicOff, st)
	a, b := buildMenu(v, st, &s1), buildMenu(v, st, &s2)
	if !equalItems(a, b) {
		t.Error("the same state built two different menus")
	}
	st.Quiet = true
	if equalItems(a, buildMenu(v, st, &s2)) {
		t.Error("quiet mode did not change the menu")
	}
}
