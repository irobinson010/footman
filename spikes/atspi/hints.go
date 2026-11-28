package main

import (
	"fmt"
	"strings"
)

// enableCmd is what the owner can run (the probe never does) to switch
// accessibility on for the session, the way Orca does.
const (
	enableCmd  = "busctl --user set-property org.a11y.Bus /org/a11y/bus org.a11y.Status IsEnabled b true"
	enableCmd2 = "busctl --user set-property org.a11y.Bus /org/a11y/bus org.a11y.Status ScreenReaderEnabled b true"
	revertCmd  = "busctl --user set-property org.a11y.Bus /org/a11y/bus org.a11y.Status IsEnabled b false"
)

// hints returns the enablement hints for this run: what the bus status says,
// then what Chromium and Electron apps need. The probe itself changes nothing.
func hints(rep *Report, apps []App) []string {
	var h []string
	st := rep.Status
	switch {
	case !st.BusAddressFound:
		h = append(h,
			"The session bus has no org.a11y.Bus (or it returned no address): the AT-SPI bus launcher is not running. On KDE/Debian-family systems install and start at-spi2-core (at-spi-bus-launcher); nothing can be probed until it is.")
		if st.Error != "" {
			h = append(h, "Detail: "+st.Error)
		}
	case st.IsEnabled == nil:
		h = append(h, "org.a11y.Status.IsEnabled could not be read.")
	case !*st.IsEnabled:
		h = append(h, fmt.Sprintf(
			"org.a11y.Status IsEnabled is FALSE: no assistive technology has asked for accessibility, so GTK/Qt apps may not have built their trees yet. The probe does not change it. To compare with accessibility on (ADR-0046 section 2), run this yourself, then restart the app you are testing and probe again: `%s` (undo with `%s`).", enableCmd, revertCmd))
	default:
		h = append(h, "org.a11y.Status IsEnabled is TRUE.")
	}
	if st.BusAddressFound {
		switch {
		case st.ScreenReaderEnabled == nil:
			h = append(h, "org.a11y.Status.ScreenReaderEnabled could not be read.")
		case !*st.ScreenReaderEnabled:
			h = append(h, fmt.Sprintf(
				"org.a11y.Status ScreenReaderEnabled is FALSE. Chromium-based apps and some others key off this property (or off an AT client asking for attributes), not IsEnabled alone. To test it: `%s`. Whether it is needed in addition to IsEnabled is one of the things this spike measures.", enableCmd2))
		default:
			h = append(h, "org.a11y.Status ScreenReaderEnabled is TRUE (a screen reader such as Orca is running or the property was set).")
		}
	}
	for i := range apps {
		a := &apps[i]
		if isChromium(a) && a.Tree != nil {
			if hasForceFlag(a) {
				h = append(h, fmt.Sprintf("%s: --force-renderer-accessibility is on its command line.", a.Name))
			} else {
				h = append(h, fmt.Sprintf("%s: Chromium-based and --force-renderer-accessibility is NOT on its command line; see the Brave and Electron notes.", a.Name))
			}
		}
	}
	return append(h, ChromiumNotes...)
}

func hasForceFlag(a *App) bool {
	for _, f := range a.ProcFlags {
		if strings.HasPrefix(f, "--force-renderer-accessibility") {
			return true
		}
	}
	return false
}

// ChromiumNotes is what Brave, Chromium and Electron need, as best known on
// 2026-11-28. These are from Chromium's documentation and general experience;
// the probe exists to confirm them on the real desktop.
var ChromiumNotes = []string{
	"Brave, Chrome and other Chromium browsers: accessibility is off by default and is enabled on demand (Chromium accessibility docs). Chromium builds the web page tree only when it sees an assistive technology or is told to. The reliable switch is the command-line flag --force-renderer-accessibility (optional value basic, form-controls or complete; complete is the default); --disable-renderer-accessibility forces it off.",
	"Brave, to try it once: close every Brave window (Brave is single-instance, a running Brave ignores flags passed to a second launch) and start it with `brave-browser --force-renderer-accessibility` (Flatpak: `flatpak run com.brave.Browser --force-renderer-accessibility`). Confirm at brave://version: the Command Line line must contain the flag.",
	"Brave, no restart: open brave://accessibility and switch on 'Native accessibility API support' (and 'Web accessibility' for the page tree). This applies to the running browser; it is not documented as persistent across restarts, so treat it as a quick test. Then probe again.",
	"Brave, to make it permanent: copy the launcher to ~/.local/share/applications/brave-browser.desktop and add the flag to every Exec= line. This works for every package. Some packages also read a flags file (Arch brave-bin reads ~/.config/brave-flags.conf; Flathub packages read a file under ~/.var/app/com.brave.Browser/config); the official Brave .deb and .rpm launchers are not documented to read one, so do not rely on a flags file there.",
	"Teams web in Brave needs nothing beyond Brave's own switch: it is a page inside Brave, so Brave's tree must contain a 'document web' element for it. Open the Teams tab, make it the front tab, then probe: only the active tab's document is expected to be exposed.",
	"Electron apps (teams-for-linux, VS Code, Slack, Discord, Obsidian) are Chromium: pass the same flag (`teams-for-linux --force-renderer-accessibility`, `code --force-renderer-accessibility`) or edit their .desktop Exec= line. Some Electron apps enable accessibility themselves when they see AT-SPI status; VS Code's editor additionally has its own screen-reader mode (setting editor.accessibilitySupport). If an app rejects an unknown flag, report that: it needs a different route.",
	"GTK and Qt: Qt apps build their AT-SPI bridge when the bus says accessibility is enabled, or always with QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1 in the app's environment (the probe reports it per app when set). Konsole's terminal exposes text as role 'terminal'; the probe never samples terminal text.",
	"Offset units: to test code points versus UTF-16, put exactly the three characters a, a grinning-face emoji, b into a scratch text field, keep focus there and run with --delay 8s --focused --app APP: the focused element's text_len is 3 for code points (AT-SPI counts characters) or 4 if the toolkit counts UTF-16 units. Use a throwaway field, never a password.",
}
