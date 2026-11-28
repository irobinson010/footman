package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Options are the probe's settings (command-line flags).
type Options struct {
	App         string // case-insensitive substring of the app or process name; "" = all
	ListOnly    bool
	Delay       time.Duration
	Walk        WalkOptions
	IncludeText bool
	Focused     bool // also list the focused elements
}

// ProcDetails is what the probe learns about an application's process. Only
// whitelisted facts are kept: never a full command line or environment.
type ProcDetails struct {
	Comm  string
	Flags []string // accessibility-related switches seen on the command line
	Env   []string // accessibility-related variables set (names and values)
}

// ProcInfo looks a process up by PID.
type ProcInfo func(pid int) ProcDetails

// Deps are the probe's connections, replaceable in tests.
type Deps struct {
	Session Caller
	// Dial opens the accessibility bus at an address.
	Dial  func(addr string) (Caller, func(), error)
	Proc  ProcInfo
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration)
}

// Status is what the session bus says about accessibility.
type Status struct {
	BusAddressFound     bool   `json:"bus_address_found"`
	IsEnabled           *bool  `json:"is_enabled,omitempty"`
	ScreenReaderEnabled *bool  `json:"screen_reader_enabled,omitempty"`
	Error               string `json:"error,omitempty"`
}

// App is one application on the accessibility bus.
type App struct {
	Name           string   `json:"name"`
	BusName        string   `json:"bus_name"`
	PID            int      `json:"pid,omitempty"`
	Process        string   `json:"process,omitempty"`
	Toolkit        string   `json:"toolkit,omitempty"`
	ToolkitVersion string   `json:"toolkit_version,omitempty"`
	AccessibleVer  string   `json:"atspi_version,omitempty"`
	ProcFlags      []string `json:"process_a11y_switches,omitempty"`
	ProcEnv        []string `json:"process_a11y_env,omitempty"`
	Skipped        string   `json:"skipped,omitempty"`
	Nodes          int      `json:"nodes"`
	Truncated      string   `json:"truncated,omitempty"`
	WalkMillis     int64    `json:"walk_ms"`
	Tree           *Node    `json:"tree,omitempty"`
	Focused        []Focus  `json:"focused,omitempty"`
	Errors         []string `json:"errors,omitempty"`
	Verdict        []string `json:"notes,omitempty"`
}

// Focus is a focused element and the roles leading to it.
type Focus struct {
	Path []string `json:"path"`
	Node Node     `json:"node"`
}

// Report is the probe's whole output.
type Report struct {
	Tool      string   `json:"tool"`
	Generated string   `json:"generated"`
	Options   Options  `json:"options"`
	Status    Status   `json:"status"`
	Apps      []App    `json:"apps"`
	Hints     []string `json:"hints"`
	Errors    []string `json:"errors,omitempty"`
}

const toolName = "footman-atspi-probe"

// Run executes the probe. All access goes through the read-only guard.
func Run(ctx context.Context, d Deps, o Options) (*Report, error) {
	rep := &Report{Tool: toolName, Generated: d.Now().UTC().Format(time.RFC3339), Options: o}
	sess := client{newReadOnly(d.Session, false)}

	// Session bus: the status properties and the accessibility bus address.
	var addr string
	body, err := sess.c.Call(ctx, busRef, ifaceBus, "GetAddress")
	switch {
	case err != nil:
		rep.Status.Error = fmt.Sprintf("org.a11y.Bus.GetAddress: %v", err)
	case len(body) == 1:
		addr, _ = body[0].(string)
		rep.Status.BusAddressFound = addr != ""
	}
	if b, err := sess.boolProp(ctx, busRef, ifaceStatus, "IsEnabled"); err == nil {
		rep.Status.IsEnabled = &b
	}
	if b, err := sess.boolProp(ctx, busRef, ifaceStatus, "ScreenReaderEnabled"); err == nil {
		rep.Status.ScreenReaderEnabled = &b
	}
	if !rep.Status.BusAddressFound {
		rep.Hints = hints(rep, nil)
		return rep, nil
	}

	if o.Delay > 0 {
		d.Sleep(ctx, o.Delay)
	}

	bus, closeBus, err := d.Dial(addr)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		rep.Hints = hints(rep, nil)
		return rep, nil
	}
	defer closeBus()
	a11y := client{newReadOnly(bus, o.IncludeText)}

	apps, err := a11y.children(ctx, registryRef)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Sprintf("list applications: %v", err))
	}
	for _, ref := range apps {
		app := describeApp(ctx, a11y, ref, d, o)
		if o.App != "" && !matchApp(app, o.App) {
			continue
		}
		if app.Skipped == "" && !o.ListOnly {
			walkApp(ctx, a11y, ref, &app, d, o)
		}
		rep.Apps = append(rep.Apps, app)
	}
	sort.SliceStable(rep.Apps, func(i, j int) bool { return rep.Apps[i].Name < rep.Apps[j].Name })
	if o.App != "" && len(rep.Apps) == 0 {
		rep.Errors = append(rep.Errors, fmt.Sprintf("no application matching %q", o.App))
	}
	rep.Hints = hints(rep, rep.Apps)
	return rep, nil
}

func callTimeout(ctx context.Context, o Options) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, o.Walk.CallTimeout)
}

func describeApp(ctx context.Context, c client, ref Ref, d Deps, o Options) App {
	app := App{BusName: ref.Bus}
	x, cancel := callTimeout(ctx, o)
	name, err := c.strProp(x, ref, ifaceAccessible, "Name")
	cancel()
	if err != nil {
		app.Errors = append(app.Errors, fmt.Sprintf("Name: %v", err))
	}
	app.Name = name
	x, cancel = callTimeout(ctx, o)
	app.Toolkit, _ = c.strProp(x, ref, ifaceApp, "ToolkitName")
	cancel()
	x, cancel = callTimeout(ctx, o)
	app.ToolkitVersion, _ = c.strProp(x, ref, ifaceApp, "Version")
	cancel()
	x, cancel = callTimeout(ctx, o)
	app.AccessibleVer, _ = c.strProp(x, ref, ifaceApp, "AtspiVersion")
	cancel()

	x, cancel = callTimeout(ctx, o)
	body, err := c.c.Call(x, dbusRef, ifaceDBus, "GetConnectionUnixProcessID", ref.Bus)
	cancel()
	if err == nil && len(body) == 1 {
		if n, ok := toInt(body[0]); ok {
			app.PID = n
		}
	}
	if app.PID > 0 && d.Proc != nil {
		p := d.Proc(app.PID)
		app.Process, app.ProcFlags, app.ProcEnv = p.Comm, p.Flags, p.Env
	}
	if isDeniedApp(app.Name, app.Process) {
		app.Skipped = "sensitive application (deny list): not walked"
	}
	return app
}

func matchApp(a App, want string) bool {
	w := strings.ToLower(want)
	return strings.Contains(strings.ToLower(a.Name), w) || strings.Contains(strings.ToLower(a.Process), w)
}

func walkApp(ctx context.Context, c client, ref Ref, app *App, d Deps, o Options) {
	tree, st := walk(ctx, c, ref, o.Walk, d.Now)
	app.Tree = tree
	app.Nodes = st.Nodes
	app.Truncated = st.Truncated
	app.WalkMillis = st.Elapsed.Milliseconds()
	if o.Focused {
		app.Focused = focused(tree, nil)
	}
	app.Verdict = appNotes(app)
}

// focused lists elements with the focused state (without their children).
func focused(n *Node, path []string) []Focus {
	path = append(append([]string(nil), path...), n.Role)
	var out []Focus
	if hasState(n.States, "focused") {
		c := *n
		c.Children = nil
		out = append(out, Focus{Path: path, Node: c})
	}
	for _, ch := range n.Children {
		out = append(out, focused(ch, path)...)
	}
	return out
}

// isChromium reports whether an application looks Chromium-based (Brave,
// Chrome, Electron).
func isChromium(a *App) bool {
	s := strings.ToLower(a.Toolkit + " " + a.Name + " " + a.Process)
	for _, k := range []string{"chrom", "brave", "electron", "teams", "code"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// roleCounts counts roles in a tree.
func roleCounts(n *Node, into map[string]int) {
	into[n.Role]++
	for _, c := range n.Children {
		roleCounts(c, into)
	}
}

func appNotes(a *App) []string {
	if a.Tree == nil {
		return nil
	}
	roles := map[string]int{}
	roleCounts(a.Tree, roles)
	var notes []string
	docs := 0
	for r, n := range roles {
		if strings.HasPrefix(r, "document") {
			docs += n
		}
	}
	if isChromium(a) {
		switch {
		case docs == 0 && a.Truncated == "":
			notes = append(notes, "Chromium-based app with no document element in the tree: web content is probably NOT exposed (accessibility off). See the enablement hints.")
		case docs == 0:
			notes = append(notes, "Chromium-based app: no document element within the walk bounds; try a larger --depth or --max-nodes before concluding it is off.")
		default:
			notes = append(notes, fmt.Sprintf("Chromium-based app: %d document element(s) present, so web content is exposed.", docs))
		}
	}
	if a.Truncated != "" {
		notes = append(notes, "walk stopped early ("+a.Truncated+"); counts are lower bounds")
	}
	return notes
}
