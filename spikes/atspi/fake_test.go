package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeNode is one scripted accessible.
type fakeNode struct {
	name     string
	roleID   uint32
	roleName string
	states   []string
	ifaces   []string // short names, "Text", "Action"...
	kids     []Ref
	text     string
	actions  []string
	delay    time.Duration // slows every call on this node (honours ctx)
}

// fakeBus is a scripted Caller shaped like godbus replies. It records every
// call so tests can assert on what the probe asked for.
type fakeBus struct {
	mu    sync.Mutex
	nodes map[Ref]*fakeNode
	apps  []Ref
	pids  map[string]uint32
	props map[string]any // "iface.name" on busRef (session fake)
	addr  string
	log   []string
	texts []Ref // refs GetText was called on
	sizes []Ref // refs CharacterCount was read on
}

func newFakeBus() *fakeBus {
	return &fakeBus{nodes: map[Ref]*fakeNode{}, pids: map[string]uint32{}, props: map[string]any{}}
}

// add registers a node and returns its ref.
func (f *fakeBus) add(bus, path string, n *fakeNode) Ref {
	r := Ref{bus, path}
	f.nodes[r] = n
	return r
}

func (f *fakeBus) record(s string) {
	f.mu.Lock()
	f.log = append(f.log, s)
	f.mu.Unlock()
}

func stateWords(names []string) []uint32 {
	words := make([]uint32, 2)
	for _, n := range names {
		for i, sn := range stateNames {
			if sn == n {
				words[i/32] |= 1 << (uint(i) % 32)
			}
		}
	}
	return words
}

func wait(ctx context.Context, d time.Duration) error {
	if d == 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeBus) Call(ctx context.Context, r Ref, iface, method string, args ...any) ([]any, error) {
	f.record(iface + "." + method)
	switch iface + "." + method {
	case ifaceBus + ".GetAddress":
		if f.addr == "" {
			return nil, fmt.Errorf("org.freedesktop.DBus.Error.ServiceUnknown")
		}
		return []any{f.addr}, nil
	case ifaceDBus + ".GetConnectionUnixProcessID":
		bus, _ := args[0].(string)
		return []any{f.pids[bus]}, nil
	}
	var kids []Ref
	var n *fakeNode
	if r == registryRef {
		kids = f.apps
	} else {
		n = f.nodes[r]
		if n == nil {
			return nil, fmt.Errorf("no such object %s", r)
		}
		if err := wait(ctx, n.delay); err != nil {
			return nil, err
		}
		kids = n.kids
	}
	switch iface + "." + method {
	case ifaceAccessible + ".GetChildren":
		out := make([][]any, len(kids))
		for i, k := range kids {
			out[i] = []any{k.Bus, dbus.ObjectPath(k.Path)}
		}
		return []any{out}, nil
	case ifaceAccessible + ".GetRole":
		return []any{n.roleID}, nil
	case ifaceAccessible + ".GetRoleName":
		return []any{n.roleName}, nil
	case ifaceAccessible + ".GetState":
		return []any{stateWords(n.states)}, nil
	case ifaceAccessible + ".GetInterfaces":
		out := []string{"org.a11y.atspi.Accessible"}
		for _, s := range n.ifaces {
			out = append(out, "org.a11y.atspi."+s)
		}
		return []any{out}, nil
	case ifaceAction + ".GetName":
		i := int(args[0].(int32))
		return []any{n.actions[i]}, nil
	case ifaceText + ".GetText":
		f.mu.Lock()
		f.texts = append(f.texts, r)
		f.mu.Unlock()
		rs := []rune(n.text)
		start, end := int(args[0].(int32)), int(args[1].(int32))
		return []any{string(rs[start:end])}, nil
	case ifaceComponent + ".GetExtents":
		if args[0].(uint32) == 1 {
			return []any{[]any{int32(1), int32(2), int32(3), int32(4)}}, nil
		}
		return nil, fmt.Errorf("screen coordinates unavailable")
	}
	return nil, fmt.Errorf("fake: unhandled %s.%s", iface, method)
}

func (f *fakeBus) Prop(ctx context.Context, r Ref, iface, name string) (any, error) {
	f.record("prop " + iface + "." + name)
	if r == busRef {
		if v, ok := f.props[iface+"."+name]; ok {
			return v, nil
		}
		return nil, fmt.Errorf("no such property")
	}
	n := f.nodes[r]
	if n == nil {
		return nil, fmt.Errorf("no such object %s", r)
	}
	if err := wait(ctx, n.delay); err != nil {
		return nil, err
	}
	switch iface + "." + name {
	case ifaceAccessible + ".Name":
		return n.name, nil
	case ifaceAccessible + ".ChildCount":
		return int32(len(n.kids)), nil
	case ifaceText + ".CharacterCount":
		f.mu.Lock()
		f.sizes = append(f.sizes, r)
		f.mu.Unlock()
		return int32(len([]rune(n.text))), nil
	case ifaceAction + ".NActions":
		return int32(len(n.actions)), nil
	case ifaceApp + ".ToolkitName":
		return "fake-toolkit", nil
	case ifaceApp + ".Version":
		return "1.0", nil
	case ifaceApp + ".AtspiVersion":
		return "2.1", nil
	}
	return nil, fmt.Errorf("fake: unhandled property %s.%s", iface, name)
}

// testDeps wires fakes into Deps.
func testDeps(session, a11y *fakeBus, proc ProcInfo) Deps {
	now := time.Unix(1_700_000_000, 0)
	return Deps{
		Session: session,
		Dial: func(addr string) (Caller, func(), error) {
			if addr != session.addr {
				return nil, nil, fmt.Errorf("unexpected address %q", addr)
			}
			return a11y, func() {}, nil
		},
		Proc:  proc,
		Now:   func() time.Time { return now },
		Sleep: func(context.Context, time.Duration) {},
	}
}

func okSession() *fakeBus {
	s := newFakeBus()
	s.addr = "unix:path=/fake/a11y"
	s.props[ifaceStatus+".IsEnabled"] = true
	s.props[ifaceStatus+".ScreenReaderEnabled"] = false
	return s
}

func testOptions() Options {
	return Options{Walk: WalkOptions{MaxDepth: 6, MaxNodes: 500, Budget: 5 * time.Second, CallTimeout: time.Second}}
}

func contains(log []string, s string) bool {
	for _, l := range log {
		if l == s {
			return true
		}
	}
	return false
}

func anyHas(log []string, sub string) bool {
	for _, l := range log {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}
