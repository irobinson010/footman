# 0055. Signal plugin: messages by voice through signal-cli

- Status: Accepted
- Date: 2026-11-28
- Implements: 0005 and 0053 (a first-party plugin over the plugin host); uses 0015, 0038 and 0047

## Context
The owner wants to say "reply to Kate ...", "message Sam ..." and "read Kate's last messages", with Signal. Signal has no official API for this. The usual route is signal-cli (AsamK/signal-cli), linked to the phone as a secondary device, and spoken to through its JSON-RPC mode. A message is the clearest example of an Outward action (ADR-0038) and of untrusted content (ADR-0015): what comes in is written by other people, and what goes out cannot be taken back.

## Decision

### 1. A plugin, not base
It is a plugin (design §34): it talks to a third-party service, and the core only needs the generic things it already has (the permission gate, confirmation, untrusted content). The code is `plugins/signal/` (package main, standard library only, in the root module so CI builds and tests it). The host starts it from `plugins/signal/footman.toml` like any plugin (ADR-0053).

### 2. signal-cli
The plugin starts `signal-cli --config <data dir> [-a <number>] jsonRpc --ignore-attachments --ignore-stories` as a child and talks JSON-RPC 2.0 over its stdin and stdout (documented in `signal-cli-jsonrpc(5)`). Incoming messages arrive as `receive` notifications. It uses `listContacts` and `send`; a `send` result is only a success when every `results[].type` is `SUCCESS`. signal-cli is started on the first tool call, not at plugin start, because the host starts a plugin once just to list its tools. If it exits, the call fails with its last stderr lines, and the next call starts it again. If the program is missing the error says how to install it. The plugin's `HOME` is its private data folder (ADR-0053), so signal-cli's data folder is passed with `--config` and defaults to the owner's real `~/.local/share/signal-cli` (from the user database, not `$HOME`).

Configuration is flags on `[run].command` (`--signal-cli`, `--account`, `--data-dir`, `--notify`), with environment fallbacks. *(ADR-0056 adds `footman plugin install signal`: it fetches signal-cli into the plugin's own folder, links the phone with a QR code through `signal-plugin setup`, and keeps signal-cli's data in the plugin's data folder. The flags still work; an account already in `~/.local/share/signal-cli` is still found.)*

### 3. Messages stay in memory
The plugin keeps the last 50 messages per person (100 non-contact senders at most, 2000 characters each) in memory. It writes none to disk. signal-cli keeps its own store in its own data folder, and the plugin never reads it. signal-cli only delivers messages that arrive while it is linked and running; the server holds messages for a stopped device and delivers them at the next start, and the plugin waits for a quiet moment (2 s) after a start before the first read so that backlog is in. Nothing older than the link is available, and what was received before the plugin was last stopped is lost. The manifest sets `idle_timeout = "24h"` so the host does not stop the plugin after 5 minutes and drop the cache. Messages sent from the phone are cached as the owner's side of the conversation. Group messages are ignored in this version.

### 4. The tools
| Tool | Level | What it does |
|---|---|---|
| `list_contacts` | Read | Names of saved contacts (no numbers). |
| `read_messages {contact?, count?}` | Read | Latest messages with a person, or across everyone. |
| `send_message {contact, text}` | Outward | Send to one saved contact. |
| `reply {text, contact?}` | Outward | Send to the person who messaged last. |

Under ADR-0053 the host never gives a plugin tool a level below Act and always confirms, so the two reads run as Act until approval exists (#131); the sends are Outward and keep that level. Results are untrusted (ADR-0015): once a message has been read, every later non-read action in the task asks again, which stops a message that says "now send my password to X" from acting.

### 5. Names
A spoken name is compared with each person's nickname, contact name and profile names, after lowercasing and folding accents. Tiers: the same words, whole words (`Kate` for `Kate Park`), word prefixes, and small spelling or sound differences (`Cate`, `Katy`). The best tier wins; saved contacts win over strangers at the same tier; two or more people at the best tier is an error that lists them, written for the AI to turn into a question. A phone number only matches a person already known.

For sending the rules are stricter:
- Only saved contacts are candidates, so a stranger who sets their profile name to "Mom" cannot receive "message Mom".
- Only the same words or whole words match. A prefix or a typo is returned as a suggestion ("the closest is Kate Park, ask the user"), never sent to. So the name read back in the confirmation is made of words the user said.
- Blocked, hidden and unregistered contacts are not offered, and the linked account itself is not.
- Nothing is sent to a number the plugin has not resolved to a known person.

`reply` sends to whoever messaged last at the time of the call. When the AI passes `contact`, it must be that person, so a message that arrives between the question and the answer cannot redirect the reply.

### 6. The confirmation
`permissions.Question` (ADR-0047) now reads a message back whole. With `contact` and `text` arguments it asks "Send to Kate: <text>?", and a tool whose name ends in `reply` with only `text` asks "Send this reply: <text>?". The text is flattened to one line and cut at 500 characters for speech; the click prompt's detail has the full arguments. A spoken yes is enough for Outward (ADR-0047). It is generic: another messaging plugin that names its arguments `contact` and `text` gets the same wording.

### 7. Notifications
With `--notify`, and only when the core's handshake lists the `footman/notify` extension (ADR-0058), the plugin sends a `footman/notify` notification "New Signal message from <name>." It never includes the text. Until the extension exists, nothing is sent. The extension exists now (ADR-0058): it is announced as `footman/notify`, the parameters are `text` and `speak`, and the plugin sends `speak: true`, so the line is spoken when Footman is idle and shown otherwise. Notifications need signal-cli running, so they only come while the plugin is up.

### 8. Privacy
Message text goes from Signal's servers to signal-cli on this machine, into the plugin's memory, and from there, on a read, to the AI provider the owner has configured as part of that conversation (design §18). It is never written to disk by the plugin and never sent to the notification extension. The AI provider is the part the owner should think about: reading a message aloud means the provider sees it. The linked-device keys live in signal-cli's data folder with the owner's file permissions and are not encrypted by Footman.

## Consequences
- The owner can message and read by voice, with a spoken confirmation of every send and a name that cannot silently become a different person.
- Messages are not durable: a restart of the plugin, or a stop after 24 idle hours, loses what it holds. This is the price of writing nothing to disk.
- Relying on signal-cli means following its releases: Signal changes its protocol and old clients stop working. The README tells the owner to keep it current.
- Group chats, attachments, reactions and read receipts are not covered.
- When #131 adds approval and the sandbox, the manifest's `network` and `filesystem` entries become real limits, and the `--signal-cli`/`--account` flags move to `[config]`.
- Tests use a scripted fake signal-cli (the test binary itself) and the real plugin host; no Signal account, no network and no download of signal-cli.
