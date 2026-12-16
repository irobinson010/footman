# Footman

An open-source voice layer for your computer: clean dictation anywhere, and an assistant with a persona you choose ("Alfred, open YouTube"), who works in the background while you keep typing.

**Status:** early. Linux only for now, best on KDE Plasma; there are no release binaries yet, so you build it from source. Start with [Getting started](docs/users/getting-started.md); the design is in [docs/design.md](docs/design.md).

Contributing: see [CONTRIBUTING.md](CONTRIBUTING.md).

## What it does

- Dictation into any app, by push-to-talk (F8) or "Alfred, write", with spoken editing ("scratch that", "replace brown with red").
- An assistant with a persona and a voice, woken by its name: questions, web answers, opening apps, sites and files, keys, windows and clicking by name, reading text aloud.
- AI from Claude, Gemini, OpenAI, OpenRouter, or a local model through Ollama, LM Studio, llama.cpp or vLLM; `ai.mode = "offline"` keeps the AI path on your own computer and network. Speech recognition always runs locally.
- Plugins for email, Signal, calendars, web search and Claude Code sessions, or any MCP server, each in a sandbox. A plugin is any program that speaks MCP over stdio; [sdk/python](sdk/python/README.md) helps write one in Python.
- Profiles ("work mode", "gaming mode"), a tray icon and a local settings page.
- Every action goes through a permission gate and the action log; by default anything that sends, deletes or follows from untrusted content asks first.

## Running commands

Ask for things a command would tell you, without opening a terminal:

- "Alfred, what's my public IP and copy it": answered and copied with no AI and no shell.
- "Alfred, how much disk space do I have"
- "Alfred, run nvidia-smi"

Running commands is off until you switch it on in the settings page (never by voice). Each command shows its exact command line before it runs, and anything that is not plainly read-only needs a click. See [Running commands](docs/users/README.md#running-commands).

## Your voice

Teach Footman your voice (`footman voice enroll`, or the settings page) and other voices can only ask questions: no opening, sending, deleting, running commands or changing settings, unless you let them in as a guest with a click. Stop and cancel work for everyone. Only a summary of your voice is kept, never a recording. It is not a defense against recordings or voice clones, so confirmations by click stay. See [Your voice](docs/users/README.md#your-voice-limiting-what-other-voices-can-do).

## Documentation

- [Getting started](docs/users/getting-started.md): build, setup, first commands, privacy in short
- [Users](docs/users/README.md): everyday use, settings, plugins, uninstall
- [Voices](docs/voices/README.md): making persona voices with the optional voice kit
- [Plugins](docs/plugins/README.md): writing plugins (manifest, MCP plus Footman extensions), and the [Python SDK](sdk/python/README.md)
- [Local API](docs/api/v1.md): the JSON-RPC API that the CLI, tray and settings page use
- [Decisions](docs/adr/README.md): the architecture decision records
- [Contributing](docs/contributing/README.md): architecture, build, tests, ADRs
- Diagrams (Mermaid, rendered on GitHub):
  - [Architecture](docs/diagrams/architecture.md): the process model
  - [Pipeline](docs/diagrams/pipeline.md): the state machine from dictation to jobs
  - [Plugin handshake](docs/diagrams/plugin-handshake.md): core and plugin conversation
