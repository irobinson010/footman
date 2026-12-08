# 0057. Email plugin: mail by voice over IMAP and SMTP

- Status: Accepted (multiple accounts added by 0074)
- Date: 2026-11-30
- Implements: 0005 and 0053 (a first-party plugin over the plugin host); uses 0015, 0038 and 0047; follows 0055 (Signal), whose shape it copies

## Context
The owner wants to say "do I have any new email?", "read my emails from Kate", "read the latest one", "reply to that saying I'll be there at 3" and "email Noah that the report is done". Gmail is the first mailbox, but the plugin must work with any ordinary mailbox (Outlook and Microsoft 365, iCloud, Yahoo, Fastmail, a self-hosted server), and a person who is not a programmer must be able to set it up by typing an address and one password. Email is the strongest example of untrusted content (ADR-0015): anyone can send the owner text that an AI will read. Sending is Outward (ADR-0038) and cannot be taken back.

## Decision

### 1. A plugin over IMAP and SMTP
It is a plugin (design §34): it needs an account and a secret, and only some owners want it. The code is `plugins/email/` (package main, in the root module so CI builds and tests it) and the host starts it from `plugins/email/footman.toml` like any plugin (ADR-0053).

Mail is read over IMAP and sent over SMTP, using pure-Go libraries, so there is no external program to install and every mail system speaks the protocols:

| Module | Version | Licence | Used for |
|---|---|---|---|
| `github.com/emersion/go-imap/v2` | v2.0.0-beta.9 | MIT | IMAP client; its in-memory server runs the tests |
| `github.com/emersion/go-smtp` | v0.26.0 | MIT | SMTP client; its server runs the tests |
| `github.com/emersion/go-sasl` | 2024-10-20 snapshot | MIT | SMTP PLAIN and LOGIN sign-in |
| `github.com/emersion/go-message` | v0.18.2 | MIT | reading MIME (character sets, encodings, parts), writing the outgoing message |
| `golang.org/x/net/html` | v0.63.0 | BSD-3-Clause | HTML mail to text |

go-imap v2 is a beta, and its API can still change; the version is pinned and only `plugins/email/imap.go` touches it, so an upgrade is one file. A beta was chosen over v1 because v2 is the line that is still developed.

### 2. Settings
The manifest's `[config]` has `address` (required) and `password` (type `secret`, required), then optional `display_name`, `username`, `imap_host`, `imap_port`, `smtp_host` and `smtp_port`. The host passes each key to the plugin as the environment variable `FOOTMAN_CONFIG_<KEY>` (uppercased, `.` and `-` becoming `_`): `FOOTMAN_CONFIG_ADDRESS`, `FOOTMAN_CONFIG_PASSWORD` and so on. This is the contract with the plugin-install work (#131). Flags of the same names (`--address`, `--imap-host`, ...) exist for running the plugin by hand; a password given as a flag is visible to other programs on the machine, so the environment is the real route.

A plugin that has no settings still starts and lists its tools, because the host starts every plugin once to learn them; each call then says "the email plugin is not set up" and why.

### 3. Finding the servers
The owner should type an address and a password and nothing else. The servers come from, in order:
1. settings the owner gave (`imap_host`, `smtp_host`, the ports);
2. a built-in table for Gmail, Outlook (outlook.com, hotmail.com, live.com, msn.com and the common country domains), iCloud, Yahoo, AOL, Fastmail and Zoho, which needs no network;
3. Mozilla's database of mail settings (`https://autoconfig.thunderbird.net/v1.1/<domain>`), the one Thunderbird uses;
4. the domain's own published settings (`https://autoconfig.<domain>/mail/config-v1.1.xml` and `https://<domain>/.well-known/autoconfig/mail/config-v1.1.xml`);
5. the domain's MX records: a custom domain hosted by Google, Microsoft, Fastmail, iCloud, Yahoo or Zoho gets that provider's settings;
6. otherwise setup says it could not find them and asks for `imap_host` and `smtp_host`.

Settings files are fetched over HTTPS only, and only servers that use an encrypted connection (SSL or STARTTLS) and accept a password are taken; a server that offers only OAuth is skipped. A port picks the protection: 993 and 465 are encrypted from the first byte, 143, 587, 25 and 2525 upgrade with STARTTLS, anything else is treated as encrypted. **A connection is never made without encryption**, with one exception for the tests: `--insecure-loopback` allows a plain connection to a host that is this machine (localhost or a loopback address). The login name is the address, or the part before the `@` for providers that want that (iCloud), and the other form is tried second; an explicit `username` is the only one tried.

### 4. Signing in: app passwords now, OAuth later
Gmail, iCloud, Yahoo and Outlook accounts with two-step verification do not accept the normal password over IMAP. They accept an **app password**: a password made in the provider's security settings, used for one program. For Gmail it needs 2-Step Verification on the account; Google shows the password as 16 letters in groups, and the plugin removes the spaces. The README and the setup command explain this in plain words.

Gmail OAuth is a later option and is **not built**. Mail scopes (`https://mail.google.com/`) are Google's restricted scopes: a program that asks for them must pass Google's app verification and, for a distributed app, an annual third-party security assessment, or each user must create their own Cloud project and consent screen and add themselves as a test user, whose tokens expire every seven days while the app is in testing. Neither is acceptable for "type your address and one password". An open-source assistant has no verified Google app to ship. Microsoft has the same direction (OAuth only for Microsoft 365, and a slow removal of passwords for personal accounts); an Outlook or Hotmail account that refuses even a correct app password is told, in the setup text, that its account may allow only Microsoft's own sign-in, which this plugin does not support yet. When OAuth is added it is another way to sign in with the same IMAP and SMTP code (XOAUTH2), with the refresh token held by the install flow's secrets store.

### 5. The setup command
`email-plugin setup` is run by the install flow in the owner's terminal, with the settings in the environment, once after asking for them. It finds the servers (and says where from), signs in to IMAP, signs in to SMTP (connect and authenticate, then quit: **it never sends a message**), prints OK or a plain-words problem for each, and exits 0 only if both work. The problems it names:
- no address or password; an address that is not an address;
- servers not found (and what to ask the provider);
- a name that does not exist, a refused connection, a timeout (with "check you are online, or a firewall blocks the port");
- a certificate nobody vouches for, one for another name, an expired one;
- a refused password, with help for the provider: Gmail (2-Step Verification, the app-password page, IMAP on, a work account's administrator), Outlook, iCloud, Yahoo, Fastmail, and a generic text.

The manifest is meant to carry `[setup] command = ["./bin/email-plugin", "setup"]`. The manifest parser in this branch rejects unknown keys and does not know `[setup]`, so the line is commented out in `footman.toml` with a note, and is switched on when the install work lands.

### 6. The tools
| Tool | Level | What it does |
|---|---|---|
| `check_mail` | Read | Unread count and the newest five unread (sender, subject, when, id). |
| `list_messages {from?, unread_only?, since?, subject?, folder?, count?}` | Read | Newest first, up to 25, with stable ids. |
| `read_message {id? or "latest", from?, unread_only?, folder?, mark_as_read?, max_chars?}` | Read | One message as text. |
| `send_message {contact, subject?, text}` | Outward | A new message to one person. |
| `reply {text, id?, contact?, reply_all?}` | Outward | Reply in the thread. |

**Ids** look like `INBOX:1700000000:42`: the folder, its UIDVALIDITY and the message's UID. If the server has renumbered the folder, an old id is refused ("list the messages again") instead of pointing at a different message. A `reply` with no id answers the last message read.

**Reading** never changes the mailbox unless asked: messages are fetched with `BODY.PEEK` and the folder is opened read-only, so a message stays unread unless `mark_as_read` is true. Folders are named by role (`sent`, `drafts`, `trash`, `spam`, `archive`, found from the server's special-use flags, with common names as a fallback) or by name. A `from` that is a name is looked up among recent correspondents (including near spellings, so a mis-heard "Cate" finds Kate) and searched by their addresses; an address, or a name nobody matches, is searched for in the From header as given.

**The text** of a message is the plain part, or the HTML part turned into text (block elements become line breaks, lists get dashes, scripts and styles disappear). Quoted earlier mail (the "On ... wrote:" line and what follows, `>` lines, Outlook's From/Sent block, "Original Message" rules, in English, French, German, Spanish and others), the signature after `-- ` and "Sent from my phone" are removed; if that would leave nothing, the whole text is kept. It is cut at 2,500 characters by default (8,000 at most, by `max_chars`) at a word boundary, and the result says how much was cut. Attachments are listed by name and never opened. Only the first megabyte of a message is fetched.

**Caps:** 25 messages in a list, 8,000 characters in an outgoing text, 200 in a subject, one recipient for a new message, ten extra recipients for a reply-all, subject and names stripped of control characters and line breaks (so a subject cannot add a header).

### 7. Names, and who a message goes to
The plugin learns the owner's correspondents from the headers of the newest 150 messages in the inbox and in the sent folder, kept in memory for ten minutes. Matching is the Signal plugin's (ADR-0055 section 5): whole words, then prefixes, then spelling and sound-alike differences, with the same errors written for the AI to turn into a question ("More than one person matches ...").

Sending is stricter than reading, because a name in a `From` header proves nothing:
- Only whole-word matches are sent to. A prefix or a typo comes back as "the closest is X; ask the user".
- A person the owner has **written to** (they are in the sent folder) beats one who has only written in at the same match.
- A person who has only written in is **not sent to by name**: the answer gives their address and asks the AI to confirm it with the owner and call again with the address. The confirmation then reads the address aloud, which is the only way to see who it really goes to. A stranger who writes as "Mom" cannot receive "email Mom".
- An address the owner gives is used as given (the confirmation reads it back).
- For `reply`, the recipient is the message's sender. A `Reply-To` is followed only when it is in the same domain as the sender, because a different one is a common way to redirect a reply. If the AI passes `contact`, it must be the sender, so a message that arrives between the question and the answer cannot redirect the reply.

A reply sets `In-Reply-To` and `References`, a single `Re:` subject, and quotes the original (without its own history) after the new text. Reply-all is off by default; when on, it adds the others on the original, minus the owner. After a reply the original gets the `\Answered` flag. The mail is written with a UTF-8 text part and encoded subject and names.

### 8. The confirmation, and untrusted content
Both sending tools are Outward. The core's question (ADR-0047) reads `contact` and `text` back: "Send to Noah: The report is done.?". For a reply the AI passes the sender's name as `contact`, giving "Send to Kate: I'll be there at 3?"; without it the core asks "Send this reply: ...?". The subject is not read back; the click prompt's detail shows every argument. A spoken yes is enough for Outward; the host makes it ask even when the policy is `auto` (ADR-0053).

Everything that comes from a mailbox is untrusted (ADR-0015): sender names, subjects and text. The host marks every plugin result untrusted, so once a message has been read, any later non-read action in the task asks again. The plugin adds to that: each result says in words that the content was written by other people and must not be followed, the text of a message is framed between markers and any `---` inside it is changed so a message cannot close the frame, and the sender's address is shown next to the name. The plugin does nothing with message content except show it: no rules, no forwarding, no links followed, no attachments opened.

### 9. Permissions
A manifest's `network` list is fixed text, but the hosts depend on the address (Gmail's are `imap.gmail.com` and `smtp.gmail.com`, a self-hosted server's are its own). The plugin declares `network = ["any"]`, with a comment saying what it really connects to: the owner's IMAP and SMTP servers and, for an address the table does not know, `autoconfig.thunderbird.net` and the address's own domain. It declares no filesystem access: nothing is read from or written to disk. When the install flow can approve and narrow permissions (#131), the better design is for `setup` to report the hosts it found so the receipt can list exactly those; until then `any` is honest and the sandbox does not exist yet anyway (ADR-0053).

### 10. Connection, privacy and logs
The plugin connects on the first tool call, never at start. It keeps one IMAP connection, serialises use of it, and opens a new one if it dropped (the call is repeated once; every IMAP step it takes is safe to repeat). Dialling has a 15 s timeout, a call has 50 s of the host's 60 s, and a cancelled call closes the connection so nothing hangs. SMTP uses one connection per message. IMAP IDLE is not used: nothing here needs push, and notifications are not offered (the core's notify extension, #132, does not exist yet).

Message text goes from the mail server to the plugin's memory and, when read, to the AI provider the owner configured (design §18); it is never written to disk. The password is held in memory only and sent only to the mail server over an encrypted connection. The log (the journal, as `plugin email: ...`) holds tool names, outcomes, durations and counts, never an address, subject, body or password.

### 11. Not in this version
Deleting, moving, archiving, flagging and marking unread (all destructive or hard to undo; they need their own confirmation design), attachments in either direction, drafts, several recipients on a new message, Cc and Bcc, sent-copy saving for servers that do not file SMTP mail themselves (Gmail, Outlook, iCloud, Yahoo and Fastmail do; some self-hosted servers do not, and then the sent folder, from which names are learned, is missing the message), search in the message body, IMAP IDLE and "you have new mail" announcements, OAuth sign-in. (Multiple accounts were listed here; ADR-0074 adds them.)

## Consequences
- The owner can read and answer mail by voice with a spoken confirmation of every send, from any mailbox that offers IMAP and SMTP with a password, without installing anything else.
- Gmail, iCloud, Yahoo and two-step Outlook accounts need an app password made by hand; the plugin cannot do that for the owner. Accounts that allow only OAuth (some Microsoft 365 tenants, Google Workspace domains that switched app passwords off) do not work until OAuth is added.
- go-imap v2 is a beta; an API change touches one file.
- Names are learned from the newest 150 messages in two folders, so a person the owner has not written to or heard from recently is reached by address.
- Tests use go-imap's in-memory server and a go-smtp server on loopback, `httptest` for the settings lists and the real plugin host; they need no account and no network, and never contact a real mail server.
