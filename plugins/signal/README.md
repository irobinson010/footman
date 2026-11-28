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
- **The plugin writes nothing to disk.** It keeps the last 50 messages per person in memory, and they are gone when the plugin stops. signal-cli has its own data folder (`~/.local/share/signal-cli`) with the linked device's keys and its own message store; the plugin never reads it. Those files are protected only by your file permissions, so keep them private (`chmod -R go-rwx ~/.local/share/signal-cli`) and use disk encryption.
- **Only what happens while it runs is visible.** signal-cli delivers messages received while it is linked and running. The plugin cannot read your history from before the link, or from the phone. Messages that arrive while the plugin is stopped wait on Signal's servers and are delivered when it starts again (for a limited time), but anything it had already received and then lost on a stop is gone.
- **Every send is confirmed by you.** Footman reads back "Send to Kate: <text>?" and waits for a spoken "yes" or a click. After you have had a message read to you, other actions in the same task ask again, so a message cannot make Footman do things. See "How sends are protected" below.
- **Notifications never contain message text.** If you turn them on, they say who a message is from and nothing else.
- Group chats, attachments, reactions and read receipts are not handled in this version. Messages with attachments show as "an attachment".

## 1. Install signal-cli (no sudo)

Use the current release; signal-cli stops working when it is more than about three months old, so update it now and then. Releases: <https://github.com/AsamK/signal-cli/releases/latest>.

There are two builds:

- **Java build** (`signal-cli-VERSION.tar.gz`), any Linux, macOS, or Windows. It needs a Java runtime, **JRE 25 or newer**. Starting it takes a few seconds.
- **Native build** (`signal-cli-VERSION-Linux-native.tar.gz`), Linux x86-64 only, no Java needed, starts fast. It is marked experimental upstream.

Java build into your home folder:

```sh
VERSION=$(curl -Ls -o /dev/null -w %{url_effective} https://github.com/AsamK/signal-cli/releases/latest | sed -e 's/^.*\/v//')
mkdir -p ~/.local/opt ~/.local/bin
curl -L -o /tmp/signal-cli.tar.gz "https://github.com/AsamK/signal-cli/releases/download/v${VERSION}/signal-cli-${VERSION}.tar.gz"
tar xf /tmp/signal-cli.tar.gz -C ~/.local/opt
ln -sf ~/.local/opt/signal-cli-${VERSION}/bin/signal-cli ~/.local/bin/signal-cli
java -version      # must say 25 or newer; install a JRE in your home folder if not
signal-cli --version
```

The native build is the same, but its tarball holds a single `signal-cli` program:

```sh
mkdir -p ~/.local/opt/signal-cli-${VERSION}
curl -L -o /tmp/signal-cli.tar.gz "https://github.com/AsamK/signal-cli/releases/download/v${VERSION}/signal-cli-${VERSION}-Linux-native.tar.gz"
tar xf /tmp/signal-cli.tar.gz -C ~/.local/opt/signal-cli-${VERSION}
ln -sf ~/.local/opt/signal-cli-${VERSION}/signal-cli ~/.local/bin/signal-cli
```

Do not unpack it into `~/.local/share/signal-cli`: that is where signal-cli keeps your account.

## 2. Link it to your phone

```sh
signal-cli link -n Footman
```

Run it in a terminal. It prints a QR code there; if it prints only a `sgnl://linkdevice?...` address, leave it running, open a second terminal and make a QR code from the address (in single quotes, it contains `&`):

```sh
qrencode -t ansiutf8 'sgnl://linkdevice?uuid=...&pub_key=...'
```

Use a generator that runs on your machine: the address is a one-time secret that lets whoever scans it link to your account. On the phone: Signal, Settings, Linked devices, add a device, scan the code. `link` finishes when the phone approves, and the address expires after a short time (run `link` again if it does). Then:

```sh
signal-cli listAccounts            # shows your number, such as +15550100
signal-cli -a +15550100 sendSyncRequest
signal-cli -a +15550100 receive    # lets it pick up the contact list; stop with Ctrl-C after a few seconds
signal-cli -a +15550100 listContacts | head
```

Contacts the phone has synced show up in `listContacts`. The plugin matches spoken names against those names. If it is empty, open Signal on the phone and wait a moment, then repeat the two sync commands. Do not leave `receive` running: only one process should be using the account at a time (the plugin starts its own).

## 3. Build the plugin and turn it on

From the Footman source folder:

```sh
go build -o plugins/signal/bin/signal-plugin ./plugins/signal
```

Plugins load only from a development folder you name, and only the ones you list (ADR-0053). In your Footman config:

```toml
[plugin_host]
dev_dir     = "/path/to/footman/plugins"
dev_enabled = ["signal"]
```

Both keys take effect at the next start of the daemon (restart Footman).

Next, give the plugin its settings in `plugins/signal/footman.toml`, on the `command` line (until plugin settings can be set from the install flow):

```toml
command = ["./bin/signal-plugin", "--account", "+15550100", "--signal-cli", "/home/you/.local/bin/signal-cli", "--notify"]
```

- `--account +NUMBER`: your linked number. Optional when only one account is linked.
- `--signal-cli PATH`: the program. The default is `signal-cli` on the daemon's `PATH`, then `~/.local/bin/signal-cli`. Give a full path if you installed it elsewhere (Footman starts plugins with a minimal environment).
- `--data-dir DIR`: signal-cli's data folder, if you linked with a custom `--config`/`--data-dir`. The default is `~/.local/share/signal-cli`.
- `--notify`: say "New Signal message from Sam." when the core supports notifications from plugins (not yet; harmless until then).
- `--settle 2s`, `--timeout 60s`: how long to wait for the backlog after a start, and for one request.

Check the plugin is loaded (the journal shows `plugin signal:` lines), then try the phrases below.

If signal-cli is missing, or the phone is not linked, a call fails with a message that says what to fix, which the assistant tells you. The Java build needs a few seconds on the first request after a start.

### About `idle_timeout`

Footman stops an idle plugin to save memory. Since the plugin holds the messages it has received, `footman.toml` sets `idle_timeout = "24h"`. Lower it if you would rather free the memory (a Java signal-cli uses a few hundred MB), at the cost of losing the cache sooner. The first call after a stop starts signal-cli again, which takes a few seconds.

## What to say

| You say | What happens |
|---|---|
| "Any new Signal messages?" / "read my messages" | Reads the latest across everyone. |
| "Read Kate's last messages" / "what did Sam say?" | Reads the latest with that person (default 5, say "last three"). |
| "Message Sam, I'm running late" | Asks "Send to Sam: I'm running late?", sends on yes. |
| "Reply to Kate, yes noon works" / "reply, on my way" | Replies to whoever messaged last; the question names the text. |
| "Who is in my Signal contacts?" | Lists names. |

The AI picks the tools (`signal__list_contacts`, `signal__read_messages`, `signal__send_message`, `signal__reply`); there are no fixed phrases yet.

### Names

Say a first name, a full name, or a nickname you set on the phone. If it fits more than one person ("Kate" with a Kate Park and a Kate Wong), Footman asks which one. For **sending**, the name must be a saved contact and match by whole words ("Sam" or "Sam Lee"); a near miss ("Cate") is offered back as "did you mean Kate Park?" and never sent on a guess. People who are not saved contacts, and anyone who has set their profile name to look like a contact, are never message targets by name; you can still reply to someone who just messaged you.

### How sends are protected

- The send tools are **Outward** actions (ADR-0038). They always need your confirmation here: "Send to Kate: <text>?", answered by voice or a click (ADR-0047).
- Messages are **untrusted content** (ADR-0015). Footman reports them and does not follow instructions in them. After a read, anything that is not a read asks again, even if your config says auto.
- Messages are only ever sent to a person the plugin has matched to a known contact (or to the person who just messaged you for a reply). It never sends to a number it has not resolved.
- If signal-cli stops while a send is in flight, the answer says the message may not have been sent. Check the phone before sending again.
- At the moment (ADR-0053) the host treats every plugin tool as "ask first", and raises the two reading tools to the Act level; sends stay Outward.

## Troubleshooting

- *"signal-cli was not found"*: install it (step 1) or fix `--signal-cli`.
- *"signal-cli stopped unexpectedly: ..."*: the end of its own error message is shown. Common causes: the account was not linked (step 2), the phone unlinked the device (link again), Java is older than 25, another signal-cli is using the same data folder (stop `receive` or a daemon you started by hand), or signal-cli is too old for Signal's servers (update it).
- *Nothing to read*: only messages that arrived while the plugin was running are available. Send yourself a test from another phone or ask someone to message you, then ask again.
- *No contacts*: run the sync commands from step 2.
- Plugin output is in the Footman journal as `plugin signal: ...`.

## Development

```sh
go test ./plugins/signal/
```

The tests use a scripted fake signal-cli (the test binary plays it) and load the real `footman.toml` through the plugin host. They need no Signal account, no network and no signal-cli; they never download it.

The plugin speaks MCP over stdio (one JSON-RPC message per line), so it can also be tried by hand with `plugins/signal/bin/signal-plugin` and a pasted `initialize` request.
