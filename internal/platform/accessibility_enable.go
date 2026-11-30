package platform

import "context"

// Enabling and diagnosing the accessibility layer (ADR-0046 section 6,
// ADR-0062). These are optional extensions of Platform, found by type
// assertion, so only the platforms that have a backend carry them.

// AccessibilityOptions configures the backend a platform adds with
// AccessibilityProvider.
type AccessibilityOptions struct {
	// Mode is handsfree.accessibility: "auto", "on" or "off".
	Mode string
	// Sensitive decides whether an element is sensitive from its app, its
	// portable role name and its accessible name (permissions.Guard).
	Sensitive func(app, role, name string) bool
}

// AccessibilityProvider is implemented by a Platform that can return itself
// extended with the Accessibility interface. The daemon calls it when
// handsfree.accessibility is not "off", so with the key off nothing about the
// accessibility bus is touched and the platform does not implement
// Accessibility at all.
//
// The returned Platform must keep every optional extension the original had,
// implement Accessibility, and end the backend (restoring the desktop's
// accessibility switch if it set it) when closed.
type AccessibilityProvider interface {
	WithAccessibility(AccessibilityOptions) Platform
}

// AccessApp is what one application exposes on the accessibility bus. It holds
// roles and counts only: never text, and never an element's name.
type AccessApp struct {
	// App is the application's name as the window or the bus reports it.
	App     string `json:"app"`
	Toolkit string `json:"toolkit,omitempty"`
	// OnBus is false when the app is not on the accessibility bus.
	OnBus bool `json:"on_bus"`
	// Frames is how many top-level windows it exposes.
	Frames int `json:"frames"`
	// Document is true when a page or file document is in its tree.
	Document bool `json:"document"`
	// Chromium is true for Chromium and Electron based apps.
	Chromium bool `json:"chromium"`
	// Active is true for the app of the focused window.
	Active bool `json:"active,omitempty"`
	// NoTree is the reason the app has no usable tree; empty when it has one.
	NoTree string `json:"no_tree,omitempty"`
}

// AccessReport is the result of AccessibilityChecker.
type AccessReport struct {
	// BusUp is true when the accessibility bus could be reached.
	BusUp bool `json:"bus_up"`
	// BusError says why not, in words.
	BusError string `json:"bus_error,omitempty"`
	// SwitchKnown and SwitchOn are the desktop-wide accessibility switch
	// (org.a11y.Status.IsEnabled).
	SwitchKnown bool `json:"switch_known"`
	SwitchOn    bool `json:"switch_on"`
	// Active is the focused window's app, when it could be worked out.
	Active *AccessApp `json:"active,omitempty"`
	// Apps are the applications on the bus.
	Apps []AccessApp `json:"apps"`
}

// AccessibilityChecker is an optional extension of Platform for
// `footman a11y check`. It only reads roles and counts, changes nothing on the
// desktop (it does not turn the switch on) and never returns text or names.
type AccessibilityChecker interface {
	CheckAccessibility(ctx context.Context) (AccessReport, error)
}

// AccessibilityReach is an optional extension of an accessibility-enabled
// Platform: how many applications are reachable on the accessibility bus now
// and whether the desktop-wide switch is on, for `footman status`. It never
// changes the switch.
type AccessibilityReach interface {
	Reach(ctx context.Context) (apps int, switchOn bool, err error)
}
