# 0073. What the owner names is theirs to open, and a stop says the microphone is off

- Status: Accepted
- Date: 2026-12-04
- Amends: 0047 (untrusted content tightens Act, section 1)
- Related: 0071 (the tray icon has its own stop and microphone items), 0072 (the settings page), 0015 (untrusted content), 0017 (break-glass stop), 0038 (the permission gate), 0045 (dictation sessions), 0052 (short-term memory)

## Context
Two things made Footman feel broken to its owner.

**Every open asked.** "Alfred, open Amazon" and "open the Footman settings" raised an "Allow open_url (act)?" click prompt each time, although `permissions.act` is `auto`. ADR-0047 makes every non-Read call need a confirmation once untrusted content is in the task. ADR-0052 keeps the last few exchanges, search results included, so after one web search every AI turn for the next ten minutes counts as tainted, and so does every open, including one the owner asked for by name. The rule is right for a link the AI picked out of a web page, because a poisoned page can ask for a page that carries data in its address. It is wrong for a target the owner said aloud: the content in the task did not choose it.

**A stop was silent.** The break-glass stop (ADR-0017) mutes the microphone, and the only way back was a push-to-talk key (or the tray). Nothing said so. The owner thought Footman had stopped working. `footman listen on` did not help, as it only touched wake listening, which a stop leaves alone.

## Decision

### 1. Provenance: a target the owner named in this turn is not tainted
For the built-in `open_url` and `open_app`, a call whose target came from the owner's own words **in this turn's utterance** is decided as if no untrusted content were in the task, so the user's `permissions.act` policy applies (`auto` by default). Everything else is unchanged: other Act tools, a plugin's tool that happens to be called `open_url`, and a call the check cannot vouch for still ask.

The check (`internal/core/provenance.go`) is deliberately narrow:
- **open_url.** Every address (`url` and each of `urls`) must be a bare http(s) site: no path other than `/`, no query, no fragment, no port, no credentials, and a plain ASCII host (no punycode). The host must be the registrable domain, with at most a leading `www.`, and its main label (`amazon` for `www.amazon.com`, `bbc` for `www.bbc.co.uk`) must appear in the utterance, as a word or as a word speech-to-text split ("you tube"). Or the host must be the address a site alias stands for and the alias said (`gmail` for `mail.google.com`; `DefaultSites` and `core.Config.Sites`). A subdomain other than `www`, a longer name (`amazon-deals.example`), and `amazon.com.evil.example` do not match. Words that appear in almost every request or that name a kind of thing (`open`, `page`, `link`, `the`, and the like) and labels shorter than three letters never match.
- **open_app.** The name is made only of letters, digits, spaces, dots, hyphens and underscores (a path, a URL or arguments are not a name), and every word of it that says which app it is must have been said. Vendor words (`google`, `mozilla`, `org`, `desktop`) are left out, so "Google Chrome" is named by "chrome" and "Footman" by "the Footman settings".
- **Data never rides along.** A URL with a path, query or fragment counts as tainted, so `https://amazon.com/?q=<secret>` still asks, whatever the owner said. A page cannot turn a named site into a data channel. Several addresses: each must match.
- The utterance is the text of the turn that is being answered, after the wake word. For a follow-up answer it is the answer. Text from the earlier conversation, search results, pages and tool output never count.

The check lives in the pipeline (`Pipeline.runTool`), which knows the utterance; the gate is told `untrusted=false` for that one call.

### 2. `permissions.trusted_opens`: an opt-in for the rest
New setting `permissions.trusted_opens` (bool, default `false`, live, **not voice-settable**, sensitive). When `true`, the built-in `open_url` and `open_app` run on the `permissions.act` policy even with untrusted content in the task, with no provenance check. It does not change `deny` or `confirm`, and no other tool. The risk is stated in its description: a web page or message could make Footman open a link that carries data out, or open an app. It is for an owner who finds the remaining prompts (opening a link from search results, "open the first two") not worth it. The gate applies it only to the built-in tools (`spec.Plugin` empty).

### 3. A stop says the microphone is off, and `listen on` turns it back on
- After a stop (voice, hotkey, tray or API) Footman says, briefly: "Stopped. I've turned the microphone off; press F8 or run footman listen on to turn it back on." The key is the configured dictation hotkey (`input.dictate.key`); with none configured, the sentence leaves out the key. It is spoken unless quiet mode, quiet hours or `replies.speak` say not to, and shown as a notification when it is not spoken (or when replies are shown too, `replies.notify`). It runs off the stop's goroutine, is cut short by an unmute (a push-to-talk key or `listen on`) and by another stop, and is skipped if the microphone is already back on.
- `Pipeline.SetWakeListening(true)` (`footman listen on`, `system.set_listening` with `wake: true`) also unmutes after a stop. `listen off` and quiet mode do not unmute.

### 4. Finding: can push-to-talk dictation trigger the break-glass stop? No.
The journal line `turn 15: dictate -> dictation via break_glass` came from a **dictation session** (voice-started with "write" or "take a note", ADR-0045), not a push-to-talk dictation. `break_glass` is the handler `dictSession.utterance` records, and the `dictate -> dictation` part is only the turn's default trigger and route. That path already requires the wake word as the first words and the whole utterance to be the stop phrase (`Router.MatchWake` then `Router.BreakGlass(TriggerWake, ...)`); the same holds when a pick is awaited. `Router.BreakGlass` returns false for `TriggerDictate`, `TriggerCommand` and `TriggerFollowUp`, so one-shot push-to-talk dictation never stops anything, wake word or not. No tightening was needed; a router test now pins that. The wake word match is fuzzy by design (`wakeLike`: edit distance and consonant code), so in a session a phrase said aloud that sounds like "Alfred, stop everything" can stop it; that is the same trade as for the wake word anywhere.

## Consequences
- After a web search, "open Amazon" opens at once; "open the first link" still asks, so does an open the AI makes from a page it just read, and so does every URL with data in it.
- The match is on words, not intent: if the owner says "open Amazon" and a poisoned page makes the AI open `www.amazon.com`, it opens, which is what the owner asked for.
- A word the owner says that is also a registrable name (`dot`, `com` are excluded, but not every common word) lets the AI open that bare site without asking. It carries no data and the owner said the word; the stop list of command words keeps the usual ones out.
- `permissions.trusted_opens` is a security setting; changing it needs a click, as for the other `permissions.*` settings.
- The stop notice adds a second or two of speech after a break-glass; the owner can cut it short with the key it names.
- Needs a live check: the spoken stop notice with a real voice and the real hotkey registration, and `footman listen on` after a voice stop on the desktop.
