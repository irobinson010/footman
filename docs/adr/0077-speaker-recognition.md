# 0077. Speaker recognition: learn the owner's voice and limit what other voices can do

- Status: Proposed
- Date: 2026-12-11
- Amends: design §29 ("Who is speaking", "Guests", "Action log")
- Related: 0015 and 0047 (untrusted content, confirmation levels), 0017 (break-glass stop), 0033 and 0041 (the wake word and its second stage), 0038 and 0039 (the permission gate, click confirmations, tighten by voice and loosen by click), 0052 (short-term memory), 0072 (the settings page), 0076 (run commands)

## Context
Until now every voice is the owner (design §29: "Until speaker recognition ships, every voice is treated as the owner"). A guest, a child or a coworker in the room can say "Alfred, send Sam Lee a message" or "Alfred, turn off the confirmations", and the only safety net is the confirmation rules: a click for destructive actions and for loosening settings, a spoken yes for outward ones. A spoken yes can be given by the same stranger.

sherpa-onnx, which Footman already ships for the wake word, the VAD and Parakeet (ADR-0024, ADR-0033), includes a speaker-embedding extractor: it turns a stretch of speech into a fixed-length vector, and two vectors of the same voice point the same way (high cosine similarity). This is what the design meant by "on-device speaker embeddings".

Speaker recognition is not authentication. A recording of the owner, or a voice clone, scores as the owner. It narrows what a stranger in the room can do by talking; it does not replace the click rules.

## Decision

### 1. The model and the interface
A new speech interface, `speech.SpeakerEmbedder` (`Embed(ctx, audio) ([]float32, error)`), with a registry `speech.SpeakerEmbedders` like the other engines. The native build registers `sherpa-speaker` (`internal/speech/sherpa/speaker.go`), a sherpa-onnx `SpeakerEmbeddingExtractor`. Tests use a fake (`speech/fake.SpeakerEmbedder`) that derives a vector from the audio, so no test loads a model.

The default model is **NeMo TitaNet-small** (`titanet-small-en` in the model catalog, `nemo_en_titanet_small.onnx` from sherpa-onnx's `speaker-recongition-models` release, 38 MB, 192-dimensional embeddings, CC-BY-4.0). It is small, takes about 16 ms per second of speech on one CPU thread (measured), and was trained mostly on English speech, which suits an English-first assistant. Its published equal error rate on VoxCeleb1 is about 1.2% (TitaNet paper, 2022). 3D-Speaker ERes2Net was the alternative; its released ONNX model is trained on Chinese speech. `footman models fetch titanet-small-en` downloads it, and setup fetches it with the wake-word model. The extractor is loaded on first use, not at start, so a Footman that never enrolls never loads it.

### 2. Enrollment
`footman voice enroll` (CLI) and the "Your voice" card on the settings page's Permissions tab both drive the same daemon methods (`voice.enroll.start`, `voice.enroll.next`, `voice.enroll.finish`, `voice.enroll.cancel`; `docs/api/v1.md`). The owner reads six short sentences shown on screen, one at a time. While an enrollment runs, the pipeline hands every segment the VAD finds to it instead of handling it (no wake word needed, nothing is transcribed), so enrollment uses the same microphone, level normaliser and VAD as commands. It needs the always-on microphone; with listening off or muted, it says so.

A sentence counts if it has at least 1.5 seconds of speech. The embeddings are averaged (each normalised first) and the result normalised; a reading that scores below 0.3 against the others is dropped and asked again, so a cough or someone else's voice does not end up in the profile.

**Only the averaged embedding and the count are stored**, never audio: `<data>/voice/owner.json` (mode 0600, folder 0700), with the model ID, the dimension and the date. A profile made with another model is not used (the owner is asked to enroll again). Enrolling again replaces the profile. `footman voice forget` and the card's Forget button delete it; with no profile, recognition is inactive and every voice is treated as the owner again, whatever `speaker.mode` says. The install receipt lists the folder, so `footman uninstall` removes it.

### 3. Verification
Each command's audio, the audio already cut for speech-to-text, is scored while it is being transcribed (in a goroutine started with the transcription), so it adds no latency: the embedding takes far less time than the transcript. With the second wake stage on (ADR-0041) that audio includes the wake word, which is more of the same voice and makes the score steadier.

The score is the cosine similarity between the utterance's embedding and the owner's. It is:

| Result | When | Action log `who` |
|---|---|---|
| owner | score ≥ `speaker.threshold` | `owner` |
| guest | not the owner, and ≥ the threshold against an allowed guest | `guest` |
| unknown | scored, and below the threshold for everyone | `unknown` |
| unverified | less than 1 s of audio, or the extractor failed (the journal says why) | `unverified` |

**Short utterances are unverified, not strangers:** an embedding of under a second is not reliable, so they are not blocked; they are treated as the owner and never used for adaptation. With the wake word in the audio, almost every command is longer than a second.

`speaker.threshold` defaults to **0.6**. A published equal error rate does not give a cosine threshold (it depends on how long the clips are and how the enrollment is made), so it was measured: with the real model on the wake-word test clips (six voices of one Piper LibriTTS-R model, 1 to 2.5 seconds each; `internal/speech/sherpa/speaker_test.go`), one voice enrolled from six of its clips scored 0.56 to 0.88 on its other clips (12 of 14 at or above 0.6); three clearly different voices scored 0.2 to 0.45 and never passed; one similar voice averaged 0.59 and passed 11 of 19 times. Voices of one TTS model are more alike than real people, but the lesson holds: a voice like the owner's (a sibling, say) can get through at any threshold that lets the owner through on a short command. 0.6 lets the owner through almost always; a household with a similar voice should raise it to 0.7, and the settings page shows the last score to tune it with. NeMo's own verification default is 0.7, for longer clips.

Which turns are checked: those started by the wake word and follow-up speech (no wake word), the turns where a voice is all there is. Push-to-talk hotkeys are a physical key press at the owner's keyboard, like a click, and text from the local API is the owner at the keyboard (§29 "Local API"); neither is scored. Voice-started dictation sessions (ADR-0045) are checked when they start; the speech within a session is not checked again.

### 4. Policy: `speaker.mode`
New setting `speaker.mode` = `off` | `limit` | `owner-only`, default `off`. Enrolling sets it to `limit` when it was `off` (setup offers to enroll right after the microphone check).

| Request (level, ADR-0015) | owner, unverified | guest | unknown, `limit` | unknown, `owner-only` |
|---|---|---|---|---|
| Stop, cancel, never mind, quiet | yes | yes | yes | yes |
| Read: the time, weather, questions, reading aloud | yes | yes | yes | ignored |
| Act: open, type, click, volume, dictation | yes | yes | refused | ignored |
| Outward, destructive | yes (with their confirmations) | refused | refused | ignored |
| Security-sensitive: settings changes, `run_command`, handing a task to a worker, unapproved plugin tools | yes (with their confirmations) | refused | refused | ignored |

"Refused" is a short spoken line, "Sorry, I don't know your voice, so I can only answer questions." for a fast-path rule, and a refusal the AI explains for a tool call ("refused: …the voice is not the owner's…"). It is applied at one place, before the permission gate (`Pipeline.decide`), so fast-path rules and AI tools get the same answer; a refused call is recorded in the action log with How `policy`. "Ignored" means no reply at all: the transcript is not published (so it is not kept in history) and only a `pipeline.speaker` event with action `ignored` says something was heard.

Stop and its kin are checked before the policy and always work: the break-glass stop (ADR-0017, already handled first), "stop", "stop it", "cancel", "never mind", "be quiet", "pause" and "quiet mode on". Stopping is always safe, and a guest whose music is too loud must be able to stop it.

An unknown voice in `limit` mode also gets a fresh conversation: the AI's short-term memory of the owner's requests (ADR-0052) is neither given to it nor added to, so "what did I just ask" does not read the owner's conversation to a stranger.

A spoken yes or no to a pending confirmation is scored too; one from an unknown voice is ignored (the confirmation still waits for the owner). A bare "yes" is usually under a second, so it is unverified and counts. That is a real limit, and why destructive actions and loosened settings need a click whatever voice is speaking.

### 5. The settings are sensitive: tighten by voice, loosen by click
`speaker.mode`, `speaker.threshold`, `speaker.guest_minutes` and `speaker.adapt` are Sensitive and voice-settable, like `permissions.*` (ADR-0039): a change that tightens applies at once by voice ("set speaker mode to owner only", a higher threshold, fewer guest minutes, adaptation off), and one that loosens becomes a click confirmation. The brief that led to this ADR said "consistent with how commands.* is treated"; `commands.*` is never loosened by voice at all, not even with a click (ADR-0076). Speaker settings follow `permissions.*` instead: loosening them is no more dangerous than switching `permissions.act` to auto, which the click already guards, and a click is a physical action that a voice cannot make. An unknown voice cannot change them in either direction, because every settings change is security-sensitive under §4.

### 6. Guests: allowed by a click only
When an unknown voice is refused (in `limit` mode), Footman asks the owner, with a click-only confirmation through the broker (ADR-0039): "Allow this voice as a guest?", the request that was refused, and for how long. It is a desktop notification with Allow and Deny, an entry in the settings page's pending list, and `footman confirm allow N`. It is never answered by voice; a spoken yes is refused like any click-only answer (`ErrClickOnly`). One offer is open at a time, so a television that keeps talking does not stack them up. In `owner-only` mode nothing is offered: an ignored voice gets no reply and no notification.

Allowing keeps that utterance's embedding **in memory only**, as a guest, for `speaker.guest_minutes` (default 60, 5 to 720). A guest gets the read and act levels, never outward, destructive or security-sensitive ones. The card shows how many guests are allowed and until when, with a button to end guest access at once; a restart ends it too. This replaces §29's "until the end of the day" and "always allow" (named regulars stored on disk), which are left for later.

### 7. Slow adaptation: `speaker.adapt`
On by default. An owner utterance of at least 2 seconds that scores at least 0.15 above the threshold is folded into an adaptation vector (a running average, weight 0.1 per utterance). The vector scored against is the enrolled centroid plus the adaptation vector, with the enrolled centroid always weighing at least 70% (the adaptation's share grows with the number of utterances, up to 30%). Because both are unit vectors, the result never moves further than about 25 degrees from what was enrolled (cosine at least 0.9, wherever the adaptation points), however many utterances are folded in. It copes with a cold, another microphone or a different room without letting a voice that only just passes pull the profile towards it. The adaptation vector is stored with the profile (it is an embedding too, not audio); enrolling again resets it, and turning `speaker.adapt` off stops folding in but keeps what was learned until the next enrollment.

### 8. What is recorded
Each checked turn publishes `pipeline.speaker` with the turn, who (`owner`, `guest`, `unknown`, `unverified`), the score, the length of the audio and what was done (`allowed`, `limited`, `ignored`). The action log's `actor` (who, §29) is that speaker for the actions of the turn, `api` for local API text, and `owner` as before when recognition is off. `status.get` and the settings page show whether a profile exists, the mode and the last speaker. The journal gets one line per checked turn (who and score). **Audio and embeddings are never logged, published or sent anywhere**; the profile file is the only place an embedding lives, and guests' only in memory.

## Consequences
- With a profile and `limit`, a stranger in the room can ask questions and get answers, and nothing else; the owner can let them do more for an hour with one click.
- It is not a defense against a recording or a clone of the owner's voice, against someone who sounds very like the owner (the measurement above shows how close a similar voice gets), or against a short "yes". The click rules stay exactly as they were; the user documentation says this plainly.
- A false reject (the owner with a bad cold before adaptation catches up, a far microphone) refuses the owner something. The spoken line says why; the owner can lower the threshold, enroll again, or use push-to-talk, which is never checked.
- One embedding per voice command costs about 50 ms of one CPU core for a three-second command, in parallel with the transcription. The model is 38 MB on disk and in memory once loaded.
- Notifications and highlighted text are Read: a stranger in `limit` mode can ask Footman to read the owner's notifications aloud. Someone in the room can usually see the screen too, but a "private read" level is a possible follow-up.
- Follow-ups: named regular guests saved on disk; per-guest levels; a "private read" level; checking speech inside a dictation session; other languages' enrollment sentences.
