# 0086. Speech coaching: numbers only, the owner's dictation only, kept for a while

- Status: Proposed
- Date: 2026-12-14
- Implements: design §9 ("Opt-in speech coaching"), §25 phase 4; issue #217
- Related: 0007 (state storage), 0038 (the action log and retention), 0045 (voice-started dictation), 0060 (spoken text editing), 0072 (the settings page), 0077 (speaker recognition)

## Context
Design §9 promises opt-in speech coaching: "fillers per minute, speaking pace, and hedge words, tracked over time in SQLite, plus suggested exercises." The schema has had `coaching.enabled` since the start, and nothing reads it.

Dictation is the most private thing Footman handles. Whatever coaching keeps has to be useful without becoming a record of what the owner said: design §29 says audio is never stored by default, and transcript history is its own setting with its own retention (`history.*`). Three things needed deciding:

- **What is kept.** Enough to say "you said um a lot this week" and "you're speaking quickly", and nothing that could be read back as the text.
- **Whose dictation counts.** With speaker recognition (ADR-0077) Footman can tell the owner from other voices. Someone else dictating at the owner's desk, or a guest, should not move the owner's numbers. But the speaker policy only checks wake-word and follow-up turns, and dictation sessions are not checked at all.
- **How it is asked for, and how it goes away.** By voice and on the settings page, with a retention period and a way to delete it all at once.

## Decision

### 1. What is measured, and from what
Each spoken dictation is measured once, in memory, from its transcript **as heard** (before the cleanup pass removes the fillers) and the speech's length. The text is then dropped; only these numbers are published and kept:

| Number | How |
|---|---|
| Words | Words dictated, not counting fillers or spoken commands (`new line`, `new paragraph`, `scratch that`) |
| Speaking time | From the speech engine's word timings when it gives them, otherwise the length of the speech segment |
| Pace | Words per minute of speaking time (computed, not stored) |
| Fillers | Per entry of `coaching.fillers` (default `um`, `uh`, `like`, `you know`, `sort of`), and in total |
| Corrections | `scratch that` in the dictation, and corrections right after it (below) |
| Long pauses | Silences of 2 to 30 s: between words, from word timings; and before an utterance in a dictation session, from the microphone stream. `pauses_known` says whether pauses could be measured at all |
| Sentences | Ended by `.`, `?` or `!`, plus an unfinished last one; average sentence length is words over sentences |

**Fillers.** A vocal filler (`um`, `uh` and their spellings such as `umm`, the cleanup pass's list) always counts. A filler that is also an ordinary word counts only where it is used as one: set off by a comma or dash ("it was, like, huge", "you know, the plan"), and for a phrase ending in "of" ("sort of", "kind of") also when it does not follow a determiner ("it's sort of done", not "what sort of day"). "I like it" and "you know the answer" are not fillers. The list is a setting, so other languages or habits ("basically", "I mean") can be added; the rule for non-vocal fillers is the same. This misses some fillers ("it was like really big"); a miss is better than telling the owner off for "I like it".

**Corrections right after a dictation.** Within two minutes of a dictation: `scratch that` said on its own (taking the last dictation back), `undo` in a dictation session, and the spoken edits `replace … with …`, `delete that` and `undo that` (ADR-0060). Each adds one to the last dictation's corrections. A correction from a voice that is not the owner's does not count.

**What is not measured.** Text typed or sent through the local API (no speech), commands, and anything while `coaching.enabled` is off. "Hedge words" from the design are covered by the configurable filler list rather than a separate count.

### 2. Only the owner's dictation counts
Without a voice profile every spoken dictation counts. With one:
- **Push-to-talk** is the owner at the keyboard, as for the speaker policy, and counts.
- A **wake-word or follow-up dictation** whose voice was checked for the policy counts only if it was the owner (not a guest, unknown, unverified or failed).
- A dictation whose voice was **not checked** for the policy (an utterance in a dictation session, or any turn while `speaker.mode` is `off`) is checked now, for coaching only, with the same recognizer and timeout, after the text has been inserted, so dictation is not slowed. It never refuses or changes the dictation; it only decides whether the numbers are kept.

### 3. Where it is kept
A `coaching` table in `footman.db` (migration 2): one row per dictation with the numbers above, an exercise flag and the time, and a JSON object of counts per filler (names from the configured list only). No text, no audio, no speaker score. Corrections update the last row.

- **Retention:** `coaching.retention_days` (default 90, 1 to 3650). The daemon deletes older rows at start and daily, whether coaching is on or off.
- **Delete:** `footman coaching forget` (through the daemon, or straight from `footman.db` when it is not running), the settings page's "Delete coaching stats", or `coaching.forget` on the local API. Turning coaching off keeps what was measured until it ages out or is deleted, so turning it back on later continues the weekly summary; the settings page and `footman coaching` say so.

### 4. The weekly summary and one tip
The summary covers the last seven days: dictations, words, speaking time, pace, fillers (per 100 words, and the one said most), corrections, long pauses (over the dictations where they could be timed) and average sentence length. Exercises are counted but left out of the totals.

One tip is picked from the numbers, in this order: too little dictation to judge (under 50 words); fillers at 3 or more per 100 words; pace over 170 or under 100 words a minute; a long pause per timed dictation or more; corrections on 30% of dictations or more; sentences averaging over 25 words; otherwise "your pace and fillers are in a good range".

**By voice** (a fast-path rule, Read level): "how was my dictation this week", "how's my dictation going", "give me my dictation summary" and close variants. The reply is two sentences and the tip: "This week you dictated 1,240 words at about 138 words a minute, with 14 fillers, mostly "um", and 3 corrections. When you reach for "um", try a silent pause instead…". A voice not recognized as the owner's is told "I only go over your dictation with you." While coaching is off it says so and how to turn it on ("turn on speech coaching" is a setting by voice).

**On the settings page:** a Speech coaching card at the top of Settings shows whether coaching is on, the retention, the week's numbers and the tip, and the delete button (with a confirm). Coaching is switched on with its settings in the form below, like any other.

**Elsewhere:** `footman coaching` (or `footman coaching summary --days N`) prints it; the local API has `coaching.summary` (`days`, default 7) and `coaching.forget`; `coaching.sample` events carry each measurement (numbers only).

### 5. Exercises
"Give me a dictation exercise" says a sentence of about twenty words from a short built-in list (original sentences, a comma or two to pause at), cycling. The next spoken dictation of the owner's within five minutes is scored on pace (110 to 160 words a minute is full marks), fillers, and how many of the sentence's words were heard in order; the comparison is made in memory and the text dropped. "How did I do" (taken only while an exercise waits or a result is less than ten minutes old) answers "8 out of 10. You read it at a good pace, 142 words a minute, with 1 filler." The reading is stored as an exercise row. Exercises need coaching on.

## Consequences
- Coaching can be left on without building a record of what the owner said: the database holds counts and durations, which say how someone dictates, not what. The JSON of filler counts names only words the owner put on the list.
- The owner's numbers are the owner's: with a profile, other voices do not count, including in dictation sessions, at the cost of one voice check per session utterance while coaching is on (about 16 ms of CPU per second of speech, off the typing path). Like speaker recognition itself this is not a security boundary.
- Pauses are measured only where there is timing: today's speech engines do not give word timings, so pauses come from dictation sessions; push-to-talk dictations have `pauses_known` false and are left out of the pause tip.
- The filler rule for ordinary words is deliberately cautious and English-only by default; the list is a setting.
- `coaching.retention_days` and `coaching.fillers` are new Live, voice-settable keys; "retention days" by voice still means `history.retention_days`. `coaching.*` methods and the `coaching.sample` topic are new in API v1; they are additive. Migration 2 adds the `coaching` table.
- Tests: `internal/coaching` (extraction from transcripts, filler counting, pace, pauses, the summary text and tips, exercise scoring, the recorder, retention), `internal/store` (rows, correction, pruning, forget), `internal/core/coaching_test.go` (push-to-talk, sessions and corrections, owner-only counting, the voice rules), `internal/api` and `internal/webui` (the API and the settings page's), `cmd/footman` (forget without the daemon, the printed summary).
- Not done (later): trends over several weeks and per-day charts; more languages' filler lists; hedge words as their own count; exercises chosen by the weakest number; a spoken "forget my dictation stats" (deleting stays a click or a command at the keyboard).
