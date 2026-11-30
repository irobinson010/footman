//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// Atspi is the Linux implementation of platform.Accessibility over AT-SPI2
// (ADR-0046 section 2, ADR-0061). It speaks to the accessibility bus through
// the small a11yConn seam, so all of its rules are tested against a fake.
//
// It connects lazily on first use, so idle memory is unchanged, and
// reconnects if the bus restarts. It subscribes to focus and window
// activation signals only, never to text, caret or key signals. Offsets are
// converted to runes (atspi_units.go). Nothing AT-SPI-shaped leaves it: the
// rest of Footman sees platform.Element and rune ranges.
//
// It is wired in by (*Platform).WithAccessibility when handsfree.accessibility
// is not "off" (ADR-0062); or build one with (*Platform).NewAccessibility and
// close it when done.
type Atspi struct {
	tr  a11yTransport
	opt AtspiOptions

	mu    sync.Mutex // guards conn, weSet, closed
	conn  a11yConn
	weSet bool

	units unitCache

	appMu sync.Mutex
	apps  map[string]appInfo

	ev eventState
}

var _ platform.Accessibility = (*Atspi)(nil)

// AccessibilityMode is handsfree.accessibility (ADR-0046 section 2).
type AccessibilityMode string

// The modes. Off never touches org.a11y.Status. Auto and On both set
// IsEnabled when the backend first connects, if it was off, and clear it on
// Close only if the backend set it; On differs only in that the wiring may
// connect at start-up instead of at the first command.
const (
	AccessibilityAuto AccessibilityMode = "auto"
	AccessibilityOn   AccessibilityMode = "on"
	AccessibilityOff  AccessibilityMode = "off"
)

// AtspiOptions configures the backend.
type AtspiOptions struct {
	// Mode is handsfree.accessibility; empty means auto.
	Mode AccessibilityMode
	// Sensitive decides whether an element is sensitive from its app, its
	// portable role name and its accessible name. Wire it to
	// permissions.Guard.SensitiveElement. Nil means only password roles.
	// The backend also marks every password-role element sensitive itself.
	Sensitive func(app, role, name string) bool
	// ActiveWindow reports the active window (platform.Windows.Active). It
	// is used to find the application to search when no focus event has
	// been seen, and to fill window IDs in events.
	ActiveWindow func(ctx context.Context) (platform.Window, error)
	// PollEvery is how often the focus fallback checks that the remembered
	// focused element is still focused while someone is subscribed; 0 means
	// 1 s, negative disables polling.
	PollEvery time.Duration
	// Settle is how long after a window activation to wait for a focus
	// event before searching; 0 means 150 ms.
	Settle time.Duration
	// ReconnectEvery is the first wait before reconnecting after the bus
	// goes away (doubling up to 30 s); 0 means 500 ms.
	ReconnectEvery time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// NewAccessibility returns the AT-SPI backend for this platform. Nothing
// connects until the first operation. Close it to restore org.a11y.Status.
func (p *Platform) NewAccessibility(opts AtspiOptions) *Atspi {
	if opts.ActiveWindow == nil && p.windows != nil {
		opts.ActiveWindow = p.windows.Active
	}
	return newAtspi(dbusTransport{bus: p.bus}, opts)
}

func newAtspi(tr a11yTransport, opts AtspiOptions) *Atspi {
	if opts.Mode == "" {
		opts.Mode = AccessibilityAuto
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PollEvery == 0 {
		opts.PollEvery = time.Second
	}
	if opts.Settle == 0 {
		opts.Settle = 150 * time.Millisecond
	}
	if opts.ReconnectEvery == 0 {
		opts.ReconnectEvery = 500 * time.Millisecond
	}
	return &Atspi{tr: tr, opt: opts, apps: map[string]appInfo{}, ev: eventState{subs: map[*a11ySub]struct{}{}}}
}

// ---- errors ----

// ErrNoAccessibilityTree is wrapped by NoTreeError. The application is
// running but exposes no accessibility tree (or is not on the accessibility
// bus at all), for example Chromium without --force-renderer-accessibility.
var ErrNoAccessibilityTree = errors.New("linux atspi: application exposes no accessibility tree")

// NoTreeError says which application has no tree and how to fix it. It wraps
// both ErrNoAccessibilityTree and platform.ErrUnsupported, so callers fall
// back as for any unsupported operation and diagnostics (#128) can show Hint.
type NoTreeError struct {
	App      string // application name as the window reports it, or AT-SPI's
	Toolkit  string
	Reason   string
	Chromium bool // a Chromium or Electron based app
}

func (e *NoTreeError) Error() string {
	return fmt.Sprintf("linux atspi: %s exposes no accessibility tree (%s)", e.appName(), e.Reason)
}

func (e *NoTreeError) appName() string {
	if e.App == "" {
		return "the active application"
	}
	return e.App
}

// Unwrap returns the two sentinels.
func (e *NoTreeError) Unwrap() []error {
	return []error{ErrNoAccessibilityTree, platform.ErrUnsupported}
}

// Hint is one sentence for the user on how to enable the tree.
func (e *NoTreeError) Hint() string {
	if e.Chromium {
		return "Start the app with --force-renderer-accessibility, or turn on accessibility in its chrome://accessibility (brave://accessibility) page."
	}
	return "Turn on accessibility support (handsfree.accessibility) and restart the app; some toolkits only build the tree for apps started afterwards."
}

// ---- connection ----

// connect returns the live connection, dialling the accessibility bus on the
// first use and again after it was lost. It sets org.a11y.Status.IsEnabled
// on the first connect unless the mode is off.
func (a *Atspi) connect(ctx context.Context) (a11yConn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn != nil && a.conn.Alive() {
		return a.conn, nil
	}
	if a.conn != nil {
		_ = a.conn.Close()
		a.conn = nil
		a.units = unitCache{}
		a.dropApps()
	}
	if a.opt.Mode != AccessibilityOff && !a.weSet {
		if on, err := a.tr.Enabled(ctx); err == nil && !on {
			if err := a.tr.SetEnabled(ctx, true); err == nil {
				a.weSet = true
			}
		}
	}
	c, err := a.tr.Dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("linux atspi: no accessibility bus: %w (%w)", err, platform.ErrUnsupported)
	}
	a.conn = c
	return c, nil
}

func (a *Atspi) dropApps() {
	a.appMu.Lock()
	a.apps = map[string]appInfo{}
	a.appMu.Unlock()
}

// Close stops event tracking, closes the connection and, if the backend
// turned accessibility on, turns it off again.
func (a *Atspi) Close() error {
	a.stopEvents()
	a.mu.Lock()
	defer a.mu.Unlock()
	var errs []error
	if a.conn != nil {
		errs = append(errs, a.conn.Close())
		a.conn = nil
	}
	if a.weSet {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		errs = append(errs, a.tr.SetEnabled(ctx, false))
		a.weSet = false
	}
	return errors.Join(errs...)
}

// call invokes a method. A vanished object or application becomes an error
// wrapping platform.ErrNotFound, and forgets what was cached about it.
func (a *Atspi) call(ctx context.Context, ref a11yRef, iface, method string, args ...any) ([]any, error) {
	c, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	body, err := c.Call(ctx, ref, iface, method, args...)
	return body, a.wrapErr(ref, method, err)
}

func (a *Atspi) prop(ctx context.Context, ref a11yRef, iface, name string) (any, error) {
	c, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	v, err := c.Prop(ctx, ref, iface, name)
	return v, a.wrapErr(ref, name, err)
}

func (a *Atspi) wrapErr(ref a11yRef, what string, err error) error {
	switch {
	case err == nil:
		return nil
	case isGone(err):
		a.units.forget(ref.Bus)
		a.appMu.Lock()
		delete(a.apps, ref.Bus)
		a.appMu.Unlock()
		return fmt.Errorf("linux atspi: %s gone: %w", ref, platform.ErrNotFound)
	}
	return fmt.Errorf("linux atspi: %s: %w", what, err)
}

// typed call helpers

func (a *Atspi) callInt(ctx context.Context, ref a11yRef, iface, method string, args ...any) (int, error) {
	body, err := a.call(ctx, ref, iface, method, args...)
	if err != nil {
		return 0, err
	}
	v, err := one(body, method)
	if err != nil {
		return 0, err
	}
	return decodeInt(v, method)
}

func (a *Atspi) callBool(ctx context.Context, ref a11yRef, iface, method string, args ...any) (bool, error) {
	body, err := a.call(ctx, ref, iface, method, args...)
	if err != nil {
		return false, err
	}
	v, err := one(body, method)
	if err != nil {
		return false, err
	}
	return decodeBool(v, method)
}

func (a *Atspi) callString(ctx context.Context, ref a11yRef, iface, method string, args ...any) (string, error) {
	body, err := a.call(ctx, ref, iface, method, args...)
	if err != nil {
		return "", err
	}
	v, err := one(body, method)
	if err != nil {
		return "", err
	}
	return decodeString(v, method)
}

func (a *Atspi) propInt(ctx context.Context, ref a11yRef, iface, name string) (int, error) {
	v, err := a.prop(ctx, ref, iface, name)
	if err != nil {
		return 0, err
	}
	return decodeInt(v, name)
}

func (a *Atspi) propString(ctx context.Context, ref a11yRef, iface, name string) (string, error) {
	v, err := a.prop(ctx, ref, iface, name)
	if err != nil {
		return "", err
	}
	return decodeString(v, name)
}

func (a *Atspi) states(ctx context.Context, ref a11yRef) (a11yStates, error) {
	body, err := a.call(ctx, ref, ifaceAccessible, "GetState")
	if err != nil {
		return nil, err
	}
	v, err := one(body, "GetState")
	if err != nil {
		return nil, err
	}
	return decodeStateSet(v)
}

func (a *Atspi) role(ctx context.Context, ref a11yRef) (uint32, error) {
	n, err := a.callInt(ctx, ref, ifaceAccessible, "GetRole")
	return uint32(n), err
}

func (a *Atspi) children(ctx context.Context, ref a11yRef) ([]a11yRef, error) {
	body, err := a.call(ctx, ref, ifaceAccessible, "GetChildren")
	if err != nil {
		return nil, err
	}
	v, err := one(body, "GetChildren")
	if err != nil {
		return nil, err
	}
	return decodeRefs(v)
}

// ---- elements ----

// appInfo is what is cached per application (bus name).
type appInfo struct {
	root    a11yRef
	name    string // AT-SPI application name, lower case
	toolkit string
	pid     int
}

func (a *Atspi) app(ctx context.Context, bus string) appInfo {
	a.appMu.Lock()
	info, ok := a.apps[bus]
	a.appMu.Unlock()
	if ok {
		return info
	}
	info = appInfo{root: a11yRef{Bus: bus, Path: "/org/a11y/atspi/accessible/root"}}
	if n, err := a.propString(ctx, info.root, ifaceAccessible, "Name"); err == nil {
		info.name = strings.ToLower(n)
	}
	if t, err := a.propString(ctx, info.root, ifaceApplic, "ToolkitName"); err == nil {
		info.toolkit = t
	}
	if body, err := a.call(ctx, a11yDaemon, ifaceDBusDaemon, "GetConnectionUnixProcessID", bus); err == nil && len(body) == 1 {
		if pid, ok := toInt(body[0]); ok {
			info.pid = pid
		}
	}
	a.appMu.Lock()
	a.apps[bus] = info
	a.appMu.Unlock()
	return info
}

func (a *Atspi) isSensitive(app string, role platform.Role, name string) bool {
	if role == platform.RolePassword {
		return true
	}
	return a.opt.Sensitive != nil && a.opt.Sensitive(app, string(role), name)
}

// describe reads one element. A defunct element is gone. A sensitive element
// is returned with the Sensitive flag and an empty name (its name is not
// even read when the role is password).
func (a *Atspi) describe(ctx context.Context, ref a11yRef) (platform.Element, error) {
	st, err := a.states(ctx, ref)
	if err != nil {
		return platform.Element{}, err
	}
	role, err := a.role(ctx, ref)
	if err != nil {
		return platform.Element{}, err
	}
	return a.describeWith(ctx, ref, st, role)
}

func (a *Atspi) describeWith(ctx context.Context, ref a11yRef, st a11yStates, role uint32) (platform.Element, error) {
	if st.has(stDefunct) {
		a.units.forget(ref.Bus)
		return platform.Element{}, fmt.Errorf("linux atspi: %s is defunct: %w", ref, platform.ErrNotFound)
	}
	info := a.app(ctx, ref.Bus)
	el := platform.Element{
		Ref:    elementRef(ref),
		App:    info.name,
		Role:   mapRole(role, st),
		States: st.portable(),
	}
	if el.Role != platform.RolePassword {
		if n, err := a.propString(ctx, ref, ifaceAccessible, "Name"); err == nil {
			el.Name = n
		} else if errors.Is(err, platform.ErrNotFound) {
			return platform.Element{}, err
		}
	}
	if body, err := a.call(ctx, ref, ifaceAccessible, "GetInterfaces"); err == nil && len(body) == 1 {
		if l, err := decodeStrings(body[0], "GetInterfaces"); err == nil {
			el.Caps = capsFromInterfaces(l)
		}
	}
	// Terminals are read at best, never edited (ADR-0046 section 6).
	if el.Role == platform.RoleTerminal {
		el.Caps &^= platform.CapEditableText
	}
	if el.Caps.Has(platform.CapComponent) {
		if body, err := a.call(ctx, ref, ifaceComponent, "GetExtents", uint32(1)); err == nil && len(body) == 1 {
			if r, err := decodeRect(body[0]); err == nil {
				el.Bounds = platform.Rect{X: r[0], Y: r[1], W: r[2], H: r[3]}
			}
		}
	}
	if a.isSensitive(info.name, el.Role, el.Name) {
		el.Sensitive = true
		el.Name = ""
	}
	return el, nil
}

// elementRef encodes a ref as bus + path; a bus name has no slash, so the
// first slash splits it again.
func elementRef(r a11yRef) platform.ElementRef { return platform.ElementRef(r.Bus + r.Path) }

func parseElementRef(e platform.ElementRef) (a11yRef, error) {
	s := string(e)
	i := strings.IndexByte(s, '/')
	if i <= 0 {
		return a11yRef{}, fmt.Errorf("linux atspi: bad element ref %q: %w", s, platform.ErrNotFound)
	}
	return a11yRef{Bus: s[:i], Path: s[i:]}, nil
}

// prepare resolves ref and checks the rules every operation shares: the
// element is there, not sensitive, and has the capability.
func (a *Atspi) prepare(ctx context.Context, e platform.ElementRef, need platform.Capability) (a11yRef, platform.Element, error) {
	ref, err := parseElementRef(e)
	if err != nil {
		return ref, platform.Element{}, err
	}
	el, err := a.describe(ctx, ref)
	if err != nil {
		return ref, el, err
	}
	if el.Sensitive {
		return ref, el, fmt.Errorf("linux atspi: %w", platform.ErrSensitive)
	}
	if !el.Caps.Has(need) {
		return ref, el, fmt.Errorf("linux atspi: element lacks the needed interface: %w", platform.ErrUnsupported)
	}
	return ref, el, nil
}

// Element implements platform.Accessibility.
func (a *Atspi) Element(ctx context.Context, e platform.ElementRef) (platform.Element, error) {
	ref, err := parseElementRef(e)
	if err != nil {
		return platform.Element{}, err
	}
	return a.describe(ctx, ref)
}

// ---- text ----

// detectMax is the longest text read just to settle an application's offset
// unit; longer texts use the toolkit hint.
const detectMax = 1 << 16

// view reads what is needed to convert offsets for one element.
func (a *Atspi) view(ctx context.Context, ref a11yRef) (textView, error) {
	n, err := a.propInt(ctx, ref, ifaceText, "CharacterCount")
	if err != nil {
		return textView{}, err
	}
	u := a.units.get(ref.Bus)
	if u == unitRunes || n == 0 {
		return textView{identity: true, n: n}, nil
	}
	if u == unitUnknown && n > detectMax {
		if unitHint(a.app(ctx, ref.Bus).toolkit) != unitUTF16 {
			return textView{identity: true, n: n}, nil
		}
	}
	text, err := a.callString(ctx, ref, ifaceText, "GetText", int32(0), int32(n))
	if err != nil {
		return textView{}, err
	}
	if u == unitUnknown {
		if d := detectUnit(n, text); d != unitUnknown {
			a.units.set(ref.Bus, d)
			u = d
		} else {
			u = unitHint(a.app(ctx, ref.Bus).toolkit)
		}
	}
	if u == unitRunes || u == unitUnknown {
		return textView{identity: true, n: n}, nil
	}
	return textView{n: n, text: text}, nil
}

// textOp is prepare plus view, for the operations that take offsets.
func (a *Atspi) textOp(ctx context.Context, e platform.ElementRef, need platform.Capability) (a11yRef, textView, error) {
	ref, _, err := a.prepare(ctx, e, need)
	if err != nil {
		return ref, textView{}, err
	}
	v, err := a.view(ctx, ref)
	return ref, v, err
}

func rangeErr(off, n int) error {
	return fmt.Errorf("offset %d of %d: %w", off, n, platform.ErrRange)
}

// TextLen implements platform.Accessibility.
func (a *Atspi) TextLen(ctx context.Context, e platform.ElementRef) (int, error) {
	_, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return 0, err
	}
	return v.runes(), nil
}

// ReadText implements platform.Accessibility.
func (a *Atspi) ReadText(ctx context.Context, e platform.ElementRef, r platform.TextRange) (string, error) {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return "", err
	}
	s, end, err := v.rangeToApp(r)
	if err != nil {
		return "", err
	}
	if s == end {
		return "", nil
	}
	return a.callString(ctx, ref, ifaceText, "GetText", int32(s), int32(end))
}

// TextAt implements platform.Accessibility.
func (a *Atspi) TextAt(ctx context.Context, e platform.ElementRef, offset int, g platform.Granularity) (string, platform.TextRange, error) {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return "", platform.TextRange{}, err
	}
	ao, ok := v.toApp(offset)
	if !ok {
		return "", platform.TextRange{}, rangeErr(offset, v.runes())
	}
	body, err := a.call(ctx, ref, ifaceText, "GetStringAtOffset", int32(ao), uint32(g))
	if err != nil {
		return "", platform.TextRange{}, err
	}
	if len(body) != 3 {
		return "", platform.TextRange{}, fmt.Errorf("GetStringAtOffset: %d values in reply", len(body))
	}
	s, err := decodeString(body[0], "GetStringAtOffset")
	if err != nil {
		return "", platform.TextRange{}, err
	}
	as, err1 := decodeInt(body[1], "GetStringAtOffset")
	ae, err2 := decodeInt(body[2], "GetStringAtOffset")
	if err := errors.Join(err1, err2); err != nil {
		return "", platform.TextRange{}, err
	}
	rs, ok1 := v.fromApp(as)
	re, ok2 := v.fromApp(ae)
	if !ok1 || !ok2 {
		return "", platform.TextRange{}, fmt.Errorf("GetStringAtOffset returned %d-%d outside the text: %w", as, ae, platform.ErrRange)
	}
	return s, platform.TextRange{Start: rs, End: re}, nil
}

// Caret implements platform.Accessibility.
func (a *Atspi) Caret(ctx context.Context, e platform.ElementRef) (int, error) {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return 0, err
	}
	c, err := a.propInt(ctx, ref, ifaceText, "CaretOffset")
	if err != nil {
		return 0, err
	}
	if c < 0 {
		return 0, fmt.Errorf("linux atspi: element has no caret: %w", platform.ErrNotFound)
	}
	r, ok := v.fromApp(c)
	if !ok {
		return 0, rangeErr(c, v.runes())
	}
	return r, nil
}

// clearSelections removes every selection.
func (a *Atspi) clearSelections(ctx context.Context, ref a11yRef) error {
	n, err := a.callInt(ctx, ref, ifaceText, "GetNSelections")
	if err != nil {
		return err
	}
	for i := n - 1; i >= 0; i-- {
		if _, err := a.callBool(ctx, ref, ifaceText, "RemoveSelection", int32(i)); err != nil {
			return err
		}
	}
	return nil
}

// SetCaret implements platform.Accessibility.
func (a *Atspi) SetCaret(ctx context.Context, e platform.ElementRef, offset int) error {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return err
	}
	ao, ok := v.toApp(offset)
	if !ok {
		return rangeErr(offset, v.runes())
	}
	if err := a.clearSelections(ctx, ref); err != nil {
		return err
	}
	return a.callTrue(ctx, ref, ifaceText, "SetCaretOffset", int32(ao))
}

// callTrue calls a method that returns a bool and turns false (the
// application refused) into an error.
func (a *Atspi) callTrue(ctx context.Context, ref a11yRef, iface, method string, args ...any) error {
	ok, err := a.callBool(ctx, ref, iface, method, args...)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("linux atspi: %s refused by the application", method)
	}
	return nil
}

// Selection implements platform.Accessibility.
func (a *Atspi) Selection(ctx context.Context, e platform.ElementRef) (platform.TextRange, bool, error) {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return platform.TextRange{}, false, err
	}
	n, err := a.callInt(ctx, ref, ifaceText, "GetNSelections")
	if err != nil || n == 0 {
		return platform.TextRange{}, false, err
	}
	body, err := a.call(ctx, ref, ifaceText, "GetSelection", int32(0))
	if err != nil {
		return platform.TextRange{}, false, err
	}
	if len(body) != 2 {
		return platform.TextRange{}, false, fmt.Errorf("GetSelection: %d values in reply", len(body))
	}
	s, err1 := decodeInt(body[0], "GetSelection")
	en, err2 := decodeInt(body[1], "GetSelection")
	if err := errors.Join(err1, err2); err != nil {
		return platform.TextRange{}, false, err
	}
	if s > en { // some toolkits report a backwards selection
		s, en = en, s
	}
	rs, ok1 := v.fromApp(s)
	re, ok2 := v.fromApp(en)
	if !ok1 || !ok2 {
		return platform.TextRange{}, false, fmt.Errorf("GetSelection returned %d-%d outside the text: %w", s, en, platform.ErrRange)
	}
	if rs == re {
		return platform.TextRange{}, false, nil
	}
	return platform.TextRange{Start: rs, End: re}, true, nil
}

// SetSelection implements platform.Accessibility. The caret ends up at the
// end of the selection in GTK, Qt and Chromium, which move it with the
// selection; that is checked on the live desktop.
func (a *Atspi) SetSelection(ctx context.Context, e platform.ElementRef, r platform.TextRange) error {
	if r.Start == r.End {
		return a.SetCaret(ctx, e, r.Start)
	}
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return err
	}
	s, en, err := v.rangeToApp(r)
	if err != nil {
		return err
	}
	if s == en {
		return a.SetCaret(ctx, e, r.Start)
	}
	n, err := a.callInt(ctx, ref, ifaceText, "GetNSelections")
	if err != nil {
		return err
	}
	if n > 0 {
		return a.callTrue(ctx, ref, ifaceText, "SetSelection", int32(0), int32(s), int32(en))
	}
	return a.callTrue(ctx, ref, ifaceText, "AddSelection", int32(s), int32(en))
}

// scrollAnywhere is ATSPI_SCROLL_ANYWHERE.
const scrollAnywhere = 6

// ScrollTextIntoView implements platform.Accessibility.
func (a *Atspi) ScrollTextIntoView(ctx context.Context, e platform.ElementRef, r platform.TextRange) error {
	ref, v, err := a.textOp(ctx, e, platform.CapText)
	if err != nil {
		return err
	}
	s, en, err := v.rangeToApp(r)
	if err != nil {
		return err
	}
	return a.callTrue(ctx, ref, ifaceText, "ScrollSubstringTo", int32(s), int32(en), uint32(scrollAnywhere))
}

// editOp is textOp for the editing operations: the element must be editable
// text, and read-only elements are unsupported.
func (a *Atspi) editOp(ctx context.Context, e platform.ElementRef) (a11yRef, textView, error) {
	ref, el, err := a.prepare(ctx, e, platform.CapText|platform.CapEditableText)
	if err != nil {
		return ref, textView{}, err
	}
	if !el.States.Has(platform.StateEditable) || el.States.Has(platform.StateReadOnly) {
		return ref, textView{}, fmt.Errorf("linux atspi: element is not editable: %w", platform.ErrUnsupported)
	}
	v, err := a.view(ctx, ref)
	return ref, v, err
}

// InsertText implements platform.Accessibility.
func (a *Atspi) InsertText(ctx context.Context, e platform.ElementRef, offset int, text string) error {
	ref, v, err := a.editOp(ctx, e)
	if err != nil {
		return err
	}
	ao, ok := v.toApp(offset)
	if !ok {
		return rangeErr(offset, v.runes())
	}
	return a.callTrue(ctx, ref, ifaceEditable, "InsertText", int32(ao), text, int32(v.appLen(text)))
}

// DeleteText implements platform.Accessibility.
func (a *Atspi) DeleteText(ctx context.Context, e platform.ElementRef, r platform.TextRange) error {
	ref, v, err := a.editOp(ctx, e)
	if err != nil {
		return err
	}
	s, en, err := v.rangeToApp(r)
	if err != nil {
		return err
	}
	if s == en {
		return nil
	}
	return a.callTrue(ctx, ref, ifaceEditable, "DeleteText", int32(s), int32(en))
}

// ---- actions and component ----

// actionNames lists the element's action names.
func (a *Atspi) actionNames(ctx context.Context, ref a11yRef) ([]string, error) {
	n, err := a.propInt(ctx, ref, ifaceAction, "NActions")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		s, err := a.callString(ctx, ref, ifaceAction, "GetName", int32(i))
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Actions implements platform.Accessibility.
func (a *Atspi) Actions(ctx context.Context, e platform.ElementRef) ([]string, error) {
	ref, _, err := a.prepare(ctx, e, platform.CapAction)
	if err != nil {
		return nil, err
	}
	names, err := a.actionNames(ctx, ref)
	if err != nil {
		return nil, err
	}
	for i := range names {
		names[i] = strings.ToLower(names[i])
	}
	return names, nil
}

// pressNames are action names that mean "press this": toolkits differ (GTK
// "click", Qt "Press", Chromium "click" or "press", some "activate").
var pressNames = map[string]bool{"click": true, "press": true, "activate": true, "invoke": true, "push": true}

// Do implements platform.Accessibility. A press-like name matches any
// press-like action.
func (a *Atspi) Do(ctx context.Context, e platform.ElementRef, action string) error {
	ref, _, err := a.prepare(ctx, e, platform.CapAction)
	if err != nil {
		return err
	}
	names, err := a.actionNames(ctx, ref)
	if err != nil {
		return err
	}
	want := strings.ToLower(action)
	idx := -1
	for i, n := range names {
		if strings.ToLower(n) == want {
			idx = i
			break
		}
	}
	if idx < 0 && pressNames[want] {
		for i, n := range names {
			if pressNames[strings.ToLower(n)] {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return fmt.Errorf("linux atspi: no action %q (has %v): %w", action, names, platform.ErrUnsupported)
	}
	return a.callTrue(ctx, ref, ifaceAction, "DoAction", int32(idx))
}

// Focus implements platform.Accessibility.
func (a *Atspi) Focus(ctx context.Context, e platform.ElementRef) error {
	ref, _, err := a.prepare(ctx, e, platform.CapComponent)
	if err != nil {
		return err
	}
	return a.callTrue(ctx, ref, ifaceComponent, "GrabFocus")
}

// ScrollTo implements platform.Accessibility.
func (a *Atspi) ScrollTo(ctx context.Context, e platform.ElementRef) error {
	ref, _, err := a.prepare(ctx, e, platform.CapComponent)
	if err != nil {
		return err
	}
	return a.callTrue(ctx, ref, ifaceComponent, "ScrollTo", uint32(scrollAnywhere))
}
