# Footman

An open-source voice layer for your computer: clean dictation anywhere, and an assistant with a persona you choose ("Alfred, open YouTube"), who works in the background while you keep typing.

**Status:** design phase. See [docs/design.md](docs/design.md).

Contributing: see [CONTRIBUTING.md](CONTRIBUTING.md).

## Running commands

Ask for things a command would tell you, without opening a terminal:

- "Alfred, what's my public IP and copy it": answered and copied with no AI and no shell.
- "Alfred, how much disk space do I have"
- "Alfred, run nvidia-smi"

Running commands is off until you switch it on in the settings page (never by voice). Each command shows its exact command line before it runs, and anything that is not plainly read-only needs a click. See [Running commands](docs/users/README.md#running-commands).

## Your voice

Teach Footman your voice (`footman voice enroll`, or the settings page) and other voices can only ask questions: no opening, sending, deleting, running commands or changing settings, unless you let them in as a guest with a click. Stop and cancel work for everyone. Only a summary of your voice is kept, never a recording. It is not a defense against recordings or voice clones, so confirmations by click stay. See [Your voice](docs/users/README.md#your-voice-limiting-what-other-voices-can-do).

## Documentation

- [Users](docs/users/README.md): install, setup, everyday use, uninstall
- [Voices](docs/voices/README.md): making persona voices with the optional voice kit
- [Plugins](docs/plugins/README.md): writing plugins (manifest, MCP plus Footman extensions)
- [Contributing](docs/contributing/README.md): architecture, build, tests, ADRs
- Diagrams (Mermaid, rendered on GitHub):
  - [Architecture](docs/diagrams/architecture.md): the process model
  - [Pipeline](docs/diagrams/pipeline.md): the state machine from dictation to jobs
  - [Plugin handshake](docs/diagrams/plugin-handshake.md): core and plugin conversation
