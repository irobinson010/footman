# User documentation

This section is for people who install and use Footman: dictating text anywhere on your computer and talking to your assistant. You don't need to read about voice training, plugins or the internals to do that.

New to Footman? Start with [Getting started](getting-started.md): build, setup, first commands, where settings live, plugins, and privacy in short.

The examples say "Alfred"; use your persona's name instead (Ashford by default; also Klaus, Lucy and Pettigrew), or add a wake word of your own to `speech.wake.extra`.

## Hands-free dictation

You don't need to hold a key. Say your assistant's name and one of these, and everything you say next is typed into the app you are in, until you stop it:

| To start | Say |
|---|---|
| Type into the current app | "Alfred, write", "Alfred, dictate", "Alfred, take a note" or "Alfred, start dictation" |
| Start a new note | "Alfred, write in a new note" (a `.txt` file) or "Alfred, write in a new document" (a `.md` file) in `~/Documents/Footman notes`, opened in your default editor |
| Continue in a file | "Alfred, open meeting notes and write". If several files match, Alfred reads out the top three; say "one", "two" or "three" (or "cancel") |

Use your own assistant's name (Alfred, Klaus, …). "Alfred, write hello" with words after it still types just "hello" and stops.

While dictating, a notification and the tray icon show that the microphone is live. To stop, say "stop dictation", "end dictation", "that's all" or "Alfred, stop" (as a whole sentence, so "stop dictation errors in the log" is typed as text), or say nothing for 60 seconds. "Stop everything" with the wake word stops it too. You can change the phrases (`dictation.stop_phrases`, also by voice) and the timeout (`dictation.idle_timeout`).

While dictating you can also say, as a whole sentence on its own: "new line", "new paragraph", "scratch that" (or "delete that"), "go to the end", "go to the start", "end of line", "start of line", "select all", "undo", "redo", "press enter", "press tab", "press escape" and "save". In a terminal Footman never presses Enter, even if you say "press enter", and leaves out undo, redo, save and select all; end of line, start of line, tab and escape still work. Details: [ADR-0045](../adr/0045-voice-started-dictation.md).

## Speech coaching

Footman can keep numbers on how you dictate and tell you how it went. It is off until you turn it on: say "Alfred, turn on speech coaching", or switch on `coaching.enabled` on the settings page. From then on, for each thing you dictate by voice, Footman keeps the number of words, how long you spoke (and so your pace), filler words ("um", "uh", and "like", "you know" or "sort of" where you use them as fillers), corrections right after it ("scratch that", "undo", "replace … with …"), long pauses and how long your sentences are. It never keeps the text or the audio. If Footman knows your voice, only your dictation counts; push-to-talk always does.

- "Alfred, how was my dictation this week" gives a short summary and one tip. The Speech coaching card at the top of the settings page's Settings tab shows the same, and `footman coaching` prints it.
- "Alfred, give me a dictation exercise" gives you a sentence to read. Dictate it, then ask "how did I do" for a score out of 10 on pace, fillers and words.
- The numbers are kept 90 days (`coaching.retention_days`). "Delete coaching stats" on the card, or `footman coaching forget`, deletes them all. Turning coaching off keeps what was measured until it ages out or you delete it.
- Change which words count as fillers with `coaching.fillers`.

Details: [ADR-0086](../adr/0086-speech-coaching.md).

## Pressing keys

Say "Alfred, press control T", "press alt tab", "press escape", "press page down" or "press control shift T then escape". Say a count to repeat a key: "press down five times". You can name the modifiers control, shift, alt and super, the keys a to z, 0 to 9, F1 to F12, the arrows, home, end, page up, page down, tab, enter, escape, delete, backspace, space and some punctuation. Footman only takes a command that starts with "press" or "hit" and is all keys. In a terminal, "press enter" asks "Shall I press enter in the terminal?" first. When you ask the AI to do something that presses keys, Footman asks first before it sends (Control Enter, Control Shift Enter, Alt S, or Enter in a chat or mail message box), opens a run dialog (Super R, Alt F2), or closes a window with unsaved changes (Alt F4, Control W, Control Q; that last one needs a click). Your own spoken "press control enter" is not asked about. Where Footman can't tell whether there is unsaved work, it closes and says so. Some chords are never pressed by voice (`keys.deny`: Control Alt Delete, Control Alt with an F key, Super Space, and Footman's own hotkeys). Details: [ADR-0059](../adr/0059-spoken-key-chords.md).

Say "Alfred, replace brown with red" to edit the text in the field you are in (an app that exposes its text to accessibility tools; it never reads password fields or terminals). It finds whole words nearest the cursor. With two matches it selects the nearest and asks "Replace this one?"; answer "yes", "next", "the second one" or "no". Also: "find brown", "select the last sentence" (or this paragraph, line or word; "select from A to B"), "replace all brown with red", "replace this with red", "delete that", "delete this sentence", "after thanks write kind regards", "insert kind regards after thanks", "go to the end of the paragraph", "go to the end and write see you soon", "undo that" and "put it back". Deleting more than 200 characters, or everything, asks for a click first (`handsfree.large_edit_chars`); "replace all" asks above five matches (`handsfree.replace_all_confirm`); a close but inexact match is never changed without your yes. Details: [ADR-0060](../adr/0060-spoken-text-editing.md).

Say "Alfred, show numbers" to put a small numbered badge on every button, link, tab and field of the window you are in, then say "click 7" (or just "7", or "number seven"; no wake word needed while the numbers are up). "Hide numbers" or "cancel" removes them; so does a 15 second wait (`handsfree.numbers_timeout`), switching windows, "stop", or any other command. It shows up to 99 badges (`handsfree.max_numbers`), nearest the cursor first, and never over password fields or other sensitive controls. The badges are only digits and you can click straight through them. A button named Send, Delete and the like still asks first, as when you click it by name. An element with no click action, such as some icon-only buttons, can only be clicked with a pointer, which Footman does not yet have on Linux; it tells you so. Needs screen control (below) and KDE Plasma. Details: [ADR-0068](../adr/0068-numbered-overlay.md).

## Reading to you

Highlight some text and say "Alfred, read this" (or "read the selection", "read what's highlighted", "read that out") and Footman reads it aloud, a sentence at a time; "Alfred, stop" cuts it off. If nothing is highlighted it says so. "Read the clipboard" or "read what I copied" reads what you copied; it is never read unless you ask. Escape codes, boxes and rules are skipped and a web address is read as "a link to" its site. A long text is read up to `reading.max_chars` (20000 characters), and Footman says how many words it left out.

"Alfred, read the terminal" (or "read the last output", "what does the terminal say") reads what the last command printed, at most `reading.terminal_lines` lines (15), from the terminal that has focus. It needs screen control (below); without it, highlight the text and say "read this". "Read this" still answers a "Read it?" about a message while one is waiting.

"Explain this", "summarize this" and "what does this error mean" send the highlighted text to the AI, but only once you allow the `selection` item in `context.cloud` or `context.local` (adding it asks for a click). Terminal text is never sent to the AI; highlight the part you want explained. Nothing it reads is logged. Details: [ADR-0070](../adr/0070-read-it-to-me.md).

## Running commands

"Alfred, what's my public IP and copy it" works out of the box: Footman asks `net.public_ip_url` (one HTTPS request to `https://ifconfig.me/ip` by default), says the address and puts it on your clipboard. Leave out "copy it" to just hear it; "what's my local IP" reads your network addresses without asking anyone. The assistant can also copy anything it found for you ("copy that address").

Footman can run commands on this computer for you, such as "Alfred, how much disk space do I have" (`df -h`) or "Alfred, run nvidia-smi". This is **off** until you switch it on in the settings page (Permissions, Running commands) or in `config.toml` (`[commands]` `shell = "ask"`). It can never be switched on by voice; "set commands shell to off" by voice switches it off at once.

| `commands.shell` | What happens |
|---|---|
| `off` (default) | The assistant cannot run commands, and tells you how to switch them on. |
| `ask` | Every command asks first, showing the exact command line. A spoken "yes" is enough for a short command that only reads (`df -h`, `uptime`); anything else needs a click. |
| `allowlist` | Commands on `commands.allow` run without asking; everything else asks, as in `ask`. |

The default `commands.allow` list is read-only: `uptime`, `df -h`, `free -h`, `ip -brief addr`, `curl -s https://ifconfig.me`, `hostname`, `date`, `whoami`, `nvidia-smi` and `sensors`. An entry is a program and its arguments exactly as written, or ending in ` *` for any further arguments (`git log *`); shell operators (`; | & > < $`) are not allowed.

Commands run in your home folder without a shell, with no input, for at most `commands.timeout` (20 s), with Footman's own keys removed from their environment. "Alfred, stop everything" kills a running command and everything it started. Whatever a command prints is treated like a web page: the assistant reads it, but anything it does next asks you first. Commands that use `sudo`, delete, install or remove software, stop programs or services, write files, `git push`, or chain several commands with a shell always need a click, whatever your list says, and so does every command once something untrusted is in the conversation. The action log records each command line and how it ended, never its output.

This is not a sandbox: a command you allow can do anything you can. Read the command line before you click Allow. Details: [ADR-0076](../adr/0076-run-commands-and-clipboard.md).

## Background jobs

Ask for something long, such as "Alfred, add tests for the parser in ~/code/parser", and Footman hands it to Claude Code in the background and tells you when it is done. You need the Claude Code program (`claude`) installed and signed in; without it, Footman says background work isn't available.

Footman never edits your own checkout. It makes a fresh git worktree of the project on a new branch (`footman/job-…`, under Footman's data folder), runs Claude Code there without a shell or network tools, and leaves the change for you: the finished job says which branch and folder it is in, and nothing is committed, merged or pushed. Look it over with `git diff HEAD` in that folder (the change is staged there, so plain `git diff` shows nothing), merge it yourself if you like it, and remove it with `git worktree remove <folder>` when you are done. Two jobs run at once by default (`jobs.max_concurrent`); more wait their turn. `jobs.code_edits.new_branch` and `jobs.code_edits.show_diff` choose whether the worktree gets a branch and whether the diff is shown on the job's final update. Details are in [ADR-0089](../adr/0089-claude-code-worker-and-job-queue.md).

## Your voice: limiting what other voices can do

Footman can learn your voice and then limit what other people in the room can do by talking to it. It is off until you teach it your voice.

Teach it once, with Footman running (setup offers to do it right after the microphone check):

```
footman voice enroll
```

or in the settings page, Permissions, Your voice, "Teach Footman your voice". Footman shows six short sentences, one at a time; read each aloud in your normal voice, from where you usually speak. It takes about a minute. Footman keeps only a summary of your voice (a list of numbers in `voice/owner.json` in its data folder, readable only by you), never a recording. Enrolling again replaces it; `footman voice forget` (or "Forget my voice" on the page) deletes it, and then every voice is treated as yours again. `footman voice status` shows whether your voice is known and the last voice heard.

Enrolling sets `speaker.mode` to `limit` (if it was `off`). Then, for each command spoken after the wake word:

| Who is speaking | `limit` | `owner-only` |
|---|---|---|
| You | Everything, as before. | Everything, as before. |
| A voice Footman does not know | Questions, the time and weather, reading things aloud. Anything that opens, types, clicks, sends, deletes, runs commands or changes settings gets "Sorry, I don't know your voice, so I can only answer questions." | Ignored: no reply at all. |
| A guest you allowed | Questions and everyday things (open, play, volume), but not sending, deleting, running commands, starting tasks or changing settings. | The same. |
| Anyone, in under a second (too short to tell who) | The same as a guest. | The same as a guest. |
| Anyone, when Footman cannot check voices (the speaker model is missing, say) | The same as a voice it does not know. | Ignored. |
| Anyone | "Stop", "cancel", "never mind", "be quiet", "pause" and "Alfred, stop everything" always work. | The same. |

When Footman refuses someone in `limit` mode it asks you, with a notification (and on the settings page's Permissions tab), whether to let that voice in as a guest for `speaker.guest_minutes` (60 by default). Only a click allows it: a spoken "yes" never does, because the person asking could say it. Guests are kept in memory only and are gone when Footman restarts; "End guest access" on the page or `footman voice guests end` ends it at once.

Settings (Permissions, Your voice, or `config.toml`): `speaker.mode` (`off`, `limit`, `owner-only`), `speaker.threshold` (how alike a voice must sound to yours, 0.6 by default; the page shows the last score to tune it with), `speaker.guest_minutes` and `speaker.adapt` (on: your clearly recognized commands slowly update the summary, so a cold or another microphone does not lock you out; what you enrolled always keeps most of the weight). By voice you can only tighten them ("set speaker mode to owner only", "turn off speaker adapt"); loosening them needs a click.

What it does **not** do:

- **It is not a defense against recordings or voice clones.** A recording of you, or a cloned voice, sounds like you to it. Everything that needed a click before still needs a click.
- Someone whose voice is close to yours (a sibling, say) may be taken for you. If that happens, raise `speaker.threshold` to 0.7 or so.
- A very short command (under about a second) cannot be checked, so it gets only what a guest gets. Footman checks the wake word together with the command, so "Alfred, ... send it" usually counts as long enough; if you are refused, say it again with the wake word, in one go. A bare spoken "yes" is short too: it can approve an everyday action, but anything that sends something needs an answer long enough to recognize you ("Alfred, yes please") or a click. A destructive action always needs a click anyway.
- Only you can clear the conversation ("start over"), and no other voice, short or not, hears what you asked before.
- If Footman knows your voice but cannot check voices (the speaker model was deleted, say), every voice is treated as one it does not know until you fetch the model again (`footman models fetch titanet-small-en`) or forget your voice; `footman voice status` and the settings page say so.
- The push-to-talk keys are never checked: pressing a key on your keyboard is like a click. Neither is anything typed into `footman say`.
- Speech inside a dictation session you started is not checked again.
- A voice it does not know can still ask Footman to read your notifications aloud, as someone in the room could read your screen.

If Footman refuses you, say it again a little closer to the microphone, use a push-to-talk key, or enroll again. The action log records who was speaking for each action (owner, guest, unknown, unverified for speech too short to check, or failed for speech that could not be checked); audio and voice summaries are never logged. Details: [ADR-0077](../adr/0077-speaker-recognition.md).

## One plugin's own permissions

Each kind of action (reading, doing things on this computer, sending things out, deleting) has one policy on the settings page's Permissions tab: just do it, ask me first, or never. A plugin can have its own policy at any of those levels, for example "the email plugin may send without asking me", or "never let the Signal plugin delete anything". Set it on the Plugins tab, under the plugin's "Its permissions", or in `config.toml`:

```toml
[plugins.email.permissions]
outward = "auto"     # auto | confirm | deny; a level left out follows [permissions]
```

By voice you can make a plugin stricter at once: "Alfred, set the email plugin's outward actions to never" (or "to ask me first"). Making it less strict by voice asks you to click Allow first, like the other security settings. "What are the outward actions for the email plugin?" says what applies.

A plugin's own policy never lifts these, whatever it says:

- once something untrusted (a web page, a message, a plugin's own output) is in the conversation, anything but reading asks you first;
- a plugin you have not approved asks before every call;
- deleting needs a click, never a spoken yes;
- a voice Footman does not know, or a guest, is limited as before ([Your voice](#your-voice-limiting-what-other-voices-can-do)).

Details: [ADR-0081](../adr/0081-per-plugin-permission-overrides.md).

## Profiles: work mode, gaming mode

A profile is a named set of settings, such as work, home or gaming. Make one on the settings page (Settings, Profiles) or in `config.toml`:

```toml
[profiles.work]
replies.speak = "never"
notifications.enabled = false
permissions.act = "confirm"

[profiles.gaming]
input.wake_word = false
```

Then say "Alfred, work mode", "switch to gaming mode", "back to normal" or "what profile is on". Settings that apply at once do; Footman says which ones wait for a restart. While a profile is on, changing one of its settings changes it in the profile.

A switch that only changes ordinary settings, or makes Footman stricter, happens at once by voice. One that makes Footman less strict, such as leaving work mode above (its `permissions.act` goes back to your usual one), asks you to click Allow first, like the other security settings. A voice Footman does not know, or a guest, cannot switch profiles. Details: [ADR-0085](../adr/0085-profiles.md).

## Settings that need a click

Some settings affect your security or privacy: where your words go (the AI provider and its address, model and key, the worker), what the AI may see or remember, what is kept on disk and for how long (transcripts, the action log), what may run (commands, plugins), and safety features (the deny lists, the action log, the tray icon, the settings page). The settings page marks them "sensitive". By voice you can make each of these stricter at once, for example "turn off transcript history", "set history retention days to 7", "turn off trusted opens" or "set reading AI max chars to 2000"; making one less strict, such as turning transcripts back on, asks you to click Allow first. A profile switch that would make one less strict asks too, and the settings page asks you to confirm any change to one. The full list, with the reason for each, is in [ADR-0015](../adr/0015-security-confirmations-and-untrusted-content.md).

## Turning on screen control

Editing the text in an app ("replace brown with red") and, later, clicking things by name need Footman to see what is in other apps. On Linux that goes through the desktop's accessibility service (AT-SPI). It is **off by default**.

Turn it on:

```
footman a11y enable
systemctl --user restart footman.service
footman a11y check
```

`footman setup --screen-control` does the same during setup (an interactive setup asks first). To turn it off again: `footman a11y disable` (or `footman uninstall`, which removes everything setup wrote).

What it changes, all inside your home folder:

- The setting `handsfree.accessibility` becomes `auto` (`off` and `on` are the other values; it takes effect when Footman restarts). With `auto`, Footman switches the desktop-wide accessibility switch on when you first use a screen command and off again when it stops, as a screen reader does. With `on` it does that at start-up, so apps you open afterwards expose themselves. A few toolkits do a little extra work for every widget while the switch is on.
- For Brave, Chrome, Chromium, Edge, Vivaldi and the Electron apps (VS Code, Slack, Signal, Teams, Discord, Obsidian), a copy of the app's menu entry is written to `~/.local/share/applications` with `--force-renderer-accessibility` added to every launch command. Without that flag these apps do not expose page text. Every file is recorded in the install receipt and starts with a marker line; `footman a11y disable` removes exactly those files, and never one you wrote yourself. System files are never edited and nothing needs `sudo`. **Quit the app completely and start it again from the menu** for the flag to apply. It does not apply to an app started from a terminal, a Flatpak or a Snap; for those add the flag by hand.
- Nothing is read until you give a screen command, text is never sent to an AI unless `screen` is in `context.local` or `context.cloud`, and password fields, the apps in `handsfree.deny_apps` and fields whose names contain a word in `handsfree.secret_words` are never read or changed (ADR-0046 section 9).

`footman a11y check` tells you, in plain words, whether the accessibility bus is up, whether the desktop switch is on, and for the app you are in (`--app NAME` picks another, `--json` is for scripts) and the other apps on the bus: its toolkit, whether it shows its page or document, and the exact fix when it does not (for example "Brave: browser buttons yes, page text no" and the command to run). It reads roles and counts only, never any text or names, and never changes the desktop switch. `footman status` shows one line, `screen:`, with the setting, how many apps are reachable and any Chromium app still without the flag.

Which apps work:

| App | What to expect |
|---|---|
| GTK apps, Firefox, LibreOffice | Work once the switch is on. Apps that were already running may need a restart. |
| Qt and KDE apps (Kate, Dolphin, Okular, KMail) | Work once the switch is on. If one still shows nothing, start it with `QT_LINUX_ACCESSIBILITY_ALWAYS_ON=1` set; Footman does not set that for you. |
| Brave, Chrome, Chromium, Edge, Electron apps | Page text needs the flag above; `footman a11y enable` adds it. |
| Konsole and other terminals | Read at best; Footman never edits terminal text this way. |
| Games, canvas apps, remote-desktop views | Expose nothing; Footman says so. |

Details: [ADR-0046](../adr/0046-hands-free-accessibility-layer.md), [ADR-0061](../adr/0061-atspi-backend.md), [ADR-0062](../adr/0062-screen-control-enablement.md).

## Files by voice

Say "Alfred, open my budget spreadsheet", "open the last PDF I downloaded", "open notes dot text", "show recent files", "find the file called invoice" or "open the Downloads folder". One match opens in your default app; with several, Footman reads a numbered list ("budget.ods in Documents") and you say "the second one" or "cancel". Kind words narrow the search: spreadsheet, document, text file, PDF, presentation, picture, video, song. Footman looks in Documents, Downloads, Desktop, Pictures, Music and Videos (add more in `files.extra_roots`, skip folders with `files.exclude`), never in hidden folders or other drives, and stops at `files.search_timeout`. It uses KDE's Baloo index when you have it. It only opens: it never reads, changes, moves or deletes a file, and it refuses programs and scripts. File names stay out of Footman's log, and the AI sees names only, never folders or contents. Details: [ADR-0067](../adr/0067-files-by-voice.md).

## Local models and other AI providers

Besides Claude, Footman can use **Gemini** (`ai.provider = "gemini"`), **Ollama** (`ai.provider = "ollama"`) and any server that speaks OpenAI's chat API: **OpenAI** (`"openai"`), **OpenRouter** (`"openrouter"`), **LM Studio** (`"lmstudio"`), **llama.cpp**'s `llama-server` (`"llamacpp"`) and **vLLM** (`"vllm"`). Each has its own section with its usual address already filled in; set `model`, and `url` when the server is elsewhere:

```toml
[ai]
provider = "ollama"
mode = "offline"                 # nothing in the AI path leaves this computer and your network

[ai.providers.ollama]
url = "http://localhost:11434"
model = "llama3.2"               # pick a model that can use tools, or Footman can only talk
```

Gemini, OpenAI and OpenRouter need a key: `footman setup --provider gemini` (or `openai`, `openrouter`) stores it in the keychain and sets `api_key = "keychain:gemini"`. Local servers need none. Gemini uses `gemini-3-flash-preview` unless you set `model`, and answers web questions with Google Search when `ai.web_search` is on (Gemini 3 models only). The settings page lists each provider's settings under **ai**.

To cap what a cloud provider can cost, set `ai.budget.<provider>.monthly_usd` (for example `ai.budget.claude.monthly_usd = 10`) on the settings page or in `config.toml`. Footman adds up an estimate of each call's cost; at `warn_at` of the limit (0.8 by default) it shows a notification once, and at the limit it stops using that provider until next month and says so. The figures are estimates from a built-in price table, so check your provider's bill too. 0 or unset means no limit, and a model on your own computer is never counted. Details: [ADR-0088](../adr/0088-ai-spend-limits-and-unused-settings.md).

With `ai.mode = "offline"` or `"local-first"`, Claude and Gemini are refused, and the other providers' requests go only to this computer and your local network (private addresses such as `192.168.x.x`); anything else is refused before it is sent, and the log says why. A model that cannot use tools still answers, but cannot act for you; the log names it. If Ollama runs on another machine, give its IP address (`http://192.168.1.20:11434`) rather than a name, or use offline mode, so that what the AI may see follows `context.local`. Details: [ADR-0082](../adr/0082-ollama-and-openai-compatible-providers.md), [ADR-0083](../adr/0083-gemini-provider.md).

## Web answers with a local model

With Claude, "Alfred, what's the weather today?" is answered from Claude's own web search (`ai.web_search`, on by default). Ollama and other local models cannot search the web, so they say they have no web access. Install the web search plugin to give them answers too: `footman plugin install websearch`. It searches through a SearXNG server you run yourself (private, no key) or the Brave Search API (one key, nothing to run), and the assistant answers in a sentence or two and says which site it found it on. It may also read one public page from the results; it never reads pages on your computer or your network. While Claude's own search is on, the plugin is not used. Setup and privacy: [plugins/websearch/README.md](../../plugins/websearch/README.md). Details: [ADR-0078](../adr/0078-web-search-plugin.md).

## The tray icon

On KDE Plasma (and any desktop whose panel shows status notifier icons) Footman puts a microphone icon in the system tray, so you can always see what it is doing without the command line. The icon changes with the microphone: grey and slashed (`microphone-sensitivity-muted`) when it is off, a microphone when it is listening for the wake word, a red record dot while it is capturing speech (the panel keeps it visible even in a hidden-icons area), and a sound-bars icon while Footman is working on a command or speaking a reply. Hover over it for the persona's name and the state.

A left click switches wake-word listening on or off (the same as `footman listen`); after a stop it also opens the microphone again. A right click opens the menu:

- a status line (not clickable);
- **Listening for wake word** (a check mark) and **Quiet mode** (a check mark);
- **Stop everything**, the same break-glass stop as the hotkey and "Alfred, stop everything": it cancels all work and speech and mutes the microphone;
- **Settings…** and **Plugins…**, which open the local settings page in your browser, signed in (they are greyed out when `ui.web` is off);
- **Pending confirmations**, when Footman is asking you something: each one shows what would happen, with **Allow** and **Deny**. Clicking here is the same as clicking the notification's buttons, so it also answers questions that voice cannot;
- **Quit Footman**, which stops the daemon cleanly (it does not restart on its own; start it again with `systemctl --user start footman.service` or the next login).

To turn the icon off, set `ui.tray = false` (it applies at the next start). With no system tray the icon simply does not show. Details: [ADR-0071](../adr/0071-tray-icon.md).

## The settings page

Say "Alfred, open settings" (or "open Footman settings", "show plugins") and your browser opens a page with five sections, or run `footman ui` in a terminal. `footman ui --print` prints the link instead of opening it.

- **Status**: whether Footman is running, the microphone, quiet mode, the persona and the engines. "Turn listening on" also reopens the microphone after a stop. Screen control is shown with how to turn it on in a terminal (`footman a11y enable`, then restart).
- **Plugins**: what is installed and what you can install. Each installed plugin has an "Its permissions" section: whether its tools may just go ahead, must ask you first or may never run, at each level, or "Follow global" for your choice on the Permissions page (see [One plugin's own permissions](#one-plugins-own-permissions)). Before an install it shows what the plugin will do, what it asks for, and what it will download (each address and its fixed checksum); nothing happens until you tick the box and press Install. Passwords go straight to your keychain and are never shown again. The Signal link code appears on the page for you to scan.
- **Permissions**: for each kind of action, whether Footman just does it, asks you first, or never does it, with a plain explanation, plus a policy for each plugin and anything waiting for your Allow or Deny.
- **Settings**: every setting, with its description, default and limits. Changes keep the comments in `config.toml`. Settings that affect security or privacy ask you to confirm, and those that need a restart say so, with a Restart button when Footman runs as its service.
- **Action log**: what Footman has done, newest first. It is read-only.

The **Theme** button in the header picks the colours (Match system, Daylight, Midnight, Ember, Purple Fog, Meadow); the choice is kept in your browser.

The page only exists on this computer (`127.0.0.1`, port `ui.web_port`, default 7381) and needs the one-time link, which works once and for a minute, so a bookmark of the address will say "not signed in". Switch it off with `ui.web = false`. Details: [ADR-0072](../adr/0072-local-settings-page.md).

## Plugins

Plugins add integrations with outside services. The first-party ones:

| Plugin | What it does |
|---|---|
| [email](../../plugins/email/README.md) | Read and send mail over IMAP and SMTP, with several accounts |
| [signal](../../plugins/signal/README.md) | Read and send Signal messages through signal-cli |
| [calendar](../../plugins/calendar/README.md) | Read your CalDAV calendars and ICS feeds, and (if you turn it on) remind you before events |
| [websearch](../../plugins/websearch/README.md) | Web answers through SearXNG or Brave Search, for providers that cannot search |
| [claude-sessions](../../plugins/claude-sessions/README.md) | Ask about your local Claude Code sessions, and hear when one needs you |

`footman plugin install email` (or the settings page's Plugins tab) shows what the plugin will do and download and asks you to approve it, then asks for its settings; passwords go to your keychain. `footman plugin list`, `setup`, `enable`, `disable` and `remove` manage them. Others' plugins install from a folder, a release archive checked against its SHA-256 (`https://example.com/plugin.tar.gz#sha256=...`), a git repository at one commit (`git+https://example.com/plugin.git@<commit>`), or an existing MCP server (`mcp:npx:<package>`, `mcp:uvx:<package>`); see `footman plugin -h`. Details: [ADR-0056](../adr/0056-plugin-install-and-setup.md), [ADR-0084](../adr/0084-install-from-an-address-git-and-mcp-servers.md).

On Linux each plugin runs in a bubblewrap sandbox that shows it only its own folders, the folders its manifest asks for, and the network only if it asks (`plugin_host.sandbox`: `auto`, the default, runs without it when bubblewrap is missing and says so in `footman plugin list`; `always`; `never`). `plugin_host.unsandboxed` lists plugins you let run with your full rights. Details: [ADR-0080](../adr/0080-plugin-sandbox.md).

## Uninstall

`footman uninstall` removes everything setup and later commands recorded in the install receipt: the service, the hotkeys, the files it wrote. It asks whether to keep your config and data, and separately whether to delete the API keys from your keychain. `--dry-run` shows what it would remove; `--keep-config`, `--keep-data`, `--remove-secrets` and `--purge` answer the questions in advance.

For the full design, see [docs/design.md](../design.md).
