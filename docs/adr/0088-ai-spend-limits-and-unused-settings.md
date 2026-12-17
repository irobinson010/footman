# 0088. AI spend limits, and settings that nothing reads

- Status: Proposed
- Date: 2026-12-16

## Context
The docs audit (issue 232) found settings on the settings page that did nothing: `ai.budget.*`, `memory.enabled` and `web.listen`. (`coaching.enabled` was on the list too, but ADR-0086 made it live.) A control that does nothing is worse than none: an owner who sets a spending limit believes they are protected.

## Decision
**Spend limits are enforced.** Every cloud provider (Claude, Gemini, and an OpenAI-compatible one whose address is not on this computer or the local network) is wrapped so that:
- each finished call is priced from its token usage (`llm.Metered` reports it) with a built-in price table (`internal/llm/budget.go`). The result is an estimate, not the bill. A model the table does not know is priced as the dearest one, so the limit is reached early rather than late;
- the month's spend per provider is kept in `ai-spend.json` in the data directory, so a restart does not reset it, and a new calendar month starts at zero. A damaged ledger stops the daemon starting (with the file named) rather than quietly lifting every limit; it is only read when `ai.provider` is a paid one, so a computer that uses only a local model never depends on it;
- when the spend reaches `ai.budget.<name>.warn_at` of `monthly_usd` (default 0.8) a desktop notification says so, once a month for each limit (raising the limit makes a new warning possible);
- at the limit, calls are refused before anything is sent, with a message in plain words ("I've reached this month's $10.00 limit for Claude, so I'm not using it until next month. You can raise the limit in the settings page") that is spoken as it stands (the persona's generic error line is not used for it) and shown in the notification;
- `monthly_usd` of 0 or unset means no limit. Providers on this computer or the local network are never budgeted. Both settings are live: a change applies to the next call.

A call already running when the limit is reached finishes, so a month can end a little over. Asking "when to remind you next" (design section 18) is not built; the warning is once a month.

**Settings with nothing behind them are hidden.** `memory.enabled` (long-term memory is not built, and the spoken name "memory" no longer resolves to it) and `web.listen` (the settings page is served on `127.0.0.1` at `ui.web_port`, ADR-0072, and never anywhere else) stay in the schema, so a config file that has them still loads and the security decisions of ADR-0015 hold, but the settings page does not show them and their descriptions say they are reserved. `web.listen` is also validated: only a loopback address (`127.0.0.1`, `[::1]`, `localhost`) is accepted, so a file that sets it to `0.0.0.0` fails to load with a message saying why, instead of looking as if the page were served on the network. Removing `web.listen` outright needs a config version bump and a migration; that is left for when remote access is decided, since ADR-0072 reserves the key for it.

## Consequences
- A runaway or injected task can no longer spend without limit on a provider that has one set.
- The price table needs updating when providers change their prices.
- When memory is built, `memory.enabled` is unhidden and must be what turns it off.
