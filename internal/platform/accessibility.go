package platform

import (
	"context"
	"errors"
	"time"
)

// This file is the contract between the hands-free tools and the operating
// system's accessibility API (ADR-0046 sections 1 and 8): AT-SPI2 on Linux,
// UI Automation on Windows, AXUIElement on macOS. It models elements with
// capabilities, not any one of those APIs, so nothing here is shaped like
// AT-SPI: no bus names, object paths, interface names or role numbers.
//
// Everything read through it is sensitive. Callers must follow the rules of
// ADR-0046 section 9: password elements are never read, what is read is
// untrusted, and the AI sees it only through the gated tools.

// ErrSensitive is returned (wrapped) by every operation on an element marked
// Sensitive: it is not read, searched, edited, focused or acted on
// (ADR-0046 section 9.1).
var ErrSensitive = errors.New("platform: sensitive element")

// ErrRange is returned (wrapped) when a text offset or range lies outside the
// element's text. Backends never clamp silently.
var ErrRange = errors.New("platform: text offset out of range")

// Accessibility is an optional extension of Platform, found by type assertion
// like SystemInfo (ADR-0021, ADR-0046). A platform that lacks it, or a
// desktop with no accessibility service, makes the hands-free tools fall back
// (ADR-0046 section 7).
//
// An ElementRef is valid until the element goes away or the backend drops it.
// Using a stale ref returns an error wrapping ErrNotFound, never a stale
// success. An operation the element does not support (see Capabilities)
// returns an error wrapping ErrUnsupported.
//
// All text offsets are in Unicode code points (Go runes) counted from 0, and
// a TextRange is half open. Backends convert from their own unit: AT-SPI
// counts characters, UI Automation and macOS count UTF-16 units (see
// RuneToUTF16 and UTF16ToRune). Offsets outside the text return ErrRange.
type Accessibility interface {
	// Focused returns the element that has keyboard focus. It returns an
	// error wrapping ErrNotFound when nothing is focused. A focused
	// sensitive element is returned (so dictation can say "that's a
	// password field") with an empty Name; use nothing else on it.
	Focused(ctx context.Context) (Element, error)
	// Actionable returns the actionable elements (buttons, links, menu
	// items, tabs, check boxes, fields) of the active window that are
	// showing and enabled, in reading order. It never returns sensitive
	// elements. It stops at q.Max elements or q.Timeout, whichever comes
	// first, and says so in the result.
	Actionable(ctx context.Context, q ActionableQuery) (ActionableResult, error)
	// Element returns the current data for ref, or an error wrapping
	// ErrNotFound when the element has gone. The numbered overlay uses it to
	// check that an element is still there with the same bounds.
	Element(ctx context.Context, ref ElementRef) (Element, error)
	// Subscribe reports focus and window changes, and nothing else: there is
	// no text, caret or key event, by design (ADR-0046 section 2). The
	// channel is closed when ctx is done.
	Subscribe(ctx context.Context) (<-chan AccessibilityEvent, error)

	// Text operations need CapText; the two that change text need
	// CapEditableText.

	// TextLen returns the length of the element's text in runes.
	TextLen(ctx context.Context, ref ElementRef) (int, error)
	// ReadText returns the text in r.
	ReadText(ctx context.Context, ref ElementRef, r TextRange) (string, error)
	// TextAt returns the unit of text of granularity g that contains offset,
	// and its range. Toolkits differ in how they segment sentences; the
	// pure-Go textedit package does not rely on that and reads whole text.
	TextAt(ctx context.Context, ref ElementRef, offset int, g Granularity) (string, TextRange, error)
	// Caret returns the caret offset.
	Caret(ctx context.Context, ref ElementRef) (int, error)
	// SetCaret moves the caret to offset and clears any selection.
	SetCaret(ctx context.Context, ref ElementRef, offset int) error
	// Selection returns the selected range, and false when nothing is
	// selected.
	Selection(ctx context.Context, ref ElementRef) (TextRange, bool, error)
	// SetSelection selects r and puts the caret at its end. An empty range
	// is the same as SetCaret.
	SetSelection(ctx context.Context, ref ElementRef, r TextRange) error
	// ScrollTextIntoView scrolls so that r is visible.
	ScrollTextIntoView(ctx context.Context, ref ElementRef, r TextRange) error
	// InsertText inserts text at offset (the direct edit path, ADR-0046
	// section 3). Needs CapEditableText.
	InsertText(ctx context.Context, ref ElementRef, offset int, text string) error
	// DeleteText deletes r (the direct edit path). Needs CapEditableText.
	DeleteText(ctx context.Context, ref ElementRef, r TextRange) error

	// Actions lists the names of the element's actions, such as "click" or
	// "press". Needs CapAction.
	Actions(ctx context.Context, ref ElementRef) ([]string, error)
	// Do performs the named action. Needs CapAction.
	Do(ctx context.Context, ref ElementRef, action string) error
	// Focus gives the element keyboard focus. Needs CapComponent.
	Focus(ctx context.Context, ref ElementRef) error
	// ScrollTo scrolls the element into view. Needs CapComponent.
	ScrollTo(ctx context.Context, ref ElementRef) error
}

// UnsavedChanges is an optional extension of Accessibility: whether the
// document or window that has focus holds work that is not saved, when the
// toolkit says so (a modified flag, a title that starts with an asterisk). It
// lets a closing chord such as Alt+F4 be weighed by what it would lose
// (ADR-0046 section 5).
type UnsavedChanges interface {
	// FocusedUnsaved reports whether the focused window has unsaved changes.
	// known is false when the backend cannot tell, which is not the same as
	// false.
	FocusedUnsaved(ctx context.Context) (unsaved, known bool)
}

// PointerClick is an optional extension, separate from Accessibility because
// it needs a pointer device that the user granted separately (ADR-0046
// section 4, owner decision 1). A backend without the grant either does not
// implement it or returns an error wrapping ErrUnsupported.
type PointerClick interface {
	// Click clicks the centre of the element's bounds with a pointer.
	Click(ctx context.Context, ref ElementRef) error
}

// ElementRef identifies an element to a backend. It is opaque: callers
// compare refs for equality and pass them back, and never parse them.
type ElementRef string

// Role is a small portable set of element kinds. A backend maps its own roles
// onto these and uses RoleOther for the rest.
type Role string

// The portable roles.
const (
	RoleOther      Role = "other"
	RoleApp        Role = "app"
	RoleWindow     Role = "window"
	RoleDialog     Role = "dialog"
	RoleDocument   Role = "document" // a page, or an office or editor document
	RoleGroup      Role = "group"    // a panel or container with no meaning of its own
	RoleText       Role = "text"     // static text or a label
	RoleTextField  Role = "textfield"
	RoleTextArea   Role = "textarea" // multi-line editor
	RolePassword   Role = "password"
	RoleTerminal   Role = "terminal"
	RoleButton     Role = "button"
	RoleLink       Role = "link"
	RoleCheckBox   Role = "checkbox"
	RoleRadio      Role = "radio"
	RoleComboBox   Role = "combobox"
	RoleMenu       Role = "menu"
	RoleMenuItem   Role = "menuitem"
	RoleTab        Role = "tab"
	RoleList       Role = "list"
	RoleListItem   Role = "listitem"
	RoleSlider     Role = "slider"
	RoleScrollView Role = "scrollview"
	RoleImage      Role = "image"
)

// IsActionable reports whether the role is one the click-by-name and
// numbered-overlay features consider (ADR-0046 section 4).
func (r Role) IsActionable() bool {
	switch r {
	case RoleButton, RoleLink, RoleCheckBox, RoleRadio, RoleComboBox,
		RoleMenu, RoleMenuItem, RoleTab, RoleListItem, RoleTextField,
		RoleTextArea:
		return true
	}
	return false
}

// State is a set of element states.
type State uint32

// The portable states.
const (
	StateFocused State = 1 << iota
	StateFocusable
	StateEnabled
	StateShowing // on screen and not hidden or scrolled out
	StateEditable
	StateMultiLine
	StateReadOnly
	StateChecked
	StateSelected
	StateExpanded
)

// Has reports whether every state in s2 is set.
func (s State) Has(s2 State) bool { return s&s2 == s2 }

// Capability is a set of what an element can do, mapped from the backend's
// own interfaces or patterns.
type Capability uint16

// The portable capabilities.
const (
	// CapText: read text, caret and selection.
	CapText Capability = 1 << iota
	// CapEditableText: insert and delete text directly.
	CapEditableText
	// CapAction: has named actions (click, press, activate).
	CapAction
	// CapComponent: has geometry; can be focused and scrolled to.
	CapComponent
	// CapValue: has a numeric value (a slider, a spin box).
	CapValue
	// CapSelection: chooses among children (a list or combo box).
	CapSelection
)

// Has reports whether every capability in c2 is set.
func (c Capability) Has(c2 Capability) bool { return c&c2 == c2 }

// Rect is a rectangle in pixels. Zero width or height means unknown.
type Rect struct {
	X, Y, W, H int
}

// Empty reports whether the rectangle has no area, which is how an unknown
// geometry is reported.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Element is what a backend reports about one element. It never holds text
// content, only a name.
type Element struct {
	// Ref identifies the element in later calls.
	Ref ElementRef
	// App is the application identifier, in the same format as Window.App.
	App string
	// Window is the ID of the top-level window that holds it, in the same
	// format as Window.ID, or "" if unknown.
	Window string
	// Role is the portable role.
	Role Role
	// Name is the accessible name ("Send", "Search"). It is screen text: it
	// is empty for a sensitive element, and is gated by the `screen`
	// context item before the AI sees it.
	Name string
	// States are the element's states.
	States State
	// Caps are what the element can do.
	Caps Capability
	// Bounds is the element's rectangle in window coordinates. Under
	// Wayland an app does not know where its window is on screen, so this
	// is the only geometry that is reliable (ADR-0046 section 2).
	Bounds Rect
	// WindowBounds is the window's rectangle in screen coordinates when the
	// platform knows it (from the compositor), else empty.
	WindowBounds Rect
	// Sensitive is set for password elements, elements whose name looks
	// like a secret, and elements of an app on the deny list (ADR-0046
	// section 9.1). Every operation on it returns ErrSensitive.
	Sensitive bool
}

// ActionableQuery bounds Actionable.
type ActionableQuery struct {
	// Max is the most elements to return; 0 means 99.
	Max int
	// Timeout is the most time to spend walking; 0 means 300 ms.
	Timeout time.Duration
}

// Default bounds for ActionableQuery.
const (
	DefaultActionableMax     = 99
	DefaultActionableTimeout = 300 * time.Millisecond
)

// ActionableResult is what Actionable found.
type ActionableResult struct {
	Elements []Element
	// Truncated is set when the walk stopped at the size or time bound, so
	// there may be more elements.
	Truncated bool
}

// TextRange is a half-open range [Start, End) of rune offsets.
type TextRange struct {
	Start, End int
}

// Len is the number of runes in the range.
func (r TextRange) Len() int { return r.End - r.Start }

// Empty reports whether the range holds no text.
func (r TextRange) Empty() bool { return r.End <= r.Start }

// Granularity is a unit of text for TextAt.
type Granularity int

// Text granularities.
const (
	GranChar Granularity = iota
	GranWord
	GranSentence
	GranLine
	GranParagraph
)

// AccessibilityEventKind says what changed.
type AccessibilityEventKind int

// The events: focus and window changes only.
const (
	// EventFocus: keyboard focus moved to Event.Element.
	EventFocus AccessibilityEventKind = iota + 1
	// EventWindow: the active window changed to Event.Window.
	EventWindow
)

// AccessibilityEvent is a focus or window change. It carries no text.
type AccessibilityEvent struct {
	Kind AccessibilityEventKind
	// Element is the newly focused element (EventFocus).
	Element Element
	// Window is the ID of the newly active window (EventWindow).
	Window string
	// App is the application of the window or element.
	App string
	// At is when it happened.
	At time.Time
}
