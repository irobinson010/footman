# Getting started

The short path from nothing to talking to Footman. Everything else is in the [user guide](README.md).

Footman runs on Linux today, and works best on KDE Plasma (Wayland). There are no release binaries yet, so you build it from source.

## 1. Build

You need Go (the version in `go.mod`), cmake and a C++17 compiler. For a GPU, add `glslc` and the Vulkan headers (`libvulkan-dev`).

```bash
git clone https://github.com/irobinson010/footman
cd footman
make native       # bin/footman with the real speech engines (CPU and Vulkan)
```

`make build` gives a binary without speech engines; it cannot listen. `make native ACCELS=cpu CPU_VARIANTS=generic` is the quickest build if you have no GPU.

## 2. Set up

```bash
bin/footman setup
```

Setup asks what the assistant should call you, the persona (Ashford by default; also Klaus, Lucy and Pettigrew), the AI provider (`claude`, `openai`, `gemini` or `ollama`), its API key and the push-to-talk key (F8). The key goes into your OS keychain, never into a file. It then downloads the speech models (each checked against a fixed SHA-256), installs a systemd user service (`footman.service`) and starts it, checks your microphone, and offers to learn your voice. Everything it writes is recorded in an install receipt, so `footman uninstall` can remove exactly that.

Run `bin/footman setup -h` for the flags (`--non-interactive`, `--skip-models`, `--no-service`, `--screen-control` and others). For a local model, pick `ollama` and see [Local models and other AI providers](README.md#local-models-and-other-ai-providers).

## 3. First commands

Say the persona's name, then what you want. With the default persona:

- "Ashford, what time is it?"
- "Ashford, open YouTube"
- "Ashford, write" and then talk: what you say is typed where your cursor is, until you say "stop dictation".
- "Ashford, stop everything": stops all work and speech and mutes the microphone. `footman stop` and the tray icon's **Stop everything** do the same.

Or hold F8 and talk to dictate, and hold Shift+F8 to give a command, with no wake word.

From a terminal:

```bash
footman status                     # is it running, and what is it doing
footman say "what time is it"      # a command as text
footman listen off                 # stop listening for the wake word (on to resume)
footman quiet on                   # replies shown, not spoken
footman mic check                  # is the microphone loud enough
```

## 4. Where settings live

- Settings: `~/.config/footman/config.toml`. Edit it by hand, or use the settings page: say "Ashford, open settings" or run `footman ui`. The page only exists on this computer and needs a one-time link.
- Data (history, action log, models, your voice summary, installed plugins and personas): `~/.local/share/footman/`.
- API keys and plugin passwords: the OS keychain. `config.toml` only names them (`keychain:claude`).

Some settings can be changed by voice ("Ashford, turn quiet mode on"). Anything that loosens security or privacy needs a click.

## 5. Plugins

```bash
footman plugin list              # installed, and the ones you can install
footman plugin install email     # or signal, calendar, websearch, claude-sessions
```

Install shows what the plugin will do, what it asks for and what it downloads, and asks you to approve it. The settings page's Plugins tab does the same. You can also install from a plugin folder, a release archive with its SHA-256, a git repository at one commit, or an existing MCP server (`footman plugin -h`). Each plugin's README is in [plugins/](../../plugins/). To write one, see [the plugin guide](../plugins/README.md).

## 6. Privacy and security, in short

- **Your words go to the AI provider you chose**, with only basic system information (OS, desktop, time) unless you allow more (`context.cloud`, `context.local`). With `ai.mode = "offline"` and a local model, nothing in the AI path leaves your computer and network.
- **Speech recognition runs on your computer.** Audio is not sent anywhere or kept.
- **Actions are gated.** Reading just happens; sending, deleting and anything a web page or message suggested ask first, and deleting always needs a click. Every action is in the action log (`footman actions`).
- **Running commands is off** until you switch it on in the settings page.
- **Screen control is off** until `footman a11y enable`.
- **Plugins run in a sandbox** (bubblewrap, when it is installed) that shows each one only its own folders, and the network only if it asks.
- **Other voices** can be limited to questions once you teach Footman yours (`footman voice enroll`). It is not a defense against recordings.
- **Transcripts** of what you said are kept for 30 days (`history.transcripts`, `history.retention_days`).

## 7. Uninstall

```bash
footman uninstall               # asks what to keep
footman uninstall --dry-run     # shows what it would remove
```

It removes the service, the files setup wrote and, if you say so, your config, data and keychain entries.
