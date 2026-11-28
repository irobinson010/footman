# atspi: read-only AT-SPI2 probe

Issue [#112](https://github.com/irobinson010/footman/issues/112), ADR-0046 section 10. Answers, on the owner's real desktop, what each app exposes through AT-SPI2 before the Linux backend is built. Throwaway spike code in its own Go module; nothing else imports it.

## What it does and never does

- Reads `org.a11y.Status` (`IsEnabled`, `ScreenReaderEnabled`) from the session bus, asks `org.a11y.Bus.GetAddress` for the accessibility bus, connects, lists the applications, and for each (or `--app NAME`) dumps a bounded breadth-first tree: role, states, interfaces (`Text`, `EditableText`, `Action`, `Component`, `Hypertext`, ...), action names, accessible-name length and text length. It also reads each app's toolkit name and version, its process name, and whether `--force-renderer-accessibility` is on its command line.
- **Strictly read-only.** Every D-Bus call goes through an allow list of getters (`bus.go`, `readOnly`); anything else (`DoAction`, `GrabFocus`, `SetTextContents`, `InsertText`, `SetSelection`, `Properties.Set`, event registration) is refused in code and by a unit test. It subscribes to no events. It does not change `IsEnabled`: the commands to flip it are printed for you to run yourself.
- **Never prints text or names by default**, only lengths. Password-role elements and elements whose name looks like a secret (password, PIN, token, API key, card number, CVV, security code) are never read in any mode: no text, no length, no name. Deny-listed apps (KeePassXC, Bitwarden, 1Password, KWalletManager, Seahorse) are listed but not walked. Terminal text is never sampled.
- `--include-names` (first 40 characters of names) and `--include-text` (first 80 characters of text) are **sensitive**: window titles, tab titles, link and chat-message names and field contents can be private. Use them only when you need to, on a scratch window, and read the JSON before you share it. The `--summary` output never contains names or text, whichever flags were used.

## Run it

Needs Go. It talks to the live session, so run it yourself on the desktop (never in CI):

```bash
cd spikes/atspi
go run . --list                              # which apps are on the accessibility bus
go run . --summary --app kate --extents --focused
go run . --summary --app konsole
go run . --summary --app brave               # with the Teams tab in front
go run . --out /tmp/atspi-brave.json --app brave   # full JSON plus the summary
```

Flags: `--app`, `--depth` (6), `--max-nodes` (600), `--budget` (15s per app), `--call-timeout` (2s per call; a hung app costs this per call), `--list`, `--extents` (Component.GetExtents in screen and window coordinates), `--focused`, `--delay`, `--summary`, `--out`, `--include-names`, `--include-text`.

Without `--out` or `--summary`, JSON goes to stdout and the human summary to stderr.

## Brave, Teams and Electron

Chromium builds the web page tree only when it thinks an assistive technology is present or is forced. The flag is `--force-renderer-accessibility` (values `basic`, `form-controls`, `complete`; default `complete`), documented in Chromium's accessibility docs. For Brave on Linux:

1. Probe as-is first: `go run . --summary --app brave`. A "document web" element means web content is already exposed; the summary says so or says it is probably off.
2. Quit **every** Brave window (a running Brave ignores flags passed to a second launch), start `brave-browser --force-renderer-accessibility`, and check `brave://version` shows the flag in the Command Line. Probe again. The summary reports whether the flag is on the process's command line.
3. Without restarting: `brave://accessibility`, switch on "Native accessibility API support" (and "Web accessibility"), probe again. Treat this as a quick test, not a permanent setting.
4. Permanent: copy the launcher to `~/.local/share/applications/brave-browser.desktop` and add the flag to each `Exec=` line. A flags file (`~/.config/brave-flags.conf`) is read by some packagers' wrappers (Arch `brave-bin`) but is not documented for the official `.deb`/`.rpm`; do not rely on it.
5. Teams web is a page inside Brave: no separate switch. Keep the Teams tab in front when probing. `teams-for-linux` and VS Code are Electron (Chromium): `teams-for-linux --force-renderer-accessibility`.

To compare GTK/Qt apps with accessibility off and on (the probe does not do this for you): `busctl --user get-property org.a11y.Bus /org/a11y/bus org.a11y.Status IsEnabled`, then

```bash
busctl --user set-property org.a11y.Bus /org/a11y/bus org.a11y.Status IsEnabled b true
busctl --user set-property org.a11y.Bus /org/a11y/bus org.a11y.Status IsEnabled b false   # undo
```

Restart the app under test, then probe again, to see whether running apps pick the change up or only new ones.

## Text offset units

The probe cannot read your text, so it measures units with a known string: type exactly `a`, a grinning-face emoji, `b` into a scratch field (not a password), keep it focused, and run `go run . --delay 8s --summary --focused --app APP`. The focused element's `text_len` is 3 if the toolkit counts code points (AT-SPI should) and 4 if it counts UTF-16 units.

## Tests

`go test ./...` in this directory runs the walker, the redaction rules and the read-only guard against a scripted fake connection, never the real bus (CI runs it).
