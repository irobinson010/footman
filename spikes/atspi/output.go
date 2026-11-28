package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

func writeJSON(w io.Writer, rep *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

type kv struct {
	K string
	N int
}

func top(m map[string]int, limit int) []kv {
	out := make([]kv, 0, len(m))
	for k, n := range m {
		out = append(out, kv{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].K < out[j].K
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func fmtKV(l []kv) string {
	parts := make([]string, len(l))
	for i, e := range l {
		parts[i] = fmt.Sprintf("%s=%d", e.K, e.N)
	}
	return strings.Join(parts, " ")
}

// tally gathers per-app counts for the summary.
type tally struct {
	roles, ifaces, actions map[string]int
	sensitive, withText    int
	textLens               []int
	extentsOK, extentsErr  int
	errs                   int
}

func newTally() *tally {
	return &tally{roles: map[string]int{}, ifaces: map[string]int{}, actions: map[string]int{}}
}

func (t *tally) add(n *Node) {
	t.roles[n.Role]++
	for _, i := range n.Interfaces {
		t.ifaces[i]++
	}
	for _, a := range n.Actions {
		t.actions[a]++
	}
	if n.Sensitive {
		t.sensitive++
	}
	if n.TextLen != nil {
		t.withText++
	}
	if n.Extents != nil {
		if n.Extents.Err == "" {
			t.extentsOK++
		} else {
			t.extentsErr++
		}
	}
	t.errs += len(n.Errors)
	for _, c := range n.Children {
		t.add(c)
	}
}

// writeSummary prints the short human summary the owner can paste back. It
// holds counts, role and interface names, and application names only: no
// element names and no text, whatever flags were used for the JSON.
func writeSummary(w io.Writer, rep *Report) {
	p := func(f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) }
	p("AT-SPI probe summary (%s)", rep.Generated)
	st := rep.Status
	p("accessibility bus found: %v; IsEnabled: %s; ScreenReaderEnabled: %s", st.BusAddressFound, tri(st.IsEnabled), tri(st.ScreenReaderEnabled))
	if st.Error != "" {
		p("status error: %s", st.Error)
	}
	for _, e := range rep.Errors {
		p("error: %s", e)
	}
	p("applications on the bus: %d", len(rep.Apps))
	for i := range rep.Apps {
		a := &rep.Apps[i]
		p("")
		p("== %s (process %q, toolkit %s %s, atspi %s)", orDash(a.Name), a.Process, orDash(a.Toolkit), a.ToolkitVersion, orDash(a.AccessibleVer))
		if len(a.ProcFlags) > 0 {
			p("   accessibility switches on its command line: %s", strings.Join(a.ProcFlags, " "))
		}
		if len(a.ProcEnv) > 0 {
			p("   accessibility variables in its environment: %s", strings.Join(a.ProcEnv, " "))
		}
		if a.Skipped != "" {
			p("   %s", a.Skipped)
			continue
		}
		if a.Tree == nil {
			p("   not walked")
			for _, e := range a.Errors {
				p("   error: %s", e)
			}
			continue
		}
		t := newTally()
		t.add(a.Tree)
		trunc := ""
		if a.Truncated != "" {
			trunc = ", stopped at " + a.Truncated
		}
		p("   %d nodes in %d ms%s; %d call errors", a.Nodes, a.WalkMillis, trunc, t.errs)
		p("   roles:      %s", fmtKV(top(t.roles, 12)))
		p("   interfaces: %s", fmtKV(top(t.ifaces, 12)))
		if len(t.actions) > 0 {
			p("   actions:    %s", fmtKV(top(t.actions, 10)))
		}
		p("   text elements: %d; password-like (skipped, never read): %d", t.withText, t.sensitive)
		if t.extentsOK+t.extentsErr > 0 {
			p("   GetExtents: %d ok, %d failed", t.extentsOK, t.extentsErr)
		}
		for _, f := range a.Focused {
			tl := "n/a"
			if f.Node.TextLen != nil {
				tl = fmt.Sprint(*f.Node.TextLen)
			}
			p("   focused: %s  text_len=%s interfaces=%s", strings.Join(f.Path, " > "), tl, strings.Join(f.Node.Interfaces, ","))
		}
		for _, n := range a.Verdict {
			p("   note: %s", n)
		}
	}
	p("")
	p("Enablement hints:")
	for _, h := range rep.Hints {
		p(" - %s", h)
	}
}

func tri(b *bool) string {
	switch {
	case b == nil:
		return "unknown"
	case *b:
		return "true"
	}
	return "false"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
