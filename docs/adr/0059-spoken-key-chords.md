# 0059. Spoken key chords: the parser, the deny list and the terminal question

- Status: Accepted
- Date: 2026-11-30
- Amends: 0046 (section 5 made concrete)
- Related: 0029, 0032, 0045, 0047

## Context
ADR-0046 section 5 adds "press control T", "press alt tab" and "press control shift T then escape". ADR-0045 already sends keys for dictation navigation through `platform.InputKeys`. This ADR records the choices the first implementation made.

## Decision
- **One parser, pure.** `internal/handsfree` turns the words after "press" into a sequence of chords (`Ctrl+Shift+T`, `Escape`, `Down` five times). It takes modifiers (control, shift, alt, super, with the usual speech-to-text variants such as "ctrl" and "windows"), letters (including "tee", "double you"), digits, F1 to F12 ("f five"), arrows, home, end, page up and down, tab, enter, escape, delete, backspace, space and punctuation by name. "then" and "and" separate chords, and "N times", "twice" and "once" repeat one. A chord repeats at most 50 times and a command presses at most 100 keys.
- **Only a clear command is a command.** The fast path matches only text that starts with "press" or "hit" and whose every word is a key. "press the Save button" and "how do I press control T" are not matched, so they reach the AI (or, later, the by-name click of ADR-0046 section 4). The AI has the same parser through the `ui_press` tool (Act, with `keys` in spoken form).
- **Sending is shared.** The chords go through `platform.InputKeys`, the RemoteDesktop keyboard session of ADR-0029, as dictation navigation does. The interface only gained key names (Super, F-keys, page keys, space, punctuation); nothing is sent a second way.
- **Deny list.** `keys.deny` (default `Ctrl+Alt+Delete`, `Ctrl+Alt+F*`, `Super+Space`) lists chords never pressed by voice. A chord with extra modifiers is denied too. Footman's own three hotkeys are always denied, since pressing them would start or stop listening. Nothing in a sequence is sent if any chord is denied. The key is marked sensitive, so a voice command cannot loosen it.
- **Terminal rule.** If any chord uses the Enter key and the focused app is a terminal (`InputEditing.FocusedTerminal`), the command asks first through the permission gate as an Outward action that always confirms ("Shall I press enter in the terminal?"). A voice "yes" is enough. With no one to ask, or on "no", nothing at all is pressed.

## Consequences
- Pressing keys is Act and runs at once, except as above. `ToolSpec.Drives` (#115) will make `ui_press` tainted-Outward after untrusted content; `ui_press` carries a `TODO(#115)` for it.
- A terminal that Footman cannot recognize is treated as any other app.
- Other desktops need `InputKeys` to accept the same names.
