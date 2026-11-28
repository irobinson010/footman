package main

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"
)

// Node is one element of the dumped tree. By default it carries no text and no
// names, only lengths (ADR-0046 and issue #112).
type Node struct {
	Role       string   `json:"role"`
	RoleID     uint32   `json:"role_id"`
	NameLen    int      `json:"name_len"`
	Name       string   `json:"name,omitempty"`
	States     []string `json:"states,omitempty"`
	Interfaces []string `json:"interfaces,omitempty"`
	Actions    []string `json:"actions,omitempty"`
	TextLen    *int     `json:"text_len,omitempty"`
	Text       string   `json:"text,omitempty"`
	Sensitive  bool     `json:"sensitive,omitempty"`
	Extents    *Extents `json:"extents,omitempty"`
	ChildCount int      `json:"child_count"`
	Children   []*Node  `json:"children,omitempty"`
	Errors     []string `json:"errors,omitempty"`
}

// Extents is x, y, width, height in two coordinate systems.
type Extents struct {
	Screen *[4]int `json:"screen,omitempty"`
	Window *[4]int `json:"window,omitempty"`
	Err    string  `json:"err,omitempty"`
}

// WalkOptions bounds and shapes a walk.
type WalkOptions struct {
	MaxDepth     int
	MaxNodes     int
	Budget       time.Duration // total time for one application
	CallTimeout  time.Duration // per D-Bus call
	IncludeNames bool          // first 40 characters of names (sensitive)
	IncludeText  bool          // first 80 characters of text (sensitive)
	Extents      bool
}

// WalkStats says how the walk ended.
type WalkStats struct {
	Nodes     int
	Truncated string // "", "max-nodes" or "time-budget"
	Elapsed   time.Duration
	Errors    int
}

const (
	nameSample = 40
	textSample = 80
)

type qitem struct {
	node  *Node
	ref   Ref
	depth int
}

// walk dumps a bounded breadth-first tree below app (the application root).
func walk(ctx context.Context, c client, app Ref, o WalkOptions, now func() time.Time) (*Node, WalkStats) {
	start := now()
	var st WalkStats
	ctx, cancel := context.WithTimeout(ctx, o.Budget)
	defer cancel()

	root := &Node{}
	queue := []qitem{{root, app, 0}}
	for len(queue) > 0 {
		if ctx.Err() != nil {
			st.Truncated = "time-budget"
			break
		}
		if st.Nodes >= o.MaxNodes {
			st.Truncated = "max-nodes"
			break
		}
		it := queue[0]
		queue = queue[1:]
		st.Nodes++
		kids := describe(ctx, c, it.ref, it.node, o, it.depth < o.MaxDepth)
		for _, k := range kids {
			child := &Node{}
			it.node.Children = append(it.node.Children, child)
			queue = append(queue, qitem{child, k, it.depth + 1})
		}
	}
	// Nodes still queued were seen as children but not described.
	for _, it := range queue {
		it.node.Errors = append(it.node.Errors, "not visited (walk bound reached)")
	}
	st.Elapsed = now().Sub(start)
	count(root, &st)
	return root, st
}

func count(n *Node, st *WalkStats) {
	st.Errors += len(n.Errors)
	for _, c := range n.Children {
		count(c, st)
	}
}

func callCtx(ctx context.Context, o WalkOptions) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, o.CallTimeout)
}

// describe fills n from the element at r and returns the refs of the children
// to visit. Every failure is recorded on the node and the walk goes on.
func describe(ctx context.Context, c client, r Ref, n *Node, o WalkOptions, wantKids bool) []Ref {
	fail := func(what string, err error) {
		n.Errors = append(n.Errors, fmt.Sprintf("%s: %v", what, err))
	}
	cc := func() (context.Context, context.CancelFunc) { return callCtx(ctx, o) }

	var name string
	{
		x, cancel := cc()
		s, err := c.strProp(x, r, ifaceAccessible, "Name")
		cancel()
		if err != nil {
			fail("Name", err)
		}
		name = s
	}
	n.NameLen = utf8.RuneCountInString(name)

	{
		x, cancel := cc()
		id, err := c.role(x, r)
		cancel()
		if err != nil {
			fail("GetRole", err)
		}
		n.RoleID = id
	}
	{
		x, cancel := cc()
		s, err := c.str(x, r, ifaceAccessible, "GetRoleName")
		cancel()
		if err != nil {
			fail("GetRoleName", err)
		}
		n.Role = s
	}
	n.Sensitive = isSensitive(n.RoleID, n.Role, name)

	{
		x, cancel := cc()
		s, err := c.states(x, r)
		cancel()
		if err != nil {
			fail("GetState", err)
		}
		n.States = s
	}
	{
		x, cancel := cc()
		s, err := c.interfaces(x, r)
		cancel()
		if err != nil {
			fail("GetInterfaces", err)
		}
		n.Interfaces = s
	}

	if o.IncludeNames && !n.Sensitive {
		n.Name = truncRunes(name, nameSample)
	}

	if hasIface(n.Interfaces, "Action") && !n.Sensitive {
		describeActions(ctx, c, r, n, o)
	}
	if hasIface(n.Interfaces, "Text") && !n.Sensitive {
		describeText(ctx, c, r, n, o)
	}
	if hasIface(n.Interfaces, "Component") && o.Extents {
		describeExtents(ctx, c, r, n, o)
	}

	if wantKids {
		x, cancel := cc()
		kids, err := c.children(x, r)
		cancel()
		if err != nil {
			fail("GetChildren", err)
		}
		n.ChildCount = len(kids)
		return kids
	}
	x, cancel := cc()
	cnt, err := c.intProp(x, r, ifaceAccessible, "ChildCount")
	cancel()
	if err != nil {
		fail("ChildCount", err)
	}
	n.ChildCount = cnt
	return nil
}

func describeActions(ctx context.Context, c client, r Ref, n *Node, o WalkOptions) {
	x, cancel := callCtx(ctx, o)
	cnt, err := c.intProp(x, r, ifaceAction, "NActions")
	cancel()
	if err != nil {
		n.Errors = append(n.Errors, fmt.Sprintf("NActions: %v", err))
		return
	}
	if cnt > 8 {
		cnt = 8
	}
	for i := 0; i < cnt; i++ {
		x, cancel := callCtx(ctx, o)
		body, err := c.c.Call(x, r, ifaceAction, "GetName", int32(i))
		cancel()
		if err != nil {
			n.Errors = append(n.Errors, fmt.Sprintf("Action.GetName: %v", err))
			return
		}
		if len(body) == 1 {
			if s, ok := body[0].(string); ok {
				n.Actions = append(n.Actions, s)
			}
		}
	}
}

func describeText(ctx context.Context, c client, r Ref, n *Node, o WalkOptions) {
	x, cancel := callCtx(ctx, o)
	ln, err := c.intProp(x, r, ifaceText, "CharacterCount")
	cancel()
	if err != nil {
		n.Errors = append(n.Errors, fmt.Sprintf("CharacterCount: %v", err))
		return
	}
	n.TextLen = &ln
	// Terminals can show anything; text sampling is never done for them.
	if !o.IncludeText || ln == 0 || n.Role == "terminal" {
		return
	}
	end := ln
	if end > textSample {
		end = textSample
	}
	x, cancel = callCtx(ctx, o)
	body, err := c.c.Call(x, r, ifaceText, "GetText", int32(0), int32(end))
	cancel()
	if err != nil {
		n.Errors = append(n.Errors, fmt.Sprintf("Text.GetText: %v", err))
		return
	}
	if len(body) == 1 {
		if s, ok := body[0].(string); ok {
			n.Text = truncRunes(s, textSample)
		}
	}
}

func describeExtents(ctx context.Context, c client, r Ref, n *Node, o WalkOptions) {
	e := &Extents{}
	x, cancel := callCtx(ctx, o)
	s, err := c.extents(x, r, 0)
	cancel()
	if err != nil {
		e.Err = err.Error()
	} else {
		e.Screen = &s
	}
	x, cancel = callCtx(ctx, o)
	w, err := c.extents(x, r, 1)
	cancel()
	if err != nil {
		if e.Err == "" {
			e.Err = err.Error()
		}
	} else {
		e.Window = &w
	}
	n.Extents = e
}

func hasIface(list []string, name string) bool {
	for _, s := range list {
		if s == name {
			return true
		}
	}
	return false
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "..."
}
