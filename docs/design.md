# Footman: Design

Status: **draft**. This document describes the current design. **The reasons behind each decision are recorded as ADRs in [`docs/adr/`](adr/README.md)**; when a decision changes, a new ADR supersedes the old one and this document is updated. Sections marked *TBD* are still open.

## 1. What it is

Footman is an open-source voice layer for your computer. It has two jobs:

1. **Dictation.** Speak, and clean text appears at your cursor. Filler words ("um", "uh", false starts) are removed. Optional speech coaching tracks your habits and suggests exercises.
2. **Assistant.** Say the wake word ("Alfred, …") and Footman acts: it opens things, answers questions, and runs background jobs such as editing code in a project or replying to a message, while you keep typing.

Each user picks a **persona**, which sets the wake word, voice, personality, and how Footman addresses them ("Yes, Master Alex").

## 2. Principles

1. **Small core, everything else is a plugin.** The core listens, understands, decides, acts, and replies. Every integration is a plugin.
2. **Every major part can be swapped.** The OS layer, speech engines, AI providers, workers, and plugins all sit behind interfaces and are chosen in config.
3. **Small and fast.** One Go binary that idles at about 20 MB of RAM. Models load on first use and unload when idle. Common commands skip the AI entirely.
4. **Safe defaults.** It is reachable only from the local machine, audio stays local, and anything destructive or outward-facing needs confirmation. Opening it up to a phone or the network is opt-in.
5. **Easy to install, easy to remove.** One command installs it, and one command removes all of it (see §11).
6. **Borrow small, build focused.** Small, best-in-class dependencies are fine. Heavy frameworks are not.

## 3. Decisions so far

| Topic | Decision |
|---|---|
| Language | **Go** for the product. Python only in the offline voice-training kit and the optional plugin helper (`sdk/python`). |
| OS | **Linux first** (Wayland/KDE; X11 where needed). Windows and macOS later, through the platform interface. |
| AI providers | **Claude** (primary, through Anthropic's Go SDK), **Gemini** (plain HTTP, ADR-0083), **Ollama** and the **OpenAI-compatible** services `openai`, `openrouter`, `lmstudio`, `llamacpp`, `vllm` (plain HTTP, ADR-0082). |
| Worker agents | Built-in tool loop, **Claude Code** (`claude -p`), **Codex** (`codex exec`). Built: Claude Code (ADR-0089); the built-in loop and Codex are not built yet. |
| Speech | `sherpa-onnx` (cgo) for speech detection, wake word, speech-to-text (Parakeet), text-to-speech (Kokoro, Piper) and the speaker check (ADR-0077); `whisper.cpp` (cgo) for speech-to-text on GPUs and in other languages; cloud engines later. Chosen per engine in config, or by hardware (ADR-0024, ADR-0027). |
| Speech placement | **Inside the service** for now, behind interfaces, so engines can move into their own process later. |
| Plugins | Separate processes, in a bubblewrap sandbox on Linux (ADR-0080). Plain MCP servers and Footman plugins (which announce the `footman` extensions in the handshake, §26) adapt to one `Tool` interface. Helpers for authors in Go (`sdk/go`) and Python (`sdk/python`). |
| State | `config.toml` for settings, OS keychain for secrets, folders for plugins, personas, and models, **SQLite** for history, jobs, stats, and the action log. |
| Packaging | **One `footman` binary.** No container for the core. |
| License | **Apache-2.0**. |
| Repo | **Public from day one** (free unlimited GitHub runners), at `github.com/irobinson010/footman`. |
| Web UI | Plain HTML, CSS, and JS, embedded in the binary. No framework or build step. The settings page is built (ADR-0072): loopback only, signed in by a one-time link (`footman ui`), calling the daemon's own API; pages for status, plugins, permissions, settings and the action log, with colour themes kept in the browser. |
| Built-in tools | Compiled in: dictation, the accessibility layer, keys, window and app control, launcher, files, settings, system info, timers (not built yet), web answers, copying to the clipboard and (off by default) running commands for the owner (ADR-0076). Integrations with outside services and apps are plugins. The table in §34 decides each capability (ADR-0046). |
| Notifications | Opt-in notification inbox: on Linux a D-Bus monitor of `Notify` calls only; the last 50 kept 12 hours in memory, never on disk or in logs; read by voice with no AI, announced on arrival when idle, "read it" through the follow-up window; text is untrusted (ADR-0054). |
| Hands-free control | Text-aware editing, clicking by name or number, scrolling, windows and key chords through the platform's accessibility API (AT-SPI2 on Linux; UI Automation and AXUIElement later), with fallbacks for apps that expose nothing. Reading the screen is sensitive: off by default for the AI, never for password fields, always untrusted (ADR-0046, §34). "Read this", "read the clipboard" and "read the terminal" speak highlighted, copied and terminal text locally; only highlighted or copied text can go to the AI, and only with the `selection` or `clipboard` context item (ADR-0070). |
| Personas | The repo ships **original** personas. Users build their own (Alfred, Jarvis, …) locally with the provided tools. See §8. |
| Linux input | Setup binds hotkeys through the GlobalShortcuts portal; on KDE the daemon registers them with KGlobalAccel, because KDE's portal asks again for every new session (ADR-0030). Typing as RemoteDesktop portal keysyms; paste through a data-control clipboard plus portal-sent Ctrl+V, or Ctrl+Shift+V in terminals, with the clipboard restored afterwards (ADR-0022, ADR-0029). See §9. |
| Push-to-talk | Hold the key to talk (release ends the utterance) or tap to talk (end of speech ends it). The microphone is open only while a key records, unless the wake word is on (ADR-0030). |
| Service | A systemd user unit tied to the graphical session, installed and started by setup (ADR-0030). |

## 4. Process model

```
footman (single binary)
├─ footman daemon    per-user background service (systemd user unit on Linux)
│   ├─ pipeline + event bus
│   ├─ job manager
│   ├─ plugin host (mcp | footman adapters)
│   ├─ speech registry   (vad · wake · stt · tts)
│   ├─ llm providers     (claude · gemini · ollama · openai-compatible)
│   ├─ worker registry   (claude-code built · builtin · codex not built yet)
│   ├─ speaker check     (owner's voice profile, ADR-0077)
│   ├─ platform          (linux now; windows / darwin later)
│   └─ local API         (Unix socket for the CLI; the settings page over HTTP on 127.0.0.1; WebSocket and phone later)
└─ CLI   setup · status · say · events · confirm · actions · plugin · persona · voice · models · ui · uninstall · …
```

- It runs **per user**, not system-wide, because hotkeys, typing at the cursor, the mic, and the keychain all belong to the user's desktop session.
- The **web UI** is embedded in the binary and served by the service. Built: the settings page (status, plugins, permissions, settings, action log; ADR-0072). History and the phone client come later.
- **Plugins start lazily** on first use and stop when idle, except an approved plugin with `[run] background = true`, which runs with Footman (ADR-0075).

## 5. Pipeline

```
idle ─wake word / hotkey─► listening ─end of speech─► transcribing ─► routing
routing ─dictation─► clean up ─► insert at cursor ─► idle
routing ─command──► acknowledgement clip ─► fast path │ AI + tools ─► reply ─► idle
                                                       └─ long task ─► job manager ─► idle (immediately)
```

- **Event bus.** Every state change becomes an event. The web UI, phone, logs, and action log all subscribe to it.
- **Fast path.** Simple commands ("open YouTube", "volume up") are matched locally without the AI. Target response time is under 100 ms.
- **Acknowledgement clips.** The persona's pre-generated audio plays instantly while the AI works.
- **AI cost control.** The system prompt and tool definitions are cached between calls, and only the tools relevant to a request are sent (so far: the screen tools only with requests that look like screen work, and tools marked `web_search` left out while the provider searches).

How the walking skeleton (S0-05, `internal/bus`, `internal/core`, `internal/dictation`) fills in the details:
- **Bus semantics.** Topics are typed and named (`pipeline.state`, `jobs.update`, …). Publishing never blocks. Each subscriber has a bounded buffer, and events that don't fit are dropped for that subscriber and counted. A bus-wide sequence number shows any gaps. The local API can subscribe to every topic at once.
- **Only addressed speech is transcribed.** The wake word arms the pipeline, and the next end of speech is transcribed. Speech that ends while nothing is armed is never sent to speech-to-text.
- **Two-stage wake word (ADR-0041).** The spotter is tuned to miss little; each wake it reports is checked by transcribing the audio from just before the wake word, and the turn goes ahead only if the transcript starts with a wake word. Rejected wakes are dropped without a reply (`speech.wake.verify`). Feedback (ADR-0049): a short quiet earcon plays the moment the spotter fires, a softer falling cue plays when the check rejects speech that was not a wake word, the tray shows recording until the command is captured (`speech.wake.earcon`), and the journal logs one latency line per spoken command, never text. `speech.wake.debug` (off by default, not voice-settable) adds what the engine heard to the rejection line. The audio checked starts from a short ring buffer of the raw microphone stream (ADR-0050), so a wake word the VAD clipped or missed is still heard.
- **Push-to-talk (ADR-0030).** The dictation and command keys open the microphone for one utterance. In hold mode, releasing the key ends the utterance, after a 100 ms tail. In tap mode, the VAD's end of speech or a second tap ends it. The recording is trimmed to the speech the VAD found (silence is never transcribed). Speech-to-text is held loaded from the press to the transcript. Without a wake word, the microphone is closed the rest of the time.
- **Latency of the reply (ADR-0051).** The Claude provider asks for `effort: low` on the models that take it (`ai.providers.claude.effort`), because Haiku 5.5 thinks before it answers at its default, medium; it keeps the API key in memory for five minutes instead of asking the keyring on every request. When the wake word is heard, or the command key goes down, the pipeline warms the reply path while the user is still speaking: a speech engine unloaded for being idle is loaded again, the key is resolved and the connection to the API is opened. The first spoken chunk of a streamed reply ends at its first clause break after four words instead of at the end of the sentence, and the text-to-speech engine cuts a first sentence with no comma in front of its first connecting word, so the first piece it must synthesize is short.
- **Short-term memory (ADR-0052).** The AI keeps the last six exchanges (`ai.context.turns`) for ten minutes after the last one (`ai.context.ttl`) across wake-word commands, in memory only, so "open those links" works after an answer. The newest exchange is sent whole; older ones shrink to the words plus a note of the pages they used (titles and addresses), so the cost stays bounded; the cached prefix (system prompt and tools) is unchanged. Untrusted content in a remembered exchange keeps the next request tainted (ADR-0047), so opening pages needs a confirmation, and `open_url` takes up to five pages under one confirmation. "Forget that", "start over" or "new topic", a persona switch and the break-glass stop clear it. This is the layer under the opt-in long-term memory of §18.
- **Notification inbox (ADR-0054).** Opt-in (`notifications.enabled`). On Linux the daemon becomes a bus monitor for `org.freedesktop.Notifications.Notify` calls only and keeps the last 50 notifications other apps post for 12 hours, in memory. Teams is "Teams" whether it came through a browser, an installed web app or a desktop client. "Read my notifications", "what did I miss", "read my Teams messages", "read the last one again" and "clear my notifications" are fast-path commands with no AI (newest first, five at most, then "and N more"). New ones are announced (`notifications.announce`: off, chime, sender, full) when Footman is idle, never during dictation or a command, and not in quiet mode, quiet hours or Do Not Disturb; the announcement ends in "Read it?" so the follow-up window (ADR-0047) takes "read it" with no wake word. The text is untrusted and private: the AI sees it only through the `list_notifications` read tool (which taints the turn), and the action log and logs hold counts and a placeholder, never the text.
- **The AI and the screen (ADR-0046 section 9 and its amendment).** The AI reads the screen through three Read tools, `screen_read`, `screen_find` and `screen_elements`, sent only with requests that look like screen work. Without the `screen` context item they give structure only ("a text field in kate, 3 matches"); with it, redacted snippets (±80 characters, 20 matches, 60 controls, 4,000 characters), marked untrusted, so the rest of the task asks before it clicks, presses or edits. Terminals and password fields are never read. A spoken edit whose target is a description ("replace the sentence about the budget with …") goes to the AI, which finds the passage and replaces it with one `text_replace` call.
- **Commands and the clipboard (ADR-0076).** `copy_to_clipboard` (Act) puts text on the clipboard. "What's my public IP" is a fast-path rule: one HTTPS GET to `net.public_ip_url` (5 s), answered only if the reply is a bare IP address, copied too when the owner says "copy" or "clipboard"; "what's my local IP" reads the interfaces. `run_command` is offered only when `commands.shell` is `ask` or `allowlist` (default `off`, never switched on by voice). Commands run without a shell (argv; `shell` only for pipelines), with no stdin, in the home folder, with Footman's secrets removed from the environment, a timeout, and their process group killed on timeout or the break-glass stop. Output (16 KB, tail kept) is untrusted. The confirmation shows the exact command line; a spoken yes may approve only a short read-only command in an untainted turn; the never-auto-run list, shell lines and any command after untrusted content need a click. The action log records the command line and exit status, never the output.
- **Who is speaking (ADR-0077).** With the owner's voice enrolled and `speaker.mode` not off, each wake-word and follow-up turn's audio is embedded (`speech.SpeakerEmbedder`, sherpa-onnx TitaNet-small, loaded on first use) in a goroutine started with the transcription, and scored against the owner's profile. An unknown voice in `owner-only` mode is dropped before its transcript is published; otherwise the voice rides in the turn's context and `Pipeline.decide` applies the speaker policy before the permission gate. `pipeline.speaker` reports who, the score and the action for each checked turn; the journal logs one line. Enrollment taps the VAD's segments (`Pipeline.TapSegments`), so it uses the same microphone path with no wake word and no transcription.
- **Break-glass first.** The stop phrase is checked right after transcription and before routing, even while another utterance is being handled. Every other utterance is refused as busy until the pipeline is idle again.
- **Long tasks.** The AI hands a long task to the worker by calling a built-in `start_task` tool. Footman replies at once, the pipeline goes back to idle, and the job reports progress on the bus. `start_task` is offered only when a worker is configured; if the worker's program is missing, it says so in plain words (§19).
- **Permission gate.** Every tool call, fast path or AI, goes through the speaker policy and then the gate (`permissions.Gate`), which reads the policy from config and asks for a click or a spoken yes as §29 says (ADR-0038, ADR-0039). Without a gate (tests), read and act tools run and destructive and outward ones are refused, with the refusal shown to the AI.

## 6. Core interfaces

The Go definitions live in `internal/` (ADR-0021); this is the shape. Every method that may block or do I/O takes a `context.Context` first.

```go
// audio/ — PCM shared by platform and speech: float32 samples, 16 kHz mono for speech
type Frame struct { Format; Samples []float32; Offset time.Duration }
type Clip  struct { Format; Samples []float32 }
type Stream interface { Format() Format; Recv() (Frame, error); Close() error } // io.EOF at end

// platform/ — one implementation per OS (build tags: _linux.go, _windows.go, _darwin.go)
type Platform interface {
    Input() Input          // hotkeys, push-to-talk, type/paste at cursor
    Windows() Windows      // active app, list/focus windows
    Launcher() Launcher    // open URL / app / file
    Notifier() Notifier    // notifications (with click actions), tray status
    Clipboard() Clipboard
    Audio() Audio          // mic / speaker devices: Capture → <-chan Frame, Play(Stream)  (Linux: pactl/parec/pacat, ADR-0026)
    Service() Service      // autostart install/remove
    Secrets() Secrets      // OS keychain
    Paths() Paths          // config / data / cache / runtime dirs
}
// Optional extensions, found by type assertion:
//   Input as InputSetup: SetupInput(ctx, binary) installs what names Footman to the desktop
//     (a .desktop file on Linux) and lists files for the receipt; BindHotkeys(ctx, combos)
//     binds exactly those keys (setup, and rebinding).
//   Input as dictation.Layout: Typeable(text) says whether the keyboard layout can type it.

// speech/ — registered by name, chosen in config (Frame, Audio, AudioStream alias audio/)
type VAD interface      { Detect(ctx, <-chan Frame) <-chan Segment }
type WakeWord interface { Listen(ctx, <-chan Frame) <-chan WakeEvent }
type STT interface      { Transcribe(ctx, Audio) (Transcript, error) }
type TTS interface      { Speak(ctx, text string, v Voice) (AudioStream, error) }

// llm/
type Provider interface {
    Chat(ctx, Request) (Stream, error)   // messages + tools; Stream.Recv() yields text deltas, tool calls, Done
    Capabilities() Caps                  // tools, vision, caching, local, context size
}

// plugins/
type Tool interface {
    Spec() ToolSpec        // name, description, JSON schema, Permission, fast-path phrases
    Run(ctx, args json.RawMessage) (Result, error)   // Result.Untrusted marks outside content (§29)
}
type Permission int        // Read | Act | Destructive | Outward (zero value is invalid)

// jobs/
type Worker interface { Start(ctx, Task) (Job, error) }
type Job interface    { ID() string; Status() Status; Updates() <-chan Update; Wait(ctx) (Result, error); Cancel() }

// registry/ — one generic by-name registry, declared per area
var STTs = registry.New[STT]("stt")          // speech.STTs, llm.Providers, platform.Platforms, plugins.Tools, jobs.Workers, …
func init() { speech.STTs.Register("whispercpp", newWhisper) }
stt, err := speech.STTs.New(name, opts)      // opts: registry.Config, decoded into the engine's options
```

Replies (LLM chat, TTS) are **pull streams**: `Recv` until `io.EOF`, then `Close`, which also abandons them early. Continuous inputs (VAD, wake word, hotkeys, capture, job updates) are channels closed when the context ends.

## 7. Acting without stealing the cursor: targets

Only dictation uses the keyboard. Everything else acts through a **target** that doesn't touch your focus:

| Target | Mechanism |
|---|---|
| Focused cursor | Type or paste into the active window (dictation only). |
| Code / project | A worker agent edits files directly. |
| Browser | Its own browser profile, driven through the Chrome DevTools Protocol. |
| Terminal | tmux or the terminal's remote-control API. |
| Apps / services | Their APIs (calendar, Microsoft Graph, …). |

Long tasks become **jobs**. Each job has a status, can be cancelled, sends a notification when done, and is stored in SQLite so it survives a restart.

## 8. Personas

A persona pack is a folder:

```
personas/ashford/
  persona.toml      # name, wake words, address form ("Master {name}"), style settings
  voice.onnx        # TTS voice (~60 MB)
  style.md          # personality prompt for spoken/chat replies
  lines.toml        # acknowledgement / quip lines → pre-generated clips
```

- The persona styles **spoken and chat replies only**. It never touches dictated text, code, or messages sent to other people.
- **Legal boundary.** The public repo ships only original personas, with voices designed from a description, not to sound like a particular actor. Character names (Alfred Pennyworth, Jarvis, Woodhouse) and voices made to imitate real actors are trademark and right-of-publicity risks, and making a voice from a prompt doesn't remove that risk. Users can build such packs for **private local use** with the provided tools, and the repo won't distribute them.
- **Voice creation tooling** produces packs. Planned sources: the ElevenLabs API, the Troupe / Resonance Lab voice pipeline, and the Python training kit.

## 9. Dictation and coaching

- Filler and false-start removal runs locally as a fast cleanup pass, with an optional AI polish.
- **Inserting text** (`dictation.insert`, ADR-0022): `auto` types short single-line text whose characters are all on the current keyboard layout and pastes everything else. On Linux the layout check reads the compositor's keymap, and typing sends the layout's own keysyms at most 1,000 characters/s through one RemoteDesktop portal session. A restore token in the data folder means the permission dialog appears only once. Paste offers the text on the clipboard, marked so clipboard history skips it, and presses the focused app's paste keys through the same session. It puts the previous clipboard back once the app has read it (ADR-0029).
- **Hotkeys** are bound with the desktop. Setup binds the key the user chose, and running setup again rebinds it. If the user later moves the shortcut in the desktop's settings, events still report the configured combination (ADR-0029). On KDE the daemon registers through KGlobalAccel with the stored key, so no dialog appears at login. A key another app holds is reported in `footman status` without stopping the other keys (ADR-0030).
- Opt-in **speech coaching** (`coaching.enabled`, off by default; ADR-0086): for each of the owner's spoken dictations, only numbers are kept in `footman.db`: words, speaking time and pace, filler words (`coaching.fillers`; ordinary words such as "like" only where set off as fillers), corrections right after it (scratch that, undo, replace), long pauses and sentence length. Never the text or the audio. With a voice profile only the owner's dictation counts (push-to-talk always does). Kept `coaching.retention_days` (90); `footman coaching forget` or the settings page deletes them. "Alfred, how was my dictation this week" gives a short spoken summary with one tip, as does the Speech coaching card on the settings page; "give me a dictation exercise" gives a sentence to read, scored on pace, fillers and words heard ("how did I do").

## 10. State and files

| What | Where |
|---|---|
| Settings, enabled plugins, chosen persona and providers | `<config>/config.toml` (hand-editable, reloaded on change) |
| API keys and tokens | OS keychain |
| Plugins, personas, models | `<data>/{plugins,personas,models}/` |
| History, jobs, coaching stats, action log | `<data>/footman.db` (SQLite, pure Go, no server) |
| Pre-generated clips and other derived files | `<cache>/` |
| Socket | `<runtime>/footman.sock` (`$FOOTMAN_SOCKET` overrides it) |
| Install receipt | `<data>/install-receipt.json` |

On Linux these follow the XDG folders: `~/.config/footman`, `~/.local/share/footman`, `~/.cache/footman`, and `$XDG_RUNTIME_DIR` (or `/tmp/footman-<uid>`, created 0700, when it is unset). Other OSes get their native locations through `Platform.Paths()`. The CLI works out the socket path without loading a platform, the same way `Platform.Paths().Runtime()` does (ADR-0025).

Privacy: transcript storage can be turned off, and retention is configurable (for example, delete after 30 days).

## 11. Install and uninstall

**Install:** download the binary or run the install script, then `footman setup`. Setup detects the hardware, downloads models (with checksums), asks for a provider and persona, stores keys in the keychain, and registers the autostart service. Models are fetched with `footman models fetch` into `<data>/models`, checked against pinned SHA-256s and recorded in the receipt; setup calls it for the engine it picked, then warms up the GPU and benchmarks the GPU against the CPU, and picks the CPU (writing `speech.stt.accelerator = "cpu"` with a comment) if the GPU is slower. It works offline when the models are already there (ADR-0028).

**Desktop integration.** Where the platform's Input implements `InputSetup`, setup also installs the files that name Footman to the desktop, binds the push-to-talk keys (dictation, then commands, each on its own), and asks for permission to type and paste, so that dialog appears during setup rather than at the first dictation. On Linux the file is `io.github.irobinson010.Footman.desktop`, and the receipt also lists the RemoteDesktop restore token (ADR-0029, ADR-0030).

**Service.** On Linux this is the systemd user unit `~/.config/systemd/user/footman.service`. It runs `footman daemon` with the graphical session and restarts it if it fails. Setup installs, enables and (re)starts it as its last step. Uninstall stops, disables and removes it (ADR-0030).

**Install receipt.** Every file, folder, service unit, keychain entry, and model Footman creates is recorded in `install-receipt.json`. Plugin installs add to it. Uninstall works from this receipt, so it removes exactly what was installed and nothing else. Each entry has a kind (file, folder, tree, model, service, secret) and a group (the headings below); secret values are never recorded. Folders are removed only when empty, so files Footman did not install are left and reported (ADR-0023).

**`footman uninstall`** (also offered by the install script):

1. Stops the service and removes autostart.
2. Lists what will be removed, grouped and with sizes:
   ```
   Program        footman binary, service unit                    24 MB
   Models         whisper-turbo, kokoro, wake-word                1.9 GB
   Config         config.toml, enabled plugins, personas list      4 KB
   Data           history, jobs, coaching stats (footman.db)      12 MB
   Personas       ashford, alfred (yours)                         130 MB
   Secrets        3 API keys in the OS keychain
   Cache          pre-generated clips                              40 MB
   ```
3. Asks what to keep:
   - **Remove everything**: keeps nothing (keychain secrets still need step 4).
   - **Keep config and data**: keeps config, history, and personas, and removes the program, models, and cache. Reinstalling picks up where you left off.
   - **Keep config only.**
4. Removes keychain secrets only with an explicit, separate confirmation.
5. Prints a summary of what was removed and the path of anything that was kept.

Non-interactive flags: `--purge` (everything, secrets included, no questions), `--keep-config`, `--keep-data`, `--remove-secrets` (the explicit confirmation for step 4), `--dry-run` (changes nothing, service included), `--non-interactive`. With no terminal and none of `--purge`, `--keep-config` or `--keep-data`, uninstall refuses to guess. When data is kept, the receipt is kept too and rewritten to list only what remains (ADR-0023).

**Setup flags:** `--name`, `--persona`, `--provider`, `--api-key-stdin` (the key is never a flag), `--hotkey` (default F8, ADR-0022), `--no-service`, `--skip-models` (no model download, warm-up or benchmark), `--screen-control` (turn on the accessibility service, ADR-0062), `--non-interactive`. Run on a terminal, setup asks for whatever was not given, and after the microphone check offers to enroll the owner's voice (ADR-0077).

`footman plugin remove <name>` works the same way at a smaller scale and asks whether to keep the plugin's data (`--keep-data`, `--delete-data`). `footman persona remove <id>` removes an installed pack.

## 12. Containers and sandboxing

- **The core runs natively, not in a container.** It needs the desktop session, mic, GPU, keychain, home folder, and the ability to launch apps. A container would have to be opened to all of these, which defeats the point, and on Windows and macOS Docker runs in a VM with no desktop access at all.
- **Sandboxing** for risky work: plugins run under `bubblewrap` on Linux with access to only what their manifest asks for (`plugin_host.sandbox`, the manifest's `sandbox = "auto" | "always" | "never"`; built, ADR-0080, §26). Worker jobs are not sandboxed yet; they run in a git worktree with Claude Code's own permissions restricted (ADR-0089).
- Containers are fine for **remote components** (for example Ollama on another host) and for **reproducible builds**.

## 13. Remote and mobile access (later phase)

These are planned extras, not part of the core.

1. **Phone web app.** The phone's browser connects directly to the desktop's web UI.
2. **Native phone app.** It runs Footman on the phone for phone-side actions, and can also send commands to the desktop ("on my computer, …").

Reaching the desktop from outside the home network needs a tunnel or private network such as Cloudflare Tunnel, Twingate, or Tailscale. This is an **optional feature**, off by default.

## 14. Permissions and the action log

Both are configurable in settings:
- **Confirmation policy per permission level** (Read, Act, Destructive, Outward), with a per-plugin override (`[plugins.<id>.permissions]`, ADR-0081). An override only replaces the policy for that plugin's tools: the untrusted content rule, the question every call of an unapproved plugin asks, click-only Destructive and the speaker limits (§29) still apply on top. Each installed plugin's overrides are on the settings page's Plugins and Permissions pages; tightening one works by voice ("set the email plugin's outward actions to never"), loosening one needs a click.
- **Whether the action log is on**, and how long entries are kept.

## 15. Docs and optional components

The docs have separate paths for each kind of user, so no one has to read about parts they don't use:
- **Users:** install, set up, and use it.
- **Voice creators:** build persona voices. This needs the **optional** voice kit. Nothing voice-training related is installed unless asked for.
- **Plugin authors:** the plugin spec and examples.
- **Contributors:** architecture, build, and tests.

Diagrams go in `docs/diagrams/`, with PDF exports committed (tool *TBD*).

## 16. Testing

- **Fast by default.** `go test ./...` runs in seconds with no GPU, no network, no desktop, and no API keys.
- **Fakes at every interface** (Platform, STT, TTS, Provider, Worker, plugin host) let pipeline tests run end to end in memory.
- **Fixtures:** recorded AI responses, short audio clips, and golden files for text cleanup.
- **Opt-in integration tests** behind build tags (`integration`, `live`, `atspi_live`; the local engines need `native`) for real models, a real desktop, and real APIs. They run manually or on a schedule, never by default.
- **Quality evals are separate from tests**: routing accuracy, cleanup quality, and persona tone are measured with a small eval set, not pass/fail unit tests.
- **CI:** `go vet`, a linter, unit tests on Linux, and a cross-compile check for Windows and macOS, so the platform interface stays honest before those platforms exist.

## 17. Interaction decisions

**Simple now, smart later.** Many features ship first as a simple, rule-based version (the **simple** tier) and later get an AI-assisted version (the **smart** tier) behind the same interface.

| Area | Simple | Smart (later) |
|---|---|---|
| Dictation vs. command | Wake word followed by "dictate" or "write" and some text is dictation; "write" alone, "take a note" and the like start a hands-free dictation session ([ADR-0045](adr/0045-voice-started-dictation.md)); anything else is a command. Separate hotkeys for each. | A small, fast AI classifies the intent. |
| Mid-dictation commands ("new paragraph", "scratch that", "all caps") | Fixed phrase list. | Understood from context. |

- **Dictation formatting (simple tier, [ADR-0032](adr/0032-dictation-commands-and-code-mode.md)):** spoken "new line", "new paragraph", punctuation, "scratch that", "all caps … end caps" and a "literal" escape, from per-language phrase lists. In a terminal, or after "command mode", **code mode** turns "ps space dash aux" into `ps -aux`. Footman never presses Enter in a terminal.
- **Voice-started dictation ([ADR-0045](adr/0045-voice-started-dictation.md)):** "Alfred, write" (or "dictate", "take a note", "start dictation") starts a session in which every utterance is typed into the focused app with no wake word, until "stop dictation", "end dictation", "that's all", "Alfred, stop" or `dictation.idle_timeout` (60 s). Whole-utterance commands move and edit through key presses: "go to the end/start", "end/start of line", "select all", "undo", "redo", "press enter/tab/escape", "save". "Write in a new note/document" creates a timestamped file in `dictation.notes_dir`, opens it in the default editor and dictates into it; "open <file> and write" finds a file by name and, if several match, reads out the top three to pick by number. Terminals keep the ADR-0032 rule: no Enter, not even "press enter". When speech-to-text mishears a start phrase the AI can start the session itself with the `start_dictation` tool (Act, so confirmed after untrusted content; offered only with the always-on microphone).
- **Push-to-talk:** both hold-to-talk and tap-to-start / tap-to-stop. **The wake word stays a top priority**, so everything can be done by voice alone.
- **Everything is configurable by voice.** Every setting can be changed by voice ("Alfred, turn on quiet mode"), as well as from the settings page or by editing `config.toml`. Footman can also explain where a setting lives and what it does.
- **Replies:** spoken in the persona's voice **and** shown as a desktop notification by default (`replies.speak`, `replies.notify`). Quiet mode and quiet hours silence the speech but keep the notification ([ADR-0042](adr/0042-persona-replies-spoken-and-shown.md)).
- **False wakes:** if no clear command follows the wake word, it is dropped silently.
- **Languages:** English at launch. Spanish and Japanese are planned later, including a language-practice use case. Strings and command phrase lists are per-language from day one.

## 18. Privacy, providers, and memory

- **Offline mode** is supported: Ollama or another local OpenAI-compatible server plus local speech. A **local-first** mode is decided, where it stays local unless you explicitly ask it to use the cloud ("ask the cloud model…"); until that phrase is built it behaves like offline.
- **Built: Ollama and the OpenAI-compatible providers (ADR-0082).** `ollama` (native `/api/chat`) and `openai`, `openrouter`, `lmstudio`, `llamacpp`, `vllm` (Chat Completions), streaming, with tools and usage. In `offline` and `local-first` (`ai.mode`) the dialer refuses any address that is not loopback or private, after DNS and with no proxy; local-first is as strict as offline until "ask the cloud model…" is built.
- **Built: the Gemini provider (ADR-0083).** Plain HTTP streaming with function calling; the key goes only in a header, never in a URL; with `ai.web_search` on, Google Search grounding is the web search on Gemini 3 models (default `gemini-3-flash-preview`), and grounded replies are untrusted.
- **Context sharing** (window title, clipboard, selection, and `screen`: text and element names read through the accessibility layer, ADR-0046) is off by default and enabled per item. The exception is **`system`**: coarse facts about the machine (OS, desktop, hardware, locale, time zone) and the current time, on by default so answers fit this computer; no names, paths or content ([ADR-0043](adr/0043-system-context-and-status-tool.md)). The AI can also look at what the machine is doing now with the read-only `system_status` tool (process names only, never command lines). There are two separate policies: what the **local** AI may see (can be "everything") and what **cloud** AI providers may see (a specific allow list).
- **Short-term conversation memory** (the last few exchanges, ten minutes, RAM only, never saved or logged) is on by default and is separate from the opt-in memory below (ADR-0052). "Start over" clears it.
- **The notification inbox** (ADR-0054) is off by default. Once on, the last 50 notifications other apps posted are held in RAM for 12 hours, never saved or logged (only counts are), and forgotten when it is turned off.
- **Memory** is opt-in, and can be viewed, edited, and deleted from the web UI **and by voice** ("what do you remember about me?", "forget that"). Not built yet: `memory.enabled` is reserved, nothing reads it and the settings page does not show it.
- **Cost guardrails:** a monthly cap per provider. Footman warns as you approach it, then **asks when to remind you next**, so you don't get constant alerts. Built (ADR-0088): the cap and the warning (a notification at `warn_at`, once a month) work; at the cap Footman stops using that provider until next month and says so in plain words. Not built yet: asking when to remind you next.

## 19. Jobs and plugins

- Up to **2 simultaneous jobs** by default (configurable); more are queued.
- **Code-edit jobs** run on a new branch or worktree and show the diff before finishing (on by default, configurable).
- **Built: the Claude Code worker and the queue (ADR-0089).** `claude -p` runs with restricted permissions (only file tools: no shell, no network tools, no MCP servers, hooks, skills or project settings) in a fresh git worktree of the project, on a new branch; the diff goes on the job's final update and nothing is committed, merged or pushed. At most `jobs.max_concurrent` jobs run, the rest wait in order. Without the `claude` program, `start_task` says background work isn't available. **Not built yet:** the `builtin` and `codex` workers, keeping jobs across a restart, and approving a merge by click.
- **Plugin trust:** when a plugin is installed, Footman shows the permissions it requests and asks for approval (in the terminal, or on the settings page for plugins that come with Footman). Plugins run in the sandbox by default where it works (ADR-0080).
- **Plugin host (ADR-0053, ADR-0056, ADR-0058, ADR-0080, ADR-0084).** Built: the host core of §26 (manifest, MCP over stdio, lazy start, idle stop, crash backoff), `footman plugin install | setup | enable | disable | remove | list` (from a name, a folder, an https archive, a git commit or an existing MCP server), approval that sets how tools are confirmed, the bubblewrap sandbox and per-plugin policy overrides (ADR-0081). Plugins under development load from `plugin_host.dev_dir` and `plugin_host.dev_enabled`, and every call of their tools asks unless they also have a matching install approval.

## 20. Diagrams

- **Mermaid** is the in-repo source of truth. It renders natively on GitHub, so it stays the most up to date.
- **Lucidchart** produces polished versions, exported to PDF in `docs/diagrams/`, refreshed at major releases or about monthly when there are big changes.

## 21. Name

**Footman.** The binary, repo, and Go module are `footman`. Names checked on 2026-11-24: GitHub, Homebrew, crates.io, and Go module paths are free; PyPI and npm are taken by unrelated packages, which is irrelevant for a Go binary. "Majordomo" was dropped because it collides with an existing home-automation voice project. **A trademark search (USPTO, plus EUIPO if needed) is still to do before public launch.**

## 22. TTS strategy (risk area: prototype early)

The goal is a voice that sounds good, starts speaking in near real time, and needs little hardware.

1. **Distill big into small.** Offline, a large, high-quality voice source (ElevenLabs, or Troupe's S2 Pro pipeline) generates 1–3 hours of speech in the target voice. A **small, fast model** is then fine-tuned on that data, so the big model is never used at runtime. Candidates for the small model:
   - **Kokoro / StyleTTS2** (~82M parameters): the best quality for its size.
   - **Piper / VITS** (~20–60M parameters): the lightest, and it runs in real time on a CPU.
2. **Pre-generated clips** for frequent lines (acknowledgements, quips), made with the big model at full quality. They play instantly and give the best quality where it's most noticed.
3. **Streaming.** AI output is spoken sentence by sentence, so Footman starts talking before the full reply is ready.
4. **Optional cloud voice** (ElevenLabs streaming) for users who want top quality and will pay for it.
5. **A bake-off before committing**, in the spirit of Troupe Sprint 0. Measure time to first audio, how fast it generates relative to real time, RAM and GPU memory, and blind listening scores on several candidate small models.
6. **Licensing check.** Confirm the license of each voice source's outputs and model weights before training on them. Some prohibit training other models, and some model weights are non-commercial only.

## 23. Wake words

- **Early milestone:** wake-word detection built into the core (openWakeWord / sherpa-onnx keyword spotting) using **ready-made models** for a starter set of names. This comes right after dictation and is a high priority.
- **Later:** a **wake-word training kit** that lets users train a custom wake word per persona from synthetic samples (many TTS voices plus background noise). It will reuse existing tooling from the user's other repos (Troupe / Resonance Lab), so it is ported rather than built from scratch.

**Input level (ADR-0035).** Input level is the main wake-word risk in real rooms (#8). Captured frames go through a small pure-Go level normaliser (`audio.AGC`) before the VAD and wake-word engine: target RMS -20 dBFS, slow attack (0.3 s) and release (2 s), a noise gate at -50 dBFS that holds the gain instead of raising it, a gain cap (`audio.agc_max_gain_db`, default +24) and a peak guard that never clips. `audio.agc` is on by default. `footman mic check` (also offered at the end of `footman setup`) lists input sources, listens for 5 s without storing anything, shows a live meter and peak/RMS, warns when the level is too low, and saves the chosen source as `input.microphone`. `audio.prefer_echo_cancel` (default off) picks an echo-cancelling source when the microphone is `default`.

## 24. Repo layout and build (draft)

```
footman/
├─ cmd/footman/              single binary: CLI + `footman daemon`
├─ internal/                 everything private to the binary (free to refactor)
│  ├─ core/                  pipeline state machine, router (simple → smart tiers)
│  ├─ bus/                   event bus
│  ├─ dictation/             filler cleanup, mid-dictation commands, insertion
│  ├─ jobs/                  Worker and Job interfaces · claudecode/ · fake/ (workers builtin, codex not built yet)
│  ├─ permissions/           permission gate, confirmations, action log
│  ├─ persona/               pack loading, address forms, clip cache
│  ├─ config/                TOML schema, load/validate/watch, voice-settable keys
│  ├─ store/                 SQLite + migrations
│  ├─ api/                   local JSON-RPC API over the Unix socket
│  ├─ webui/                 the settings page's HTTP server (127.0.0.1); embeds web/
│  ├─ audio/                 PCM primitives shared by platform and speech
│  ├─ registry/              generic by-name registry used by every swappable area
│  ├─ install/               setup wizard, install receipt, uninstall
│  ├─ platform/              interfaces · linux/ · fake/ (windows/, darwin/ later)
│  ├─ speech/                interfaces · sherpa/ · whispercpp/ · accel/ · models/ · fake/ (cloud engines later)
│  ├─ speaker/               speaker recognition: enrollment, profile, policy (ADR-0077)
│  ├─ llm/                   interface · claude/ · gemini/ · ollama/ · openai/ (and compatible) · llmnet/ (ai.mode dialer) · fake/
│  └─ plugins/               Tool interface · host/ · manifest/ · install/ · sandbox/ · fake/
├─ plugins/                  first-party plugins: signal, email, calendar, websearch, claude-sessions
├─ sdk/go/                   public: helpers for writing footman-protocol plugins
├─ sdk/python/               public: a thin helper over the official MCP Python SDK
├─ web/                      web UI (embedded with go:embed)
├─ personas/                 shipped original personas (ashford, klaus, lucy, pettigrew)
├─ voicekit/                 optional, Python: voice + (later) wake-word training
├─ testdata/                 audio clips, recorded LLM responses, golden files
├─ docs/  {users/, voices/, plugins/, contributing/, design.md, diagrams/}
├─ scripts/install.sh
└─ .github/workflows/
```

- **One pattern everywhere:** each swappable area is `area/` (the interface) plus one subpackage per implementation plus `fake/`. Implementations register by name in the area's `registry.Registry`, and config picks one (ADR-0021).
- **The public surface is the protocols, not Go packages.** Plugins talk over the plugin protocol, and clients talk over the local API. Only `sdk/` is a public Go package. Everything else stays in `internal/`, so it can be refactored freely.
- **Built-in tools** (launcher, settings, system info, and the base capabilities listed in §34; timers later) are compiled in, behind the same `Tool` interface as external plugins. The hands-free layer is `internal/platform/*/accessibility` (the OS backend), `internal/textedit` (pure Go) and `internal/handsfree` (grammar and tools), ADR-0046.
- **Hardware acceleration is chosen at runtime, not at build time.** Each local speech engine reports the accelerators it supports. The daemon detects the hardware at start and picks the best option by the ADR-0024 table (`speech.stt.engine = "auto"`); the user can override engine, model and accelerator in config. Setup runs a short benchmark of the GPU against the CPU and picks the CPU if the GPU is slower (ADR-0028). With `accelerator = "auto"`, a GPU engine that fails to open at start (a full GPU, a broken driver) falls back to the CPU choice with a warning (also when an idle reload finds the GPU full; each reload tries the GPU first), shown in `footman status`; an explicit `gpu`, `vulkan` or `cuda` still fails loudly (ADR-0048). whisper.cpp is built with its GPU backends as plugins, so one binary loads CPU, Vulkan or CUDA at run time (ADR-0027):

  | Hardware | Accelerator path |
  |---|---|
  | NVIDIA GPU | CUDA (ONNX Runtime / whisper.cpp) |
  | AMD GPU (Linux) | Vulkan (whisper.cpp); ROCm where installed |
  | Intel GPU / NPU | Vulkan; OpenVINO later |
  | Any GPU on Windows | DirectML (ONNX Runtime); Vulkan |
  | Apple Silicon (M-series, MacBook Air included) | Metal / CoreML |
  | Snapdragon / other NPUs | later (QNN), CPU arm64 meanwhile |
  | No usable GPU | CPU (AVX2 on x86, NEON on ARM), with smaller models picked automatically |

  The speech-to-text interface allows more than one engine (sherpa-onnx and whisper.cpp). whisper.cpp's **Vulkan** backend is the universal GPU path for AMD, Intel, and NVIDIA.
- **Release targets:** linux/amd64, linux/arm64, darwin/arm64, windows/amd64, windows/arm64. Public repos get free GitHub runners for Linux (x86 and ARM), Windows, and macOS, so every target can be built and tested natively in CI. Today CI tests on Linux (x86 and ARM) and cross-compiles the Windows and macOS targets.
- **Native and pure-Go builds:** the local speech engines need cgo and are compiled with `-tags native` (`make native`), which links whisper.cpp (built by `scripts/native/whispercpp.sh`) and sherpa-onnx's prebuilt libraries; releases ship them in `lib/footman/` beside the binary (ADR-0027). Without the tag the build is pure Go: cloud speech only, tiny, builds for any OS, and is what `go test ./...` uses.
- **Releases** via GoReleaser (not set up yet), which builds binaries for each OS and architecture, checksums, and later the `.deb`, AUR, and Homebrew packages.

## 25. Phases (draft)

Each phase has **exit criteria**, so it's clear when it's done.

**Phase 0: Foundations and spikes**
- Repo skeleton, interfaces, fakes, config, store, bus, and CI.
- Spikes that prove the risky parts before building on them:
  1. A global hotkey and typing at the cursor on KDE Wayland.
  2. Speech-to-text latency on CPU vs. GPU, covering CUDA and Vulkan (sherpa-onnx and whisper.cpp).
  3. A start on the TTS bake-off (runs in parallel with the other work).
- *Exit:* `go test ./...` passes in under 10 s; the spikes have answered each question with numbers.

**Phase 1: Dictation MVP**
- Hold-to-talk and tap-to-talk, speech detection, speech-to-text, simple filler cleanup, simple mid-dictation commands, and typing at the cursor.
- `footman setup` and `footman uninstall` (with the install receipt), the systemd user service, and `footman status`.
- *Exit:* dictation works in a terminal, browser, and editor on KDE Wayland. Text appears within about 1 s after a 10-second utterance. Idle RAM is under 50 MB with no models loaded. Uninstall leaves nothing behind.

**Phase 2: Wake word and voice commands (simple tier)**
- Wake word with ready-made models, the simple router, fast-path commands, and settings by voice.
- The AI provider interface with Claude, a basic persona (style, address form), TTS (the bake-off winner) with the clip bank, the permission gate, and the action log.
- *Exit:* "Alfred, open YouTube" works hands-free with spoken acknowledgement in under 300 ms; false wakes are under 1 per hour of normal room noise.

**Phase 2b: Hands-free control** (planned as "Sprint 4: hands-free", ADR-0046, [`sprints/sprint-04.md`](sprints/sprint-04.md))
- The accessibility layer: find, select, replace and insert text by voice; click by name or number; scroll; switch windows and apps; press key chords; fallbacks for apps without accessibility; files by name.
- The plugin host (ADR-0005) starts in parallel, because it needs no desktop, and is the prerequisite for every plugin in §34.
- *Exit:* the acceptance run in the sprint plan passes on the owner's desktop by voice alone, with no mouse or keyboard.

**Phase 3: Assistant and jobs**
- The tool loop and job manager, with Claude Code and Codex workers.
- The plugin host (footman and MCP protocols), built-in plugins (disk report, web search), memory, cost guardrails, and the web UI.
- *Exit:* a background code edit (on a new branch, with a diff shown) runs while the user keeps typing; an MCP server and a footman-protocol plugin both work.
- *Status:* built: the tool loop, the plugin host with both protocols, install, approval and the sandbox, the first plugins (§26), the Go and Python SDKs, the settings page, and the Claude Code worker and job queue (ADR-0089). Not built: the builtin and Codex workers, job persistence, memory and cost guardrails.

**Phase 4: Providers and smarts**
- OpenAI, Gemini, and Ollama providers; offline and local-first modes; the context-sharing policies.
- Speech coaching, and the smart tier (AI-based intent routing and mid-dictation commands).
- *Status:* built: the Gemini, Ollama and OpenAI-compatible providers (ADR-0082, ADR-0083), offline mode enforced where the bytes leave, and the `context.local` / `context.cloud` policies, and speech coaching (ADR-0086). Not built: "ask the cloud model…" for local-first and the smart tier.

**Phase 5: Reach**
- The phone web app, remote access via a tunnel, the voice kit, and the wake-word training kit.
- Spanish and Japanese; Windows and macOS ports; packages.

## 26. Plugins (draft)

### Protocol: one wire format, MCP plus Footman extensions

Both plugin kinds speak **JSON-RPC 2.0 over stdio**, using MCP's message shapes (`initialize`, `tools/list`, `tools/call`, progress notifications). A Footman-native plugin is an MCP server that also announces the Footman extensions in its handshake:

```json
"capabilities": { "experimental": { "footman": { "version": 1 } } }
```

That handshake field is the "header" that says which kind it is. The core has **one plugin client**; plain MCP servers work unchanged and simply don't get the extensions. Plugin authors can use any MCP SDK, in any language.

**Footman extensions** (only for plugins that announce them):

| Method | Direction | Purpose |
|---|---|---|
| `footman/confirm` | plugin → core | Ask the user yes/no (by voice or UI) mid-task. |
| `footman/notify` | plugin → core | Show a notification or speak a short status line. |
| `footman/job` | plugin → core | Promote a long tool call to a background job with status and cancel. |
| `footman/events.subscribe` | plugin → core | Receive bus events (needs the `events` permission). |

### Manifest: `footman.toml` in the plugin folder

```toml
[plugin]
id = "troupe"                        # unique, lowercase
name = "Troupe"
version = "0.1.0"
description = "Queue and monitor audiobook renders on a Troupe server"
license = "Apache-2.0"
footman = ">=0.1"                    # compatible core versions

[run]
command = ["./bin/troupe-plugin"]    # or ["uvx", "some-mcp-server"], ["npx", …]
idle_timeout = "5m"
platforms = ["linux", "darwin", "windows"]

[permissions]                        # requested; the user approves at install
network = ["troupe.example.com:8443"]  # hosts, or "any"
filesystem = { read = [], write = [] }
desktop = false                      # type at cursor, read windows/clipboard
events = false                       # subscribe to the event bus
sandbox = "auto"                     # auto | always | never

[config]                             # schema → web UI form + voice-settable keys
url   = { type = "string", required = true, description = "Troupe server URL" }
token = { type = "secret", description = "API token" }   # stored in the OS keychain

[[tools]]                            # per-tool metadata (optional for MCP servers)
name = "queue_render"
permission = "act"                   # read | act | destructive | outward
phrases = ["render {book}"]          # optional simple-tier fast-path triggers
```

### Permission mapping for plain MCP tools

Each tool's permission is set in this order (the first one that applies wins):
1. A `[[tools]]` entry in the manifest.
2. The user's override.
3. The MCP tool's annotations: `readOnlyHint` → read, `destructiveHint` → destructive, `openWorldHint` → outward.
4. Otherwise **act**.

Annotations are hints from the plugin, so they can only be trusted as far as the plugin's install approval and sandbox allow. A plugin that is not approved (a development plugin with no matching install record) is never below act, whatever it declares (ADR-0058).

### Lifecycle

- **Install** from a release archive URL (prebuilt binaries per platform, with sha256), a git URL, a local path, or a package-runner command (`uvx` / `npx`) for existing MCP servers. Footman shows the requested permissions and asks for approval (ADR-0056, ADR-0084). Each install is recorded in the install receipt.
- **Tool metadata is cached at install**, so routing never has to start a plugin just to see what it offers.
- **Lazy start** on first use, **idle shutdown**, and a **crash restart** with backoff. A plugin that keeps crashing is disabled, with a notification.
- **Tool selection:** only the tools relevant to a request are sent to the AI (matched from plugin and tool descriptions), so many installed plugins don't bloat every prompt. Not built yet: today every enabled plugin's tools are sent, except those marked `web_search` while the provider searches.
- **Data:** each plugin gets its own data folder; removing a plugin asks whether to keep that folder.

### Built: the host core (ADR-0053)
- **Packages:** `internal/plugins/manifest` (strict `footman.toml`, errors name the line) and `internal/plugins/host` (launch, MCP client, cache, lifecycle).
- **Handshake:** `initialize` offers `experimental.footman = {version = 1, extensions = []}`; the plugin's own `experimental.footman.version` marks a Footman plugin, absent means a plain MCP server. the `footman/*` extensions are in ADR-0058.
- **Cache:** `tools/list` and the handshake result are cached in `<data>/plugins/<id>/tools.json` for the plugin's id, version, manifest text and program, so loading never starts a plugin that has a valid cache.
- **Lifecycle:** lazy start; idle stop after `idle_timeout`; stop is stdin close, SIGTERM, SIGKILL; a crash backs off 1 s, doubling to 1 minute; three consecutive crashes switch the plugin off with a notification; 15 s handshake and 60 s call timeouts, with MCP cancellation; stderr goes to the journal as `plugin <id>: ...`.
- **Environment:** a plugin inherits only `PATH`, `LANG`, `LC_ALL` and `TZ`; `HOME` is its own data folder (`<data>/plugins/<id>/data`).
- **Tools the AI sees:** `<plugin>__<tool>`, results always untrusted. A plugin without a matching approval is never below Act and gets `AlwaysConfirm`, which makes the gate ask even when the policy is `auto` (ADR-0058, below).
- **Where Teams would plug in (routes 1 and 2 built by ADR-0087; the screen route not built):** core-mediated `footman/` extensions announced in the handshake, namely window and app detection for desktop app versus Brave web app, the accessibility layer for acting on the screen, notifications and confirmation for the device-code prompt, and a secrets method limited to the plugin's own keys; Microsoft Graph itself is plain HTTP in the plugin under its `network` permission. See ADR-0053 section 8.

### Built: permissions and the extensions (ADR-0058)
- **Approved plugins are trusted to their declared levels.** A plugin installed with `footman plugin install` whose manifest and program still match its approval record runs Read tools without asking, follows `permissions.act` for Act, still reads back and asks for Outward ("Send to Kate: ...?"), and keeps Destructive click-only. A development plugin keeps `AlwaysConfirm` and the Act floor unless it also has a matching record. Results stay untrusted (ADR-0015).
- **Mapping order:** the manifest, the user's override, MCP annotations (`readOnlyHint`, `destructiveHint`, `openWorldHint`), else Act. Per-plugin policy override: `[plugins.<id>.permissions]` with `read`, `act`, `destructive`, `outward` set to `auto`, `confirm` or `deny` (ADR-0081). The table is Footman's: a manifest's `[config]` may not declare `permissions` or `enabled`.
- **Extensions** announced in `initialize` (`extensions` lists full method names): `footman/confirm` through the click broker, `footman/notify` (a notification, or a spoken line when Footman is free; rate-limited), `footman/events.subscribe` (needs `[permissions] events = true`; events `wake` and `inbox.changed`). `footman/job` is not offered yet.
- **Phrases:** `[[tools]].phrases` become fast-path rules after the built-in ones; they run the tool through the gate and can never shadow a built-in command (`stop`, `cancel everything`, `open {site}`, `read my messages`, ...).

### Built: install and setup (ADR-0056)
- **One command:** `footman plugin install <name|path>` shows what the plugin is and asks for, in plain words, and asks y/N. It then fetches the programs the plugin needs, asks for its settings, runs its setup step, caches its tools, records the approval in the plugin's `install.json` and the install receipt, and switches it on. It takes effect when Footman restarts, which happens for you when it runs as a service.
- **Manifest:** `[[requires]]` (a program, how to check it, and per-platform downloads with a pinned sha256), `[setup]` (an interactive command the plugin owns) and `prompt` on `[config]` keys. See docs/plugins/README.md.
- **Folders:** `<data>/plugins/<id>/{app,deps,data}`, `tools.json`, `install.json`. Required programs live only in `deps/`, which the host puts first on the plugin's `PATH`: never `~/.local/bin`, never `sudo`, never a system package.
- **Settings contract:** secrets go to the OS keychain as `plugin.<id>.<key>`, the rest to `[plugins.<id>]`; at start the host gives the plugin only its own keys as `FOOTMAN_CONFIG_<KEY>` environment variables.
- Approval changing how tools are confirmed is built (ADR-0058), and so are the sandbox (ADR-0080) and install from an address, git or an MCP server (ADR-0084, below).

### Built: install from an address, git or an existing MCP server (ADR-0084)
- **An archive at an https address** needs its SHA-256 (`#sha256=<hex>` or `--sha256`); without one nothing is downloaded, and a mismatch keeps nothing. Unpacking refuses the whole archive for an absolute path, a `..` part, a link or hard link that leads out, a device or pipe, a duplicate, or more than 1 GiB or 20,000 entries; links inside are left out, never made.
- **A git repository at a full commit id** (`git+https://.../x.git@<commit>`); a branch or tag is refused. Git runs with no hooks, none of the owner's git settings, links checked out as files, https only, depth 1 at the commit, stopped past 256 MiB fetched; a 64-character commit gets a SHA-256 repository. Submodules are listed in the approval and fetched only with `--submodules`.
- **Nothing fetched is built**; an update must come from the same kind of source, so a plugin from elsewhere never inherits an installed one's settings and secrets.
- **Existing MCP servers:** `footman plugin install mcp:npx:<package> -- <args>` (or `mcp:uvx:`). The owner chooses the network and folders first; npm (`--ignore-scripts`) or uv (`--no-build`) installs the exact version into the plugin's own `deps/`, in the sandbox with the network and nothing else of the owner's; the server is started once as it will run to list its tools; Footman makes its manifest. At run time there is no package runner, cache or network unless the owner gave it.
- **Levels for a made manifest:** Act, or Destructive or Outward from `destructiveHint` or `openWorldHint`; a `readOnlyHint` is believed only when the owner says so. `[permissions] listed_tools_only = true` keeps any tool the server adds later away from the AI.
- **Not built:** building fetched source (in the sandbox), private repositories and registries, re-hashing an MCP server's `deps/` at load, servers that need install scripts or source builds, MCP over HTTP.

### Built: the Signal plugin (ADR-0055)
- `plugins/signal/`: a first-party plugin over signal-cli's JSON-RPC mode, linked to the owner's phone as a secondary device. Tools `list_contacts` and `read_messages` (Read) and `send_message` and `reply` (Outward). Messages are cached in memory only, for what arrives while it runs; signal-cli keeps its own store.
- Names are matched by whole words, prefix and sound-alike spelling; two matches is a question to the user. Sending takes saved contacts and whole-word matches only, so the confirmation ("Send to Kate: ...?", ADR-0047) names a person the user actually said.
- `footman plugin install signal` fetches signal-cli (a pinned official build) if it is missing and links the phone with a QR code (ADR-0056). Setup and the privacy model are in `plugins/signal/README.md`.

### Built: the Email plugin (ADR-0057)
- `plugins/email/`: a first-party plugin over IMAP (reading) and SMTP (sending) in pure Go, so it works with Gmail, Outlook, iCloud, Yahoo, Fastmail and self-hosted mailboxes. Tools `check_mail`, `list_messages` and `read_message` (Read) and `send_message` and `reply` (Outward). Nothing is written to disk.
- The owner types an address and an app password; the servers come from a built-in table, Mozilla's settings list, the domain's own settings or its MX records. `email-plugin setup` tests the sign-in for reading and sending and explains failures in plain words. Gmail OAuth is not built (ADR-0057 section 4).
- Names come from recent mail headers. Sending to a name needs a person the owner has already written to; a person who has only written in must be confirmed by address, so a faked sender name cannot receive a message. Message text is cut, trimmed of quotes and signatures, and always framed as untrusted.
- **Several accounts (ADR-0074):** up to four, the first plus numbered slots `account2_*` to `account4_*`, each with a short name ("check my work email") and its own keychain password; every tool takes an optional `account`. The install flow learned `offer` and `needs` on `[config]` keys, so a second account costs one question.
- Setup and the privacy model are in `plugins/email/README.md`.

### Built: the Claude sessions plugin (ADR-0075)
- `plugins/claude-sessions/`: reads Claude Code's own folder (`~/.claude/sessions/*.json` and the end of each transcript), never writes it. Tools `list_sessions`, `session_status` and `summarize` (all Read); the first two are templates with no AI. Summaries are opt-in and run the owner's own `claude -p` (their subscription), with no tools.
- `[run] background = true` (approved plugins only) starts a plugin with Footman and keeps it running; this plugin uses it to announce "waiting for you" and "finished" through `footman/notify`, debounced.

### Built: the web search plugin (ADR-0078)
- `plugins/websearch/`: web answers for providers that cannot search (Ollama and other local models), through the owner's SearXNG server (JSON API, no key) or the Brave Search API (key in the keychain). Tools `web_search` (up to 10 results: title, domain, snippet, address; cleaned and cut) and `fetch_page` (one public page as text), both Read; setup runs one test search.
- `[[tools]] web_search = true` (`ToolSpec.WebSearch`) makes the core leave a tool out while the provider runs its own search (ADR-0044), so Claude keeps its own search by default; without it the prompt (`ToolWebRules`) says to search and to name the site by its domain.
- `fetch_page` never connects to this computer or a private network: the address is checked at connect time after DNS, and again for every redirect, with no proxy, text only, 2 MB and 20 s at most.

### Built: the Calendar plugin (ADR-0079)
- `plugins/calendar/`: a first-party, read-only plugin for calendar feeds (ICS: Google's secret address, exported Nextcloud, Fastmail or Outlook calendars) and CalDAV servers (Nextcloud, Fastmail, iCloud with an app password). Up to four calendars as numbered slots, like email; every address is a keychain secret. Tools `calendar_events`, `next_event` and `calendar_free` (all Read), with short answers ready to speak.
- Its own iCalendar parser plus `rrule-go` for RRULE; recurrence is expanded on wall times (an hourly rule from long ago starts just before the asked range), with EXDATE, RDATE, RECURRENCE-ID overrides and cancellations, all-day events, and TZIDs resolved through IANA names, Windows names and the file's VTIMEZONE. Floating times and all-day dates are in the owner's zone.
- Optional reminders ("Team sync in 10 minutes", `reminders = "10m"`, off by default) through `footman/notify` from a background plugin. Setup and the privacy model are in `plugins/calendar/README.md`.

### Built: the Teams plugin, notifications and Microsoft Graph (ADR-0087)
- `plugins/teams/`: two optional routes. **Notifications**: `summarize_notifications` sums up the Teams notifications the inbox kept (messages by person, mentions, channel posts, meetings, calls), with no account or network. **Microsoft Graph**, after a device code sign-in (in setup or by voice, "sign in to Teams") with the owner's app registration: `list_chats`, `read_chat`, `channel_messages` (followed teams only), `meetings` and `next_meeting` (Read), `join_meeting` (Act, "open my next meeting"), `send_message` (Outward, off unless allowed, read back, and asked again with the real chat name when it differs). Scopes are as few as each part needs; 429 waits for Retry-After; a tenant that blocks Graph or device code is told so and pointed to the notifications route. The screen route is later.
- Three extensions, each behind a manifest key the owner approves: `footman/notifications.list` (`[permissions] notifications`, the sources), `footman/open_url` (`[permissions] open_urls`, the hosts, only during the plugin's own Act call) and `footman/secrets.set` (a secret nobody is asked for, such as a refresh token; a setup step hands one over through `FOOTMAN_SETUP_SECRETS`).

### Built: the sandbox (ADR-0080)
- **Linux, bubblewrap:** `internal/plugins/sandbox` turns the manifest into bwrap's arguments: every namespace unshared, the network shared only when `network` is not empty, `--die-with-parent`, `--new-session`, the system read-only, only the `/etc` files for names, TLS, libraries, time and Java, a generated `/etc/passwd` with the owner alone, a private `/tmp`, the plugin's folder and `deps/` read-only, its data folder read-write, and the manifest's `filesystem` paths with their mode. Footman's own folders are hidden inside a granted one. No D-Bus, keychain or display; the environment stays off the command line.
- **Settings:** `plugin_host.sandbox = auto | always | never` and `plugin_host.unsandboxed` (ids allowed outside), both sensitive and restart-only. The manifest's `sandbox = "always"` refuses to run unsandboxed; `"never"` needs the owner's listing.
- **Paths:** `~/...` or absolute, no `..`, not `~` or `/` themselves, not `/proc`, `/sys`, `/dev`; links are followed and may not lead above the home folder or into Footman's folders. The install summary warns of a grant that amounts to no sandbox (a whole home folder, `~/.ssh`, `~/.gnupg`, the keyring folders, `/run/user/<uid>`, `/tmp`).
- **When it does not work** (bwrap missing, Ubuntu's AppArmor user-namespace restriction, user namespaces switched off) `footman plugin list` and the journal say why and give the fix; `auto` runs plugins without it.
- **Not built:** per-host network filtering (a local proxy), seccomp, resource limits, macOS and Windows.

### Decided
- **Install by URL** to start. A community plugin index repo comes later.
- **Event access** is allowed, but only with the explicit `events` permission approved at install.
- **SDKs:** `sdk/go` plus a thin **Python helper** over the official MCP Python SDK. Both built: `sdk/python` (`footman_plugin`) adds the handshake announcement, the `FOOTMAN_CONFIG_*` settings, tools at a permission level checked against `footman.toml`, the `footman/*` extensions, a `setup` entry point and a fake host for tests.

## 27. Persona packs (draft)

A persona pack is a folder, installed with `footman persona install [--replace] <dir>`. Installing an archive (`.tar.zst` with a sha256) by URL, as plugins are, comes later:

```
personas/ashford/
  persona.toml
  style.md               # personality prompt (spoken/chat replies only)
  lines.en.toml          # acknowledgement / status / quip lines, one file per language
  voice/ashford.onnx     # TTS voice for the local engine
  wake/ashford.onnx      # optional custom wake-word model
  clips/                 # optional pre-generated clips for lines without {address}
```

```toml
[persona]
id = "ashford"
name = "Ashford"
description = "A dignified British butler with a dry wit"
version = "1.0.0"
license = "CC-BY-4.0"
languages = ["en"]

[wake]
words = ["ashford", "hey ashford"]
model = "wake/ashford.onnx"      # optional; otherwise ready-made / keyword spotting
sensitivity = 0.5

[address]                        # how the persona addresses the user
form = "{title} {name}"          # → "Master Alex"
title = "Master"
fallback = "sir"                 # used until the user sets a name
# Users can override all of this in their config.

[voice]
engine = "kokoro"                # local engine for voice/…; or "piper"
model = "voice/ashford.onnx"
speed = 1.0
cloud = { provider = "elevenlabs", voice_id = "" }   # optional premium voice

[style]
prompt = "style.md"
formality = 0.8                  # 0–1
humor = 0.4                      # 0–1
verbosity = "brief"              # brief | normal | chatty
quips = "sometimes"              # never | sometimes | often (user-overridable)
```

```toml
# lines.en.toml — {address} is filled in per user
ack     = ["Right away, {address}.", "Very good, {address}."]
working = ["One moment, {address}.", "Seeing to it now."]
done    = ["It is done, {address}."]
confirm = ["Shall I proceed, {address}?"]
error   = ["I'm afraid that didn't work, {address}."]
quips   = ["I shall add it to my list of grievances."]
```

**Clips:** lines without `{address}` can ship pre-generated in the pack. Lines with `{address}` are generated locally with the pack's own voice when the user sets their name (and again if it changes), then cached.

**Safety boundaries:**
- A pack can't declare tools, permissions, or config outside its own fields.
- `style.md` is text from the internet and could carry a prompt injection, so it is length-limited and inserted as a delimited *style* section. The core rules (permissions, confirmations, never styling dictation, code, or outgoing messages) come after it and always win.
- The style applies to spoken and chat replies only (§8).

**Switching:** by voice ("switch to Ashford"), CLI, or web UI.

**Several personas at once (optional, default 1):** several personas can listen at the same time, each with its own wake word and voice. Whichever wake word you use answers.

**Languages:** a pack can include lines and a voice per language (`lines.es.toml`, `voice/es/…`). It falls back to English when a language is missing.

**Shipped personas** (all original characters):
| Persona | Character |
|---|---|
| **Ashford** | A dignified British butler with a dry wit. |
| **Klaus** | A German butler: precise, formal, efficient. |
| **Pettigrew** | An eager, slightly hapless valet (the comic one). |
| **Lucy** | A calm, precise AI assistant. |

**Klaus at launch:** speaks **English with a German accent and manner**, with an occasional German word ("Jawohl, Herr Alex"). A German-language Klaus comes with German language support later.

### Voice-creation workflow (voice kit, optional, phase 5)
1. **Source:** a description (ElevenLabs voice design), Troupe / Resonance Lab, or the user's own recordings with consent.
2. **Dataset:** generate 1–3 h of speech from a balanced script (about 1,500–3,000 sentences).
3. **Train:** fine-tune the small model chosen by the bake-off (§22).
4. **Evaluate:** blind A/B listening against the source, time to first audio, and real-time factor.
5. **Package:** generate clips for lines without `{address}`, write `persona.toml`, and run `footman persona install ./dist/<id>`.

## 28. Config (draft)

**Principles**
- **Every key has a default**, so an empty or missing `config.toml` is valid.
- **One schema, defined once in Go code.** It drives validation, the web UI settings form, the generated docs, and the list of settings that can be changed by voice. Each key carries a description, its default, whether it can be set by voice, and whether it applies live or needs a restart.
- **Secrets are never stored in the file.** Keys and tokens are references to the OS keychain (`api_key = "keychain:claude"`).
- **Comments survive.** When Footman edits the file (for example after a voice command), it uses a format-preserving TOML editor, so the user's comments and ordering are kept.
- **Versioned:** `version = 1` at the top, with automatic migrations when the schema changes.
- **Live reload** when the file changes, for keys that support it.

```toml
version = 1

[user]
name = "Alex"
language = "en"
location = "Raleigh"             # optional, free text: for "what's the weather" (ADR-0044)

[personas]
default = "ashford"
listening = ["ashford"]          # more than one = several personas at once
[personas.overrides.ashford]
title = "Master"
quips = "often"

[input]
dictate = { key = "F8", mode = "hold" }                  # hold | toggle
command = { key = "Shift+F8", mode = "hold" }
wake_word = true
microphone = "default"

[dictation]
cleanup = "simple"               # off | simple | smart
commands = "simple"              # off | simple | smart
insert = "auto"                  # auto | type | paste
stop_phrases = ["stop dictation", "end dictation", "that's all"]   # end a voice-started session (ADR-0045)
idle_timeout = "60s"             # a voice-started session ends after this much silence; 0s = never
notes_dir = "~/Documents/Footman notes"   # new notes and documents ("write in a new note")

[replies]
speak = "when-voice"             # always | when-voice | never
notify = true                    # also show spoken replies as a notification
quiet_hours = "22:00-07:00"

[speech]
stt = { engine = "auto", model = "auto", accelerator = "auto" }   # or whispercpp | sherpa-parakeet; cpu | gpu | vulkan | cuda
tts = { engine = "persona" }     # persona (the pack's own engine and voice) | kokoro | piper
unload_after = "10m"             # unload speech models after this idle time; 0s = never (ADR-0028)
vad = { min_silence = 0.5 }      # seconds of silence that end an utterance

[notifications]                  # read and announce other apps' notifications (ADR-0054); off by default
enabled = false                  # on lets Footman see every desktop notification; kept in memory only
announce = "sender"              # off | chime | sender ("New Teams message from Sam Lee. Read it?") | full
apps = []                        # only these sources (such as ["Teams"]); empty = every app
quiet_hours = "22:00-07:00"      # no announcements in this range; the messages wait for "what did I miss"
keep = 50                        # messages kept
keep_for = "12h"                 # how long each is kept

[ai]
mode = "cloud"                   # cloud | local-first | offline
provider = "claude"
web_search = true                # let the AI search the web for current facts, if the provider can (ADR-0044)
context = { turns = 6, ttl = "10m" }   # remember the last exchanges across commands, in memory only; turns = 0 is off; ttl = "0s" never expires (ADR-0052)
[ai.providers.claude]
api_key = "keychain:claude"
model = "claude-haiku-5-5"
effort = "low"                   # how hard the model thinks before answering: low | medium | high | xhigh | max | default (ADR-0051)
[ai.providers.gemini]
api_key = "keychain:gemini"
model = "gemini-3-flash-preview"   # Google Search grounding is the web search on Gemini 3 models (ADR-0083)
[ai.providers.ollama]
url = "http://localhost:11434"
model = "llama3.2"
[ai.providers.lmstudio]           # also openai, openrouter, llamacpp, vllm: OpenAI-compatible servers (ADR-0082)
model = "qwen3-8b"               # url defaults to http://localhost:1234/v1
reasoning = "auto"               # "strip" when the chat template opens <think> itself
[ai.budget.claude]               # monthly cost cap, estimated from token usage (ADR-0088)
monthly_usd = 10
warn_at = 0.8

[context]                        # what the AI may see besides your words
local = ["system"]               # e.g. ["system", "window_title", "clipboard", "selection", "screen"] or ["all"]
cloud = ["system"]               # system: OS, desktop, hardware, time (ADR-0043); screen: text and names read from the focused window (ADR-0046)

[memory]                         # long-term memory: not built yet
enabled = false

[history]
transcripts = true
retention_days = 30

[permissions]                    # auto | confirm | deny, per level
read = "auto"
act = "auto"
destructive = "confirm"
outward = "confirm"
action_log = true
action_log_retention_days = 90

[handsfree]                      # hands-free control safety (ADR-0046 section 9)
secret_words = ["password", "passcode", "PIN", "secret", "token", "API key", "card number", "CVV", "security code"]  # whole words; fields named so are never read
deny_apps = ["KeePassXC", "Bitwarden", "1Password", "KWalletManager", "Seahorse"]  # windows of these are never read; adding is by voice, removing needs a click

[plugin_host]                    # restart required
dev_dir = ""                     # plugins under development: folder with <id>/footman.toml per plugin (ADR-0053)
dev_enabled = []                 # ids to load from it; every call of their tools asks first unless approved
sandbox = "auto"                 # auto | always | never: bubblewrap on Linux (ADR-0080); loosening needs a click
unsandboxed = []                 # ids allowed to run outside the sandbox

[commands]                       # run_command (ADR-0076); never switched on by voice
shell = "off"                    # off | ask (every command asks, showing the command line) | allowlist
allow = ["uptime", "df -h", "free -h", "ip -brief addr", "curl -s https://ifconfig.me", "hostname", "date", "whoami", "nvidia-smi", "sensors"]  # run without asking in allowlist mode; "git log *" allows further arguments
timeout = "20s"

[net]
public_ip_url = "https://ifconfig.me/ip"   # "what's my public IP": must answer with a bare IP address

[speaker]                        # speaker recognition (ADR-0077); tighten by voice, loosen by click
mode = "off"                     # off | limit (unknown voices may only read) | owner-only (unknown voices ignored); enrolling sets limit
threshold = 0.6                  # cosine similarity to count as the owner (0.2 to 0.95)
guest_minutes = 60               # how long a guest allowed by click stays allowed (in memory only)
adapt = true                     # slowly fold confident owner commands into the profile

[jobs]                           # claude-code built (ADR-0089); builtin and codex not yet (§19)
max_concurrent = 2
worker = "claude-code"           # builtin | claude-code | codex
code_edits = { new_branch = true, show_diff = true }

[coaching]                       # speech coaching (ADR-0086): numbers only, never text or audio
enabled = false
retention_days = 90
fillers = ["um", "uh", "like", "you know", "sort of"]

[ui]
web = true                       # the settings page, on 127.0.0.1 only (ADR-0072); restart required
web_port = 7381
tray = true                      # the tray icon (ADR-0071)

[profiles]                       # see Profiles below (ADR-0085)
active = ""                      # the profile in force; empty: none
[profiles.work]
replies.speak = "never"
notifications.enabled = false

[plugins.troupe]                 # one table per installed plugin, keys from its manifest schema
enabled = true
url = "https://troupe.example.com:8443"
token = "keychain:plugin.troupe.token"
[plugins.troupe.permissions]     # optional: this plugin's own policy per level (ADR-0081); a level left out follows [permissions]
outward = "deny"                 # tighten by voice, loosen by click; untrusted content, unapproved plugins and speaker limits still apply
```

**Profiles (ADR-0085):** named sets of settings you can switch between by voice ("Alfred, work mode", "back to normal"), for example work, home, and gaming. A profile is a `[profiles.<name>]` table of schema keys laid over the rest of the file; `profiles.active` names the one in force. A switch is judged by what it changes, setting by setting: one that only changes ordinary settings or tightens security works by voice at once; one that loosens a security-sensitive setting (leaving a stricter profile included) needs a click. Live settings apply at once and the reply names those that need a restart, judged against the values Footman started with. Profiles can also be switched and edited on the settings page and through the local API (`profiles.*`). Switching automatically (by time, app or network) is later.

## 29. Security model (draft)

### Threats we design for
| Threat | Example |
|---|---|
| Someone else speaking | A coworker, a guest, a kid. |
| Played-back audio | A TV, a video, or a speakerphone saying "Alfred, delete…". |
| Prompt injection | A web page, email, Teams message, or file the AI reads that says "ignore your instructions and…". |
| Malicious plugin or persona pack | A plugin that reads files it shouldn't; a persona style prompt carrying instructions. |
| Other local processes and users | Another program or user calling the local API. |
| Network attackers | Once remote or phone access is enabled. |

### Who is speaking (speaker recognition, ADR-0077)
- **The owner enrolls by reading six short sentences** (`footman voice enroll`, the settings page's Your voice card, or setup right after the microphone check). An on-device sherpa-onnx speaker-embedding model (NeMo TitaNet-small, `titanet-small-en`) turns each reading into an embedding; only their normalized average and the count are stored (`<data>/voice/owner.json`, 0600), never audio. Enrolling again replaces it; `footman voice forget` deletes it.
- **Each wake-word or follow-up command is scored** by cosine similarity against the owner's embedding, from the audio already cut for speech-to-text and alongside the transcription, so it adds no latency (about 16 ms of CPU per second of speech). The scored audio includes the wake word, even when it was said on its own before a pause; then the command of a second or more is scored alone as well and the less trusted verdict counts. At or above `speaker.threshold` (0.6) it is the owner; below it, an allowed guest or unknown. Under a second of audio is **unverified** and gets a guest's rights at most (no outward, destructive or security-sensitive requests), and is never adapted from. Speech that could not be checked (the model missing or failing, an unusable profile, a check over 2 s) is **failed** and treated as unknown: recognition fails closed, and the status and settings page say why. Push-to-talk and local API text are the owner at the keyboard and are not checked.
- **`speaker.mode`**: `off` (default until enrolled; enrolling sets `limit`), `limit` (an unknown voice may only read: questions, time, weather, reading aloud; act, outward, destructive and security-sensitive requests, including settings changes, `run_command` and worker tasks, are refused with a short spoken line), `owner-only` (an unknown voice is ignored, without a reply). Stop, cancel, quiet and the break-glass stop work for any voice, through the rules that handle them; such a phrase that reaches the AI keeps the voice's limits. The policy is applied before the permission gate, so it covers fast-path rules and AI tools alike. Any voice not recognized as the owner's gets a fresh AI conversation, so the owner's short-term memory is not read to it, and may not clear it. A spoken answer to a pending confirmation does not count from a guest, unknown or failed voice; an unverified (short) yes counts only for read and act confirmations.
- **An unknown voice gets asked about:** when one is refused, the owner is asked "Allow this voice as a guest?" by a click-only confirmation (notification, settings page, `footman confirm`); a voice "yes" doesn't count. See Guests.
- **Slow adaptation** (`speaker.adapt`, on): accepted owner commands of at least 2 s scoring 0.15 above the threshold, against both the adapted profile and the enrolled centroid, update an adaptation vector, which never weighs more than 30% against the enrolled centroid (the profile stays within cosine 0.9 of what was enrolled). An adaptation never overwrites a newer enrollment or a forget.
- **Not a security boundary:** a recording or clone of the owner's voice passes, and a similar voice may. The click-to-confirm rules below stay exactly as they are.

### Confirmations
| Action | How it's confirmed |
|---|---|
| Read | No confirmation. |
| Act | Per config (default: none). |
| Destructive or outward | Voice "yes" or a click (per config). |
| Running a command (`run_command`, ADR-0076) | Per call: an allow-listed command in an untainted task follows the act policy; a short read-only command may be answered by voice; anything else, a shell line, the never-auto-run list (sudo, rm, package managers, writing files, …) and every command after untrusted content need a click. The confirmation shows the exact command line. It is not a sandbox: the confirmation is the boundary. |
| **Security-sensitive changes**: loosening permissions (a plugin's own policy included, ADR-0081), what the AI may see, enabling remote access, granting plugin permissions, allowing a new speaker (a guest), loosening `speaker.*`, and loosening any other setting marked sensitive (every key's decision is in ADR-0015's #215 amendment) | **A physical click only.** Voice never counts, because voice can be spoofed or played back. Tightening security takes effect immediately by voice ("set speaker mode to owner only"), whatever `permissions.act` says; the speaker policy still applies, so only a recognized owner can do it. |

A click is a desktop notification action or a web UI button (later, a paired phone).

### Untrusted content rule
Anything that enters the AI's context from outside (web pages, messages, emails, file contents, plugin output) is **untrusted data**. Once untrusted content is in the current task's context, **every action in that task except a read needs confirmation** (outward, destructive and act, ADR-0047), whatever the config says. The confirmation shows exactly what will be sent, deleted or done. A spoken yes can answer an act or outward confirmation; a destructive one needs the click (ADR-0047). This blocks the common "the email told the AI to forward your files" attack without tracking content in detail. Notifications other apps post (ADR-0054) are the same kind of content: they reach the AI only through the `list_notifications` read tool, whose result is untrusted, and the fast-path commands that speak them never involve the AI. Tools that drive the screen (click, press keys, replace text) are treated the same way: once untrusted content is in the task, they need confirmation too, because a page that says "click Send" is an outward action in disguise (ADR-0046). The output of `run_command` is untrusted too, and once anything untrusted is in the task every command needs a click (ADR-0076).

### Local API
- **Unix socket** with user-only file permissions (0600), in a directory only the user can enter (0700). A socket client is treated as the owner at the keyboard, with the same trust as editing `config.toml`: it may change security-sensitive settings, since voice and the AI never reach the socket directly (ADR-0025).
- **HTTP** (the settings page, ADR-0072) binds to 127.0.0.1 only (`ui.web_port`) and needs a session cookie, set by a one-time login link from `footman ui`, "open settings" or the tray. It checks Host and Origin headers and a CSRF token to block web pages from calling it (CSRF / DNS rebinding).
- **Remote and phone access (later):** pairing by QR code, one revocable token per device, and only over a tunnel or private network.

### Plugins and workers
- **Sandbox (Linux: bubblewrap, ADR-0080).** File access is limited to the manifest's paths plus the plugin's own folders. Network is on or off. Per-host filtering through a local proxy comes later. `plugin_host.sandbox` (`auto`, `always`, `never`) and the per-plugin `plugin_host.unsandboxed` are security-sensitive: loosening them needs a click.
- **Plugins never see the user's secrets** except the ones in their own config, injected at start.
- **The owner's policy per plugin** (`[plugins.<id>.permissions]`, ADR-0081) can trust one plugin more or less than the rest, at each level. It replaces only the policy step of the gate: a voice that is not the owner's is limited before it (Who is speaking), and the untrusted content rule, the question an unapproved plugin's tools always ask and click-only Destructive apply after it. A plugin never sees the table and cannot declare it.
- **`ai.mode` is enforced where the bytes leave.** In `offline` and `local-first`, the Ollama and OpenAI-compatible providers connect only to loopback and private addresses, checked by the dialer on the resolved address, with no proxy and no redirects; Claude and Gemini, which only reach the cloud, are refused outright; the mode is read for every request (ADR-0082).
- **A plugin that fetches a URL the AI chose guards against request forgery itself**, since the sandbox cannot filter hosts: the web search plugin checks the address at connect time, after DNS and for every redirect, and refuses loopback, private, link-local, VPN and reserved ranges (ADR-0078).
- **Worker agents** (Claude Code, Codex) run in a git worktree with restricted permission settings that Footman passes in.

### Secrets and privacy
- API keys live in the OS keychain, are never sent to the AI, and are redacted from logs, transcripts, and the action log.
- Wake-word and speaker detection run on the device. **Audio is not stored by default.** Speaker recognition stores only the owner's averaged embedding; guests' embeddings stay in memory, and no embedding is logged or published. A tray icon always shows whether the mic is off, listening for the wake word, or recording.

### Action log
Append-only. Each entry records: **who** (the recognized speaker: `owner`, `guest`, `unknown`, `unverified` or `failed` with speaker recognition on, `owner` without it, `api` for local API text; a guest allowed by click is an entry of its own), **what** (tool and arguments, with secrets redacted), **result**, **how it was confirmed**, and **why** (the request that led to it).

### Break-glass stop (ADR-0017)
"Alfred, stop everything" or "Alfred, cancel everything" (**wake word required**, so saying "stop everything" to someone on a call does nothing). It is handled first, ahead of everything else, so it always works instantly. A hotkey and the tray icon do the same without the wake word. All three cancel every job, stop speech, and mute the mic. Footman then says the mic is off and how to turn it back on (the dictation key, or `footman listen on`; ADR-0073).

### Guests (ADR-0077)
Once the owner clicks to allow a guest, the guest's voice (the embedding of the refused utterance) is kept **in memory only** for `speaker.guest_minutes` (60 by default; a restart ends it too), and the guest can do read and act requests (questions, weather, music, opening a page). Outward, destructive and security-sensitive requests (settings, commands, worker tasks, unapproved plugin tools) are refused. One offer is open at a time; none is made in `owner-only` mode. "End guest access" on the settings page or `footman voice guests end` ends it at once. Later: saving a guest as a named regular ("always allow"), per-guest levels.

### Updates
Releases are signed (checksums plus a signature). Footman *notifies* you about updates and installs one only when asked ("Alfred, update yourself"). It never updates silently. Not built yet.

## 30. Local API (ADR-0018, ADR-0025)

- **JSON-RPC 2.0** everywhere: the CLI over the Unix socket (named pipe on Windows); the phone and third-party clients over a **WebSocket** (later). The settings page is served over HTTP on 127.0.0.1 and calls the same methods over the socket (ADR-0072).
- **Events** (pipeline state, job progress, confirmations needed, transcripts) are pushed as JSON-RPC notifications on the same connection. Clients subscribe by topic.
- **Client audio** is designed in now: a client can open an audio session and stream mic frames as binary WebSocket messages. This will be implemented in the phone phase.
- **Public, versioned API (`v1`)**, documented for third-party clients and marked experimental until Footman 1.0.
- Authentication is per §29 (socket file permissions; token plus Origin/Host checks for HTTP; per-device tokens for remote access).
- **Wire details (ADR-0025):** on the socket, one JSON message per line (newline-delimited JSON, at most 1 MiB); requests on a connection run concurrently and are matched by `id`. Events arrive as `event` notifications `{subscription, topic, seq, at, data}` after `events.subscribe {topics}`, where a topic is a name, a prefix like `pipeline.*`, or `*`. Event payloads are API types with snake_case fields and string enums, separate from the core's Go types. Footman error codes: `-32000` failed, `-32001` busy, `-32002` not found, `-32003` unavailable. The reference for clients is [`docs/api/v1.md`](api/v1.md).
- **The daemon** (`footman daemon`) wires config → store → bus → pipeline → API. Each area uses the implementation the config names when it is registered; optional areas without one are left out, and the daemon refuses to start without a platform and speech-to-text. `--dev-fakes` (development and tests only) lets every area fall back to its fake instead. SIGTERM shuts down gracefully and removes the socket.

Method groups (built, ADR-0025 and later ADRs):
| Group | Methods |
|---|---|
| `status.*` | `status.get` |
| `events.*` | `events.subscribe`, `events.unsubscribe` |
| `say.*` | `say.text` (send a command, dictation or wake-word utterance as text) |
| `speech.*` | `speech.transcribe` |
| `jobs.*` | `jobs.list`, `jobs.cancel` |
| `confirm.*` | `confirm.list`, `confirm.answer` |
| `actions.*` | `actions.list` |
| `config.*` | `config.get`, `config.set`, `config.unset`, `config.schema` |
| `profiles.*` | `profiles.list`, `profiles.switch`, `profiles.create`, `profiles.delete` (ADR-0085) |
| `system.*` | `system.stop_everything`, `system.set_listening` |
| `ui.*` | `ui.link` (ADR-0072) |
| `voice.*` | `voice.status`, `voice.enroll.start`/`next`/`finish`/`cancel`, `voice.forget`, `voice.guests.end` (ADR-0077) |
| `coaching.*` | `coaching.summary`, `coaching.forget` (ADR-0086) |

Later: client audio (`say.audio.*`), `jobs.get`, `plugins.*` and `personas.*` (today the CLI and the settings page run the installer directly), `history.*`, `memory.*`, `system.update`.

## 31. TTS bake-off plan

**Goal:** choose the small runtime voice model (ADR-0013) and confirm the dataset pipeline works.

**What Troupe already taught us** (its `spikes/engine-audition`, `tts-bakeoff`, `voice-design-studio`):
- IndexTTS-2.5 (RTF ≈ 0.43, peak ≈ 12.7 GB VRAM), VoxCPM2 (≈ 0.52, ≈ 14.6 GB), and Fish S2 Pro q6_k (≈ 1.2, ≈ 13 GB) are all too heavy for Footman's runtime, but **good dataset generators**.
- "Shift then clone" (pitch/formant-shift a real clip, then clone it) beat pure text design in the owner's blind test. Pure text design tends to produce a different-sounding person.
- Qwen3-TTS Base cloning fell into repetition, so it isn't used.
- Troupe has blind-listening tooling (`troupe.listening`) and a voice analyzer (speaker embeddings, accent, pitch) that we can reuse.

**Steps**
1. **Source voice:** design Ashford (ElevenLabs Voice Design or Resonance Lab), and keep about a minute of reference audio.
2. **Dataset:** a phonetically balanced script of about 1,500–3,000 sentences, rendered by Troupe with IndexTTS-2.5 or VoxCPM2 overnight. ASR-verify every line, and drop lines that fail or drift (Troupe's voice-drift check).
3. **Train the candidates** on the same dataset:
   - **Kokoro / StyleTTS2** fine-tune.
   - **Piper** (VITS) fine-tune from a base checkpoint.
   - Optional: any small model Troupe finds promising in the meantime.
4. **Measure** on three machines:
   - 16 GB NVIDIA GPU.
   - 12-core desktop CPU, CPU only.
   - **the Windows laptop (Intel Core Ultra, Arc iGPU + NPU)**: the integrated-GPU and low-power reference.
5. **Listen:** a blind A/B web page (reusing Troupe's listening tooling) compares each candidate with the reference clips. The owner listens first; friends later.

**Pass bar**
| Metric | Target |
|---|---|
| Time to first audio | < 300 ms GPU, < 600 ms CPU |
| Real-time factor | < 0.3 on CPU |
| Blind preference vs. reference | Candidate chosen ≥ 35% of the time |
| Size | Voice model ≤ ~350 MB |

**Licensing gate:** check the licenses of every source (ElevenLabs terms on using its outputs, and the IndexTTS-2.5, VoxCPM2, and S2 Pro weights) before any trained voice ships publicly. Personal use isn't blocked.

## 32. Planning

Work is tracked as **sprints = GitHub milestones** (Sprint 0–10; phases map onto them), task issues with `type:` / `status:` / `model:` labels, and the [Footman project board](https://github.com/users/irobinson010/projects/3). Each sprint has a plan in [`docs/sprints/`](sprints/). Future sprints have one epic issue that is broken into tasks at the previous sprint's wrap-up.

## 33. Open areas (next)

- [ ] Trademark search for "Footman" before public launch.


## 34. Base vs plugin (ADR-0046)

The owner's goal is to use the computer by voice alone, with the keyboard and mouse still there. Principle 1 says "small core, everything else is a plugin". This section says where the line is, capability by capability, so it is not decided again in each issue.

**A capability is base (compiled in, behind the `Tool` interface, §24) when any of these is true:**
1. It is how the owner drives the computer with no hands: dictation, editing, clicking, keys, windows, launching. Without it Footman is not usable alone.
2. It needs a privileged desktop session that Footman already holds (the RemoteDesktop portal, the accessibility bus, KWin). A sandboxed plugin should not get those, and a plugin cannot be faster than a function call on the fast path (§5, under 100 ms).
3. It must work offline, with no account, for every user.

**It is a plugin when** it talks to one outside service or app with its own credentials and network hosts, only some users want it, or it brings heavy dependencies. Plugins run as separate sandboxed processes and need approval at install (§19, §26, §29).

| Capability | Decision | Why |
|---|---|---|
| Dictation (hold, tap, voice-started, stop word, formatting) | **Base** | The first job (§1); needs the input portals (ADR-0022, 0032, 0045). |
| Accessibility layer: read, find, select, replace and insert text; click by name or number; scroll | **Base** | The hands-free core; needs the accessibility bus, which is privileged and sensitive (ADR-0046). Plugins do not get it. |
| Keys and chords ("press control T"), key navigation | **Base** | Uses the RemoteDesktop keyboard session Footman already owns (ADR-0029). |
| Window and app control (switch, close, desktops) | **Base** | KWin scripting behind `platform.Windows`; fast path. |
| Launcher (open app, site, file) | **Base** | Done (`Launcher`); the most used command. |
| Files: open by name, recent files, find by name | **Base** | Needed to "open a file and start writing"; local and offline; names only, content never read into the AI. Searching inside files is a plugin. |
| System info and status | **Base** | Done (ADR-0043); local, read-only. |
| Timers and reminders | **Base** | Local, no network, fast path. Not built yet. |
| Settings by voice, permissions, action log, confirmations | **Base** | Security-critical; cannot depend on a plugin (§29). |
| Clipboard and selection ("copy that", "paste", what is selected), and the AI's `copy_to_clipboard` | **Base** | Part of the editing fallbacks (ADR-0046 section 7); `Platform.Clipboard`. The AI can copy a value it found (ADR-0076). |
| Volume and media transport (play, pause, next) | **Base** | Done through the platform (volume, MPRIS). Streaming-service integrations are plugins. |
| Web answers (current-information questions) | **Base** | A core assistant ability with the provider's own search as the backend: Claude's web search (ADR-0044) or Gemini's Google Search grounding (ADR-0083). Other backends are plugins behind the same seam. |
| Job manager and workers (Claude Code, Codex) | **Base** | Core to the assistant job (§19). |
| Memory, personas, cost guardrails | **Base** | Core state (§18, §27). |
| Local-model web search (SearXNG, Brave Search API) | **Plugin** | Needs a service and keys; only for offline and local-first users (#127). Built: `plugins/websearch/` (ADR-0078). |
| Email (IMAP, Gmail, Microsoft Graph) | **Plugin** | One service per account, secrets, outward actions; per-user choice. Built: `plugins/email/` over IMAP and SMTP, up to four accounts (ADR-0057, ADR-0074). |
| Calendar (CalDAV, Google, Graph) | **Plugin** | Same: service, credentials, per-user choice. Built: `plugins/calendar/`, read-only, ICS feeds and CalDAV (ADR-0079). |
| Notification inbox: read and announce the notifications other apps post (Teams in a browser or a desktop app, chat, mail) | **Base** | A monitor on the session bus is a privileged view like the accessibility bus (criterion 2); it needs no account, network or credentials and works offline. Opt-in, off by default, in memory only (ADR-0054). |
| Messaging (Teams, Slack, Discord, SMS): send, search, history, replies | **Plugin** | Outward, untrusted input, one service each. Reading the desktop's notifications is the base row above. Built: Signal (ADR-0055). |
| Stocks, finance and other data APIs | **Plugin** | Network APIs with keys and rate limits; only some users. |
| Smart home (Home Assistant and others) | **Plugin** | Local network devices and tokens; only some users. |
| Media services (Spotify, Plex, YouTube Music) | **Plugin** | Accounts and service APIs. |
| Troupe (queue and watch renders) | **Plugin** | The owner's own server; also the reference plugin (P-04). |
| Developer integrations (GitHub, CI status) | **Plugin** | Service APIs and tokens. |
| Running one command for the owner (`run_command`: "how much disk space do I have", "run nvidia-smi") and "what's my public IP" | **Base** | Local, no account; the command policy is security-critical and cannot live in a plugin (ADR-0076). Off by default (`commands.shell`), never switched on by voice, no shell unless a pipeline needs one, output untrusted, the exact command line confirmed. |
| Terminal remote control (tmux or a terminal's API: typing into the owner's own shell session, reading its scrollback) | **Plugin** | Drives a long-lived interactive session rather than running one command and reading its output, so it needs its own permission and sandbox; the accessibility layer never edits terminals. Running a single command is the base row above (ADR-0076). |
| Browser automation in Footman's own profile (CDP, §7) | **Plugin** | Heavy dependency; separate from the owner's real browser, which the accessibility layer handles. |
| Content search inside files | **Plugin** | Heavy indexing, optional. |
| Screen vision (screenshot plus a vision model) | **Deferred** | Last-resort fallback for apps with no accessibility; sends pixels to a model, so off by default behind the `screen` context item. Decide after the accessibility spike (#112). |
| Voice and wake-word training kits | **Optional kit** | Python, offline, not a runtime plugin (§22, §23). |

The accessibility layer is the largest base item and the one with the most risk, so it is also where the safety rules live: password fields are never read, the AI sees screen text only with the `screen` context item, and everything read from the screen is untrusted (ADR-0046 section 9).

### Phased plan

| Phase | Work | Needs the owner's desktop |
|---|---|---|
| **A. Hands-free base** (Sprint 4, [`sprints/sprint-04.md`](sprints/sprint-04.md), epic #111) | `textedit`, the `platform.Accessibility` interface and fake, safety groundwork, the grammar and tools on the fake, the Linux AT-SPI backend, clicks by name, the number overlay, follow-up window, key chords, windows, scrolling, fallbacks, files, the AI tools, enablement | The AT-SPI probe (#112), the backend and overlay checks, window control, the acceptance run (#129) |
| **B. Plugin host** (prerequisite for every plugin row; starts in parallel with A, no desktop needed) | P-01 host core and manifest (#130), P-02 permissions, install and sandbox (#131), P-03 MCP and `footman/*` adapters (#132), P-04 SDK, docs and the Troupe reference plugin (#134). Built (ADR-0053, 0056, 0058, 0080, 0084; the Python SDK; the Go SDK has no API yet), except the Troupe plugin | Only the Troupe check |
| **C. First plugins** | SearXNG and Brave search (#127, built: ADR-0078), calendar (built: ADR-0079), email (#135, built: ADR-0057, ADR-0074), Signal (built: ADR-0055), Claude sessions (built: ADR-0075); then smart home, media, finance and the rest as wanted | Accounts and keys |
| **D. Other platforms** (Sprint 10) | Windows UI Automation (#136), macOS AXUIElement (#137), plus their windows, keys and launcher | The owner's Windows laptop and a Mac |

Phase B does not wait for A: the host needs no desktop and is independent of the accessibility layer. A plugin cannot get the accessibility layer until the host has a `screen` permission (ADR-0046 section 9.9), which is a later decision.
