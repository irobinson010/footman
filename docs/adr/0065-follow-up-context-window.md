# 0065. One follow-up window for every open question: it accepts only what the open context accepts

- Status: Accepted
- Date: 2026-11-30
- Amends: 0047 (what a window accepts), 0046 (section 5, follow-up contexts)
- Related: 0017 (break-glass stop), 0038, 0039, 0049, 0054, 0060, 0063, 0064

## Context
ADR-0047 opened a follow-up window after a spoken question and accepted anything said in it: the answer went through the fast path and then to the AI. That suits "Which city?", where the AI asked. It does not suit the hands-free layer. Text edit candidates (ADR-0060), click candidates (0063), window candidates and the close question (0064) and "Read it?" (0054) each have a tiny vocabulary. If the window sends everything to the AI, a television can talk to the assistant for as long as a window is open, and a stray phrase can be read as a command. Each engine already exposes a `FollowContext` (`Name`, `Accepts`, `Expires`) for exactly this (#116, #118, #122); nothing used them yet.

## Decision
- **One mechanism.** A context window is the ADR-0047 window (same stream-offset fence, guard, timeout `speech.followup.timeout`, state `listening_followup`, `TriggerFollowUp`) with one more rule: what it hears must be **accepted by the open context**. The contexts are the text editor, click, windows and the notification offer. `core.Pipeline` lists the open ones (`openContexts`).
- **Opens** after a command's reply has been spoken, when that command opened a context or answered one that is still open. The window does not wait on the context's own 30 s lifetime; it lasts `speech.followup.timeout` (default 8 s) and **reopens after each valid answer**, so a chain ("next", "next", "the third one") needs the wake word once. Typed requests open none. A reply that ends in "?" and has an open context opens the context window, not the AI conversation window.
- **Accepts** only text for which `FollowContext.Accepts` is true (after stripping a wake word, which is still fine to say), **plus** "stop", "stop it", "never mind", "that's all" and "cancel". Those close the window and every open context; they need no wake word because closing is harmless. The full break-glass stop (cancel jobs, mute) stays wake-word-only (ADR-0017): "Alfred, stop" works in a window as before.
- **Everything else is ignored silently**: it is not sent to the AI, nothing is spoken, and the window closes. The context itself stays open until its own lifetime, so "Alfred, the second one" still answers it.
- **Doubtful speech is ignored**: if the engine reports a confidence (not 0) below `Config.FollowMinConfidence` (default 0.4, negative turns it off) the speech is dropped the same way. There is no config key yet; the daemon uses the default.
- **One context at a time.** After a command, if more than one context is open, the one the command opened (or, for an answer, the latest to expire) stays and the others are reset, so "yes" can never answer the wrong question. Starting a new offer closes the others the same way.
- **Cues.** The window opening plays `Config.Earcon` and closing (timeout, ignored speech, stop) plays the softer `Config.MissCue`, both subject to quiet mode and `speech.wake.earcon`, as in ADR-0049. The tray and API show `listening_followup` while it is open.
- **Risk is unchanged.** The window only decides who can say the answer. The answer is an ordinary fast-path command, so it passes the permission gate. A label that is Outward (send, post) still asks through the gate, and a spoken yes to that question is allowed by ADR-0047; Destructive stays click-only (ADR-0039, ADR-0063). Background speech has to be exactly an accepted phrase, at a confidence the engine stands behind, within a few seconds of Footman's own question, to do anything; and for risky actions it also needs the gate's own confirmation.
- **Confirmations and plugins.** The gate's confirmations, including a plugin's `footman/confirm`, already use `PromptConfirm`, whose window accepts only yes and no (ADR-0047); that is the same rule and is left as is. The AI-question window (ADR-0047 section 2) still accepts anything, since the AI asked.

## Consequences
- Background talk can no longer reach the AI through a hands-free window, and a window closes at the first thing it does not accept. The cost is that a mis-heard answer closes the window and the owner repeats it with the wake word.
- A window opened by the owner's own spoken question and answered by anyone in the room is still a risk ADR-0047 accepted; speaker recognition, when it lands, should gate every window.
- Not done: a config key for the confidence floor, and the accept-set of the AI-question window.
