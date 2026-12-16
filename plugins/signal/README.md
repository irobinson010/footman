# Signal plugin

Read and send Signal messages by voice:

- "Read Sam's last messages to me."
- "Any new messages?"
- "Reply to Kate, yes, noon works."
- "Message Sam, I'm running ten minutes late."

It is a first-party Footman plugin (ADR-0055) that runs [signal-cli](https://github.com/AsamK/signal-cli) as a secondary device linked to your phone, the way Signal Desktop is. There is no official Signal API, so this is the usual route. Your phone stays the main device.

## Privacy model

Read this before you link anything.

- **Your messages pass through your machine and, when you ask to hear them, the AI provider.** Messages arrive from Signal's servers into signal-cli on this computer. When you say "read Sam's messages", the text goes into the conversation with the AI provider you configured for Footman (cloud or local; design section 18), because it has to be read to you. If that provider is a cloud service, it sees those messages.
- **The plugin writes nothing to disk.** It keeps the last 50 messages per person in memory, and they are gone when the plugin stops. signal-cli has its own data folder (`<data>/plugins/signal/data/signal-cli`, private to you) with the linked device's keys and its own message store; the plugin never reads it. Those files are protected only by your file permissions, so use disk encryption.
- **Only what happens while it runs is visible.** signal-cli delivers messages received while it is linked and running. The plugin cannot read your history from before the link, or from the phone. Messages that arrive while the plugin is stopped wait on Signal's servers and are delivered when it starts again (for a limited time), but anything it had already received and then lost on a stop is gone.
- **Every send is confirmed by you** (unless you change that, below). Footman reads back "Send to Kate: <text>?" and waits for a spoken "yes" or a click. After you have had a message read to you, other actions in the same task ask again, so a message cannot make Footman do things. See "How sends are protected" below.
- **Notifications never contain message text.** If you turn them on (`--notify`, below), they say who a message is from and nothing else.
- Group chats, attachments, reactions and read receipts are not handled in this version. Messages with attachments show as "an attachment".

## Install

```sh
footman plugin install signal
```

That is all you type. It will:

1. Tell you what the plugin does and what it needs, and ask **y/N**.
2. Look for signal-cli. If you have a recent one (0.14.0 or newer), it uses it. If not, it downloads the official signal-cli 0.14.10 build for Linux on x86-64 (no Java needed; on other computers install signal-cli yourself first), checks it against a fixed checksum, and keeps it in the plugin's own folder. It never uses `sudo` and never writes to `~/.local/bin`.
3. Show a QR code in the terminal. On your phone, open **Signal, Settings, Linked devices, Link new device**, and scan it. The code stops working after a few minutes; run `footman plugin setup signal` for a new one.
4. Ask your phone for your contacts and say "Linked as +1********23" (most digits hidden).
5. Switch the plugin on. When Footman runs as a service it is restarted for you; otherwise restart it (`systemctl --user restart footman`).

The plugin comes with Footman, in its `plugins/` folder. If you run Footman from a source checkout, the install builds the plugin with Go (install Go from <https://go.dev/dl/> if it says it is missing).

Other commands:

```sh
footman plugin setup signal      # link the phone again, or fetch signal-cli again
footman plugin disable signal    # switch off, keep everything
footman plugin enable signal
footman plugin remove signal     # uninstall; it asks whether to keep the data folder
```

Everything lives in `<data>/plugins/signal/` (on Linux `~/.local/share/footman/plugins/signal/`): `app/` is the plugin, `deps/` holds signal-cli, and `data/signal-cli/` holds your linked account's keys. Removing the plugin and answering no to "keep the data folder" deletes the keys. Also remove the **Footman** device on the phone (Signal, Settings, Linked devices) so the phone forgets it.

signal-cli stops working when it is more than about three months old. When Signal tells you so, update Footman (the plugin's pinned signal-cli moves with it) and run `footman plugin install signal` again.

### If you already have signal-cli

It is used when it is new enough. If you linked it yourself earlier (account in `~/.local/share/signal-cli`), the plugin keeps using that account, and setup says "already linked". To link again from scratch, run `footman plugin setup signal` and answer yes.

In Footman's plugin sandbox (ADR-0080, Linux with bubblewrap) the plugin sees only its own folders, so an account in `~/.local/share/signal-cli` is out of its sight: the plugin finds no linked account. Run `footman plugin setup signal` to link again into the plugin's own folder, then remove the old **Footman** entry under Linked devices on the phone. A signal-cli you installed yourself still works in the sandbox: it is shown read-only, with the Java runtime it needs. The manifest lists Signal's own servers (`chat.signal.org` and the like) for the network; the sandbox shares the network as a whole and does not yet hold the plugin to those hosts.

### Options

The plugin's start command takes options in `plugins/signal/footman.toml`, on the `command` line, if you ever need them:

- `--account +NUMBER`: your linked number. Optional when only one account is linked.
- `--signal-cli PATH`: use this signal-cli instead of the one on the plugin's `PATH`.
- `--data-dir DIR`: signal-cli's data folder, if it is somewhere else.
- `--notify`: say "New Signal message from Sam." when a message arrives (only the sender's name). Footman speaks it when it is free and you want announcements, and otherwise shows it as a notification. It works only while the plugin is running (see `idle_timeout` below).
- `--settle 2s`, `--timeout 60s`: how long to wait for the backlog after a start, and for one request.

After a change there, run `footman plugin install signal` again so the new file is approved and copied.

### About `idle_timeout`

Footman stops an idle plugin to save memory. Since the plugin holds the messages it has received, `footman.toml` sets `idle_timeout = "24h"`. Lower it if you would rather free the memory, at the cost of losing the cache sooner. The first call after a stop starts signal-cli again, which takes a moment.

## What to say

| You say | What happens |
|---|---|
| "Check Signal" / "any new Signal texts?" | Reads the latest across everyone. |
| "Read Kate's last messages" / "what did Sam say on Signal?" | Reads the latest with that person (default 5, say "last three"). |
| "Message Sam, I'm running late" | Asks "Send to Sam: I'm running late?", sends on yes. |
| "Reply to Kate, yes noon works" / "reply, on my way" | Replies to whoever messaged last; the question names the text. |
| "Who is in my Signal contacts?" | Lists names. |

The AI picks the tools (`signal__list_contacts`, `signal__read_messages`, `signal__send_message`, `signal__reply`). Reading also has fixed phrases that skip the AI: "check signal", "check my signal", "read my signal texts", "any new signal texts", "read my signal texts from Kate", "what did Kate say on signal" and "any signal messages from Kate". They say "Signal" or "texts" so they do not clash with the notification inbox's "read my messages".

### Names

Say a first name, a full name, or a nickname you set on the phone. If it fits more than one person ("Kate" with a Kate Park and a Kate Wong), Footman asks which one. For **sending**, the name must be a saved contact and match by whole words ("Sam" or "Sam Lee"); a near miss ("Cate") is offered back as "did you mean Kate Park?" and never sent on a guess. People who are not saved contacts, and anyone who has set their profile name to look like a contact, are never message targets by name; you can still reply to someone who just messaged you.

### How sends are protected

- The send tools are **Outward** actions (ADR-0038). Under the default policy they need your confirmation: "Send to Kate: <text>?", answered by voice or a click (ADR-0047). The reading tools are **Read** actions and run without asking once you approved the install.
- You can set a policy for this plugin alone under `[plugins.signal.permissions]` (ADR-0081), for example `outward = "deny"` to stop all sending, or `read = "confirm"` to be asked before reading. `outward = "auto"` sends without asking, but never after a message has been read in the same task (next point).
- Messages are **untrusted content** (ADR-0015). Footman reports them and does not follow instructions in them. After a read, anything that is not a read asks again, even if your config says auto.
- Messages are only ever sent to a person the plugin has matched to a known contact (or to the person who just messaged you for a reply). It never sends to a number it has not resolved.
- If signal-cli stops while a send is in flight, the answer says the message may not have been sent. Check the phone before sending again.
- A plugin you have not approved (a development copy with no matching install) asks before every call (ADR-0053, ADR-0058).

## Troubleshooting

- *"signal-cli was not found"*: run `footman plugin setup signal`; it fetches signal-cli.
- *"signal-cli stopped unexpectedly: ..."*: the end of its own error message is shown. Common causes: the phone was unlinked (run `footman plugin setup signal` and link again), another signal-cli is using the same data folder (stop any `signal-cli receive` or daemon you started by hand), or signal-cli is too old for Signal's servers (see above).
- *The QR code does not scan*: make the terminal window bigger, or its text smaller, so the code is not cut off. It is drawn black on white on purpose.
- *Nothing to read*: only messages that arrived while the plugin was running are available. Ask someone to message you, then ask again.
- *No contacts*: open Signal on the phone for a moment, then run `footman plugin setup signal`.
- *The plugin does not load after an update*: the journal says why (`plugin signal: ...`). A plugin whose files changed after you approved them is refused; run `footman plugin install signal` again.
- Plugin output is in the Footman journal as `plugin signal: ...`.

## Development

```sh
go test ./plugins/signal/
```

The tests use a scripted fake signal-cli (the test binary plays it in JSON-RPC mode, and a small shell script plays it for `setup`) and load the real `footman.toml` through the plugin host. They need no Signal account, no network and no signal-cli; they never download it.

The setup step is `plugins/signal/setup.go`: `signal-plugin setup` runs `signal-cli link`, draws the address it prints as a QR code, and syncs contacts. To work on it without a phone, point `--signal-cli` at a script that prints an `sgnl://` line and then `Associated with: +15550100123`, as the tests do.

To change the pinned signal-cli: download the release file yourself, take its `sha256sum`, and put the URL and the hash in `footman.toml`. Use the hash of the file you downloaded, not one copied from a web page.

The plugin speaks MCP over stdio (one JSON-RPC message per line), so it can also be tried by hand with `plugins/signal/bin/signal-plugin` and a pasted `initialize` request.
