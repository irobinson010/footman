# 0074. Email: several accounts, as numbered slots

- Status: Accepted
- Date: 2026-12-08
- Extends: 0057 (the email plugin, whose section 11 lists "multiple accounts" as not built); uses 0056 (plugin settings and secrets) and 0047 (the spoken confirmation)

## Context
The owner has more than one mailbox, for example a personal Gmail, a work account and an iCloud or Fastmail address, and wants to say "check my work email" and "read my personal emails from Kate". Each needs its own password, kept in the keychain like the first. An install with one address and one password must go on working with no change.

The settings schema (`[config]` in `footman.toml`) is a flat map of typed keys. It has no list, and the install flow and the settings page ask only for `required` keys, so an optional key is never asked for. A general "list of accounts" type would touch the manifest, the config file, the keychain naming (one secret per entry), the environment contract (`FOOTMAN_CONFIG_<KEY>`, ADR-0056), the terminal installer and the settings page form. The owner needs three or four mailboxes, not a database.

## Decision

### 1. Numbered slots, not a list type
The first account stays `address`, `password` and the optional keys of ADR-0057 section 2. Up to three more are numbered slots, `account2_*` to `account4_*`, so four accounts at most. Each slot has `name`, `address` and `password` (a secret in the keychain, `plugin.email.account2_password`, passed as `FOOTMAN_CONFIG_ACCOUNT2_PASSWORD`), and the same optional settings as the first account: `display_name`, `username`, `imap_host`, `imap_port`, `smtp_host`, `smtp_port`. The first account's short name is `account1_name` (optional, "main" when left out).

A slot with no setting at all does not exist. A slot with a problem (a name but no address, a name already used) is an account that reports its problem when it is used; the other accounts keep working, and an old install is unaffected because it has no slot.

Why slots and not a list: the manifest, the environment and the keychain names stay flat and the plugin reads plain variables; nothing else in the install flow has to learn a new shape. The limit of four is a documented choice, not a design wall: more slots are more lines in the manifest.

### 2. A small, general extension of the install flow
Slots are optional, so the install flow had to learn to ask for optional keys. Two keys on a `[config.<key>]` entry, both general and unused by other plugins:

- `offer = true`: the install flow and the settings page ask for the key although it is not required. An empty answer leaves it unset. A scripted install whose input ends before an offered question skips it, so an existing `footman plugin install email` with only an address and a password on its input still works.
- `needs = "<other key>"`: asked only once that key has a value, and then the answer is required. The key it needs must be an optional, non-secret key of the same plugin, one level deep. This is what makes a second account cost one question ("Add a second email account? Give it a short name such as work") for an owner who does not want one, and two more (address, password) for one who does.

`Manifest.AskedKeys` gives the order everywhere (required first, then offered keys, each followed by the keys that need it), so the terminal installer, the "it will ask you for" text and the settings page form agree, and the page's form builder leaves out the same keys the installer skips. Keys that are neither required, offered nor needed (display name, login name, servers, ports of a slot) are not asked; they are set in the plugin's section of the config file, as the first account's already are.

### 3. Names and choosing an account
Every tool takes an optional `account`. Names are short words the owner chose ("work", "personal", "iCloud"); a name is matched like a correspondent (ADR-0057 section 7): whole words first, then prefixes, then spelling and sound-alike differences, ignoring "email", "mail", "account" and "inbox" around it. The first account also answers to "main", whatever it is called.

- **Reading** (check, list, read) accepts a near match when only one account fits. With no `account`, `check_mail` and `list_messages` look at every account and `read_message "latest"` takes the newest message of any account.
- **Sending** needs the name as it was set; a near miss comes back as "the closest is X; ask the user".
- A name that fits nothing, or fits two accounts, is an error written for the AI to turn into a question, naming the accounts. Nothing is guessed. A sending tool never defaults a doubtful name.
- The address of an account is also accepted as its name.

### 4. Message ids carry the account
With one account ids are exactly as before (`INBOX:1700000000:42`). With several, every id the tools show starts with the account and `~` (`work~INBOX:1700000000:42`), so an id says which mailbox it is in. An id with no prefix means the main account (or the account named). An id given with a different `account` is refused. `read_message` shows `Account: work`, and a reply uses the account of the id (or of the last message read).

### 5. Sending, and the confirmation
- **A reply always goes out from the account the message arrived in.** If the call names another account it is refused ("arrived in the work account ... Nothing was sent").
- **A new message goes from the main account unless the owner names another.**
- **With more than one account the spoken confirmation names the sender.** The core's question (`permissions.Question`, ADR-0047) now reads an `account` argument: "Send from work to Kate: ...?", and "Send this reply from work: ...?". The question is built before the plugin runs, so the plugin makes the argument compulsory instead of hoping: with more than one account, `send_message` and `reply` called without `account` are refused, with the value to use named in the answer ("call again with account set to "personal""), and tool descriptions list the account names. With one account `account` is never needed and the question reads as before.
- **The correspondent list is per account** (the sent folder and inbox of that account only, rebuilt every ten minutes). A recipient that the chosen account does not know, but another account has written to, is not sent to: the answer names the other account and tells the AI to ask whether to send from there, or for the address. Because the same first name can be a different person in two mailboxes, a name is never resolved against another account's list.

### 6. The setup command
`email-plugin setup` tests every account for reading and for sending, in turn, and sends nothing. With one account its output is as it was. With several, each account has its own heading and steps, and a summary lists each by name as "ready for reading and sending" or "NOT ready", with the plain-words explanation from the account's own section above it. One failing account does not stop or hide the others; the exit code is non-zero if any failed.

### 7. Unchanged
Every rule of ADR-0057 holds for each account: every send is confirmed, emails are untrusted content, a `Reply-To` outside the sender's domain is ignored, nothing is stored on disk, no password is logged, and connections are encrypted. There is one IMAP connection per account, opened on the first call that uses it (a question about the work account never opens the personal one), and closed when the plugin's idle timeout ends the process (ADR-0053). SMTP is one connection per message, as before.

## Consequences
- An owner with one address and one password sees no difference, except one more optional question when running `footman plugin install email` again, which Enter (or the end of piped input) skips.
- Extra accounts are set up through the same flow and the same settings page, with the passwords in the keychain. Adding a fifth needs a manifest edit.
- `offer` and `needs` are available to any plugin. They add two optional keys to the manifest schema, so a manifest that uses them needs a Footman that knows them (the plugin's `footman` range).
- The plugin refuses an unspecified sender when there are several accounts, which costs one extra round trip if the AI forgets the argument, in exchange for a confirmation that never leaves the sender unsaid.
- An account cannot be removed from the page by leaving its name blank (a blank answer keeps what is stored). To remove one, delete its keys from the plugin's section of the config file.
- Not done: a list type in the manifest, Gmail OAuth, "new mail" announcements per account, shared correspondents across accounts.
