# 0066. Scrolling and page movement: the ladder, the terminal rule and "keep scrolling"

- Status: Accepted
- Date: 2026-11-30
- Amends: 0046 (section 5, "Scrolling", made concrete)
- Related: 0059, 0063, 0017

## Context
ADR-0046 section 5 lists "scroll down / up / to the top / to the bottom", "page down" and "scroll the list down", through `Component.ScrollTo` or `Text` scrolling where the element supports it, otherwise keys, otherwise a pointer axis event. Issue #123 adds "next field" and "keep scrolling" until "stop". The `platform.Accessibility` contract (#114) has only `ScrollTo(element)` and `ScrollTextIntoView(range)`: nothing scrolls by an amount, so relative scrolling has no accessibility rung.

## Decision
- **Same layering.** `internal/handsfree/scroll.go` is the grammar, `scroll_engine.go` the engine (no state), `internal/core/scroll.go` plugs it in as `ScrollRule`, `ScrollStopRule` and the `ui_scroll` tool (`Act`, `Drives`).
- **The ladder.** (1) Only "to the top" and "to the bottom" can use accessibility: when the focused element has `CapText` and is not sensitive, denied or a terminal, its start or end is scrolled into view with `ScrollTextIntoView`; the caret does not move. `ScrollTo` is not used, because it brings an element into view and says nothing about a direction. (2) Everything else, and any refusal of rung 1, is keys through the shared sender of ADR-0059. (3) A pointer axis event is not built; it needs the pointer grant (#119), so no scroll command ever reaches for the pointer. Scrolling by keys needs only `platform.InputKeys`, so it works with screen control off.
- **Keys.** Down and Up repeated for "scroll down/up" (`handsfree.scroll_lines`, default 5; "a bit" is half, "a lot" is three times, capped under the key limits of ADR-0059), PageDown and PageUp for "page down" and "a page", Ctrl+Home and Ctrl+End for the top and bottom (Home and End alone move the caret in an editor), Tab and Shift+Tab for the fields. Space is not used for paging, though browsers take it: in an editor it types a space.
- **Terminals.** When the focused app is a terminal (the input's own report, or the accessibility role), only the scrollback keys are sent: Shift+PageUp, Shift+PageDown, Shift+Home and Shift+End. The arrows (history), Tab (completion), Space and Enter are never sent; "next field" and "previous field" are refused with a line. Nothing here can submit input. The deny list of ADR-0059 applies to every chord.
- **"Keep scrolling".** The first step is pressed in the command and any refusal is spoken; the rest runs on the pipeline's wait group, a small step every 150 ms (`ScrollConfig.Interval`), for at most 30 seconds (`ScrollConfig.Max`). It never holds the turn. A new scroll command, "stop", "stop scrolling", the break-glass stop (`Pipeline.stop`) and Close end it. The terminal rule is checked on every step, so a run that ends up in a terminal keeps to the scrollback keys. While a run goes, `ScrollContext()` is an open follow-up context, so "stop" may be said without the wake word (#120).
- **Ordering with media.** "stop" alone is pause and "next" alone is next track (`MediaRule`). `ScrollStopRule` is first in the list but applies only while a run goes, so "stop" ends the run and not the music; otherwise it is still pause. "stop scrolling" always means scrolling. No scroll phrase is a bare "next", "previous" or "stop": "next field" is a field. `ScrollRule` sits after `PressRule` ("press page down" is a chord) and before the edit rules. Phrases are matched only when every word is a scroll word, so "scroll through the news and tell me ..." goes to the AI.
- **Feedback.** A scroll that works says nothing: the result is on the screen. A refusal says why in one line.
- **Not built.** "next heading": the accessibility contract has no heading role to walk, and a heading key ("H") types a letter in an editor. It is deferred until an element walk can find headings. Config key wiring (`handsfree.scroll_lines`) is with the daemon's config (#128).

## Consequences
- "scroll down" in an editor moves the caret as the arrows do; in a browser or a reader it scrolls. This is the cost of using only keys for relative scrolling, until the contract grows a scroll-by-amount (UI Automation `ScrollPattern` and AT-SPI value scrolling could back it).
- A run is at most 30 seconds, then the owner says "keep scrolling" again.
- English phrase lists only.
