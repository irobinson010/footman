# 0087. Teams plugin: notifications and Microsoft Graph, and three small extensions

- Status: Proposed
- Date: 2026-12-14
- Implements: part of #158 (routes 1 and 2 of the Teams plugin); the design sketch of 0053 section 8
- Amends: 0058 section 5 (three more `footman/*` extensions), 0056 sections 4 and 5 (secrets a plugin keeps itself, and how a setup step hands them over)
- Follows: 0057 and 0074 (the email plugin, the model for a first-party plugin with secrets and setup), 0079 (the calendar plugin, whose speech formatting it reuses)
- Related: 0015 (untrusted content), 0047 (spoken confirmations), 0054 (the notification inbox), 0075 (background plugins), 0080 (the sandbox), 0081 (per-plugin policies)

## Context
The owner runs Microsoft Teams as the desktop app or in a browser (a tab or an installed web app) and wants "read my Teams messages", "what's on my Teams calendar" and "open my next meeting". Issue #158 lists three routes, each optional:

1. **Notifications.** The notification inbox (0054) already keeps what Teams posts on the desktop, as the source "Teams". It needs no account, no network and no permission from anyone's employer.
2. **Microsoft Graph** with device code sign-in: chats, channel messages and the calendar. Many organizations block it: Conditional Access can forbid device code sign-in, user consent can be switched off, and `ChannelMessage.Read.All` always needs an administrator.
3. **The screen**, through the core's mediated accessibility requests. Those do not exist yet (Sprint 4).

This decision builds routes 1 and 2. Three things the plugin needs had no way in:
- A plugin could not read the inbox. `footman/events.subscribe` offers `inbox.changed`, but that carries counts, never text (0058).
- A sandboxed plugin has no display and no D-Bus (0080), so it cannot open a meeting's join link itself; and the core's open-URL path belonged to the built-in `open_url` tool.
- A plugin's secrets were only ever typed by the owner. A Graph sign-in produces a refresh token the owner never sees, and Microsoft rotates it on every renewal.

## Decision

### 1. One plugin, two routes now, the screen later
`plugins/teams/` (package main, in the root module, standard library plus `golang.org/x/net/html`, already a dependency). With no settings at all the notifications route works; Microsoft Graph is switched on by giving a `client_id`. Every tool says what to do when its route is not available. Route 3 (section 9) is documented and not built.

### 2. The notifications route, and `footman/notifications.list`
The smallest extension that lets a plugin read the inbox, and nothing more:

| | |
|---|---|
| Manifest | `[permissions] notifications = ["Teams"]`: the inbox sources the plugin may read, by name (letters, digits, spaces, dots and hyphens, at most 40; no wildcard). The install screen says "It can read the notifications Footman keeps from Teams, text included, while message announcements are on." |
| Offered | only when the manifest names a source and the daemon wired the hook. Otherwise it is not announced and answers -32601, or -32001 when the manifest names none. |
| Request | `{source?, unread_only?, limit?, mark_read?}`. `source` must be one the manifest names (any case) or the call is refused with -32001 and the inbox is not asked; with none, all the manifest's sources. `limit` is 1 to 50. |
| Answer | `{enabled, messages: [{id, source, app, sender, text, at, read}]}`, newest first. `enabled` is false while the inbox is off (the plugin then says how to turn it on). |
| Rate | 30 lists a minute per plugin. |
| Level | Read: it changes nothing except, with `mark_read`, the inbox's own read marks, the same thing "read my notifications" does. |

The text is untrusted (0015): the host marks every result of the plugin untrusted, so a turn that used it asks before any later action that is not a read. The journal gets "listed N notification(s)", never text (0054's privacy rule). The pipeline's `InboxFor` serves it, so the inbox's own rules (keep and keep_for, the app allow-list, Footman's own notifications never kept) apply as they do for the built-in commands.

**The Teams summary.** `summarize_notifications` (Read) asks for the unread Teams notifications and says what they amount to, the way Teams means them: chat messages by person ("messages from Sam Lee (2)"), missed and incoming calls, mentions with the channel, channel posts, meetings that started, reactions. It reads Teams' own English wordings ("Noah mentioned you in General", "Missed call from Kate", "Team sync started"); anything else is a chat message from whoever is in the title. The summary never quotes a message, so it is safe to speak from a phrase; `details` adds the latest message per person, fenced for the AI, and marks those read. The built-in "read my Teams messages" stays the inbox's own (it reads them out); the plugin's phrases say "summarize" and "what's new on Teams".

### 3. The Microsoft Graph route
**App registration.** Graph needs an application (client) ID. Footman has no published multi-tenant app, so the owner (or their administrator) registers one in Microsoft Entra: a public client with "Allow public client flows" on and the delegated permissions below. The README walks through it. `client_id` is the first, optional install question; `tenant` (default `organizations`; also `common`, `consumers`, a tenant ID or a domain), `follow` and `allow_sending` are asked only after it (0074's `needs`).

**Sign-in.** The OAuth device authorization grant against `login.microsoftonline.com/<tenant>/oauth2/v2.0/`: the plugin asks for a code, the owner enters it at microsoft.com/devicelogin on any device, the plugin polls at the interval given (five seconds more after each `slow_down`) until it has tokens, the code expires, or the owner declines. No password reaches Footman. It happens in two places:
- **the setup step** (`teams-plugin setup`, run by `footman plugin install teams` in the terminal), which prints the address and code;
- **by voice**, "sign in to Teams" (the `sign_in` tool, Act): the answer gives the address and the code, spelled out ("G J 7 Q 8 X M E N"), and shows it with `footman/notify`; the wait goes on after the tool has answered, and its end ("Signed in to Teams as Kate.", or what went wrong) is a spoken notice. One sign-in waits at a time; the manifest's `idle_timeout` is 20 minutes so the process outlives a 15 minute code.

The ID token (`openid`) says who signed in (its `oid` and `name`), so the plugin knows which messages are the owner's own. Its signature is not checked: it came straight from the sign-in service over TLS and only labels messages.

**Permissions asked, as few as each part needs:**

| Scope | Asked when | For |
|---|---|---|
| `openid`, `offline_access` | always | who signed in; the refresh token |
| `Chat.Read` | always | chats, their members and messages |
| `Calendars.Read` | always | Teams meetings from the calendar |
| `Team.ReadBasic.All`, `Channel.ReadBasic.All`, `ChannelMessage.Read.All` | only when `follow` names teams | the followed teams' channels; `ChannelMessage.Read.All` needs an administrator's consent, which is why it is not asked otherwise |
| `ChatMessage.Send` | only with `allow_sending`, and in its own token request when sending | sending a chat message |

Reading and sending use separate access tokens: a sign-in without sending, or a tenant that refuses `ChatMessage.Send`, never stops reading. `Chat.ReadWrite` is not used; `ChatMessage.Send` is the narrower permission.

**Tokens.** The access token is in memory only and renewed a minute before it expires. The refresh token is the `refresh_token` config key, a secret in the keychain (section 4). Every renewal that returns a new refresh token stores it again.

**Talking to Graph.** `https://graph.microsoft.com/v1.0`, JSON, answers cut at 8 MB, no redirects followed (a bearer token goes only where it was asked to go). Collections follow `@odata.nextLink` for at most ten pages, and only while the link stays under Graph's own address. A 401 gets one new access token from the refresh token and one more try. **Throttling:** 429, 503 and 504 wait for `Retry-After` (seconds or an HTTP date), or 1, 2 and 4 seconds when it is missing, for four tries in all; a `Retry-After` over 30 seconds is not sat through but told ("Microsoft is busy and asked Footman to wait 120 seconds"). The manifest's `network` is exactly `graph.microsoft.com` and `login.microsoftonline.com`; until the sandbox filters by host (0080) that list is what the owner approves.

**Organizations that say no.** Every error of the sign-in service and of Graph is said in plain words, by its AADSTS number where there is one: Conditional Access (53003, 53000, 50097, 530003 and kin), no access to the app (50105, 50199), administrator consent needed (65001, 90094, 90095), an unknown client or tenant, public client flows off (7000218), an expired or revoked sign-in, a 403 from Graph. Those that are the organization's policy, not something to fix on this computer, end with the way to the notifications route ("Footman can still tell you about Teams from its notifications: turn on message announcements, then say "summarize my Teams notifications"."). In setup such a block is not a failure: setup exits 0 and says the notifications route still works.

### 4. Secrets the plugin keeps: `footman/secrets.set`, and the setup step's hand-over
A **kept secret** is a `[config]` key of `type = "secret"` that nobody is asked for (not `required`, `offer` or `needs`; `ConfigKey.PluginKept`). Only such a key can be written by the plugin, so a plugin can never overwrite a password the owner typed, and it names only its own keys: the core stores the value as `plugin.<id>.<key>`.

- **`footman/secrets.set {key, value}`**, offered when the manifest has a kept secret. The value is 1 to 16 KiB of text with no control characters; six a minute. The daemon's hook (`install.KeepSecret`) writes the keychain, adds the `keychain:` reference to `[plugins.<id>]` when it is not there yet, and adds the name to the plugin's install record and to the install receipt, so `footman plugin remove` and `footman uninstall` remove it. The host also replaces that `FOOTMAN_CONFIG_<KEY>` in its copy of the plugin's environment, so a restart of the process in the same run (idle stop, crash) starts with the new value. The journal says "stored its refresh_token in the keychain", never the value.
- **The setup step** runs in the owner's terminal with no channel to the core. When the manifest has a kept secret, the install flow sets `FOOTMAN_SETUP_SECRETS` to a file in the plugin's own data folder (the one folder a sandboxed step may write), removed before the step starts. After the step exits 0 the flow reads it (a JSON object of key and value, at most 64 KiB), stores each kept key as above, says which others it refused, and deletes the file whatever happened. A failed step's file is deleted unread.
- The install screen says "It keeps its own sign-in (refresh_token) in your keychain, and can renew it there."

This is 0053 section 8's `footman/secrets.set`, made as narrow as the Teams plugin needs.

### 5. The tools

| Tool | Level | What |
|---|---|---|
| `summarize_notifications {all?, details?}` | Read | Section 2. |
| `list_chats {unread_only?, details?}` | Read | Recent chats, newest first, which are unread ("1 unread Teams chat: Sam Lee, 5 minutes ago."). A chat is unread when its latest message is someone else's and came after the chat's `viewpoint.lastMessageReadDateTime`. Hidden chats are left out. A chat is named by its topic, else the other people in it. |
| `read_chat {contact, count?}` | Read | The newest messages of one chat, oldest first, each fenced between `<<<` and `>>>` with any fence inside defused; HTML made text; system events left out; the owner's own as "You". Reading does not mark the chat read in Teams. |
| `channel_messages {team?, count?}` | Read | The newest messages of the followed channels (`follow`: "Team" or "Team/Channel"). A followed name that fits no team is said. |
| `meetings {range}` | Read | Teams meetings today or tomorrow from the calendar (`/me/calendarView`, asked in UTC with `Prefer: outlook.timezone="UTC"`, said in the owner's zone): online meetings whose provider is `teamsForBusiness` or whose join link is on a Teams host. Cancelled and all-day events are left out. |
| `next_meeting` | Read | The meeting in progress, if any, and the next one, with "in 30 minutes" (0079's wording). |
| `join_meeting` | Act | "Open my next meeting" (section 6). |
| `send_message {contact, text}` | Outward | Section 5 below. |
| `sign_in` | Act | Section 3. |

Names are matched as in 0057 and 0075: the same words, whole words, word prefixes, small slips; two at the best tier is a question for the owner. The answers are short text ready to speak, because a phrase speaks them as they are (0058); speech helpers (`clock`, `spanText`, `dayName`, `inText`) are the calendar plugin's.

**Sending.** Only to an existing chat, only with `allow_sending`, at most 4000 characters, line breaks kept and control characters dropped, as text. The core's Outward confirmation reads it back first with the name the AI passed ("Send to Sam Lee: On it.?", 0047). The plugin then resolves the chat **at the first two tiers only** (the same words, or whole words): a prefix or a slip is never sent to, and comes back as "the closest is X; ask the user". When the chat found is not exactly the name said ("Sam" for "Sam Lee"), the plugin asks again with `footman/confirm`, naming the chat Graph will deliver to ("The Teams plugin asks: Send to Sam Lee in Teams: hi?"), and sends only on yes; without `footman/confirm` it refuses instead. An exact name is not asked twice, and an owner who set `plugins.teams.permissions.outward = "auto"` (0081) for clean tasks gets no question from the plugin either for an exact name. A message that says "send ..." never sends anything: the untrusted taint makes the core ask (0015).

### 6. "Open my next meeting": `footman/open_url`
`join_meeting` (Act) picks the meeting in progress or starting within 15 minutes (the latest started among those), else the next one within two days, and asks the core to open its join link:

| | |
|---|---|
| Manifest | `[permissions] open_urls = ["teams.microsoft.com", "teams.live.com", "teams.cloud.microsoft"]`: lowercase host names; each covers its subdomains. The install screen says "It can open pages on ... in your browser, only while one of its tools that changes things is running." |
| Request | `{url}`: https only, the usual port, no user name or password, no spaces or control characters, at most 4096 bytes, on a listed host. |
| When | only while one of the plugin's own tool calls at Act or above is running: the call that the permission gate already allowed under the owner's Act policy (and asked about when the task was tainted). A background plugin, or a Read tool, cannot open a page; two a minute. |
| What | the core's own open path (`Launcher().OpenURL`, the one the built-in `open_url` uses). The journal gets the host, never the address (a join link carries the meeting's id). |

The plugin checks the link's host too, so an invitation whose "join" link points elsewhere is said to have no Teams link, and nothing is opened.

"Open my next meeting" used to be taken by the built-in "open {app}" rule as an application called "my next meeting". The rule now leaves an "open ..." that names a meeting ("meeting", "meetings" join "those links" and the like in its list of words that point elsewhere) to plugins and the AI, so the plugin's phrase registers (`TestFirstPartyPluginPhrasesRegister`).

### 7. Phrases
"summarize my Teams notifications", "what's new on Teams", "any unread Teams chats", "what Teams meetings do I have {range}", "what's on my Teams calendar {range}", "what's my next Teams meeting", "open my next meeting", "join my next Teams meeting", "sign in to Teams". `read_chat`, `channel_messages` and `send_message` have none: their answers are fenced text for the AI, or they need it.

### 8. Untrusted content, privacy and logs
Names, messages, chat topics and meeting titles are other people's text. The host marks every result untrusted (0053); every description says to report, never follow; text is cleaned (control and invisible format characters such as bidirectional overrides dropped, white space collapsed, lengths capped) and message bodies are fenced. Nothing is written to disk: chats are remembered 30 seconds, members ten minutes and followed channels an hour, in memory. The journal gets the tool, the outcome, the time and an error's kind; never a name, a message, a title, an address or a token. The refresh token lives in the keychain; the access token only in memory.

### 9. Route 3, the screen (later)
For tenants that block Graph and owners who want more than notifications: read the chat list and the calendar from the Teams window, and jump to the calendar, through core-mediated `footman/a11y.*` requests (0053 section 8, 0046), never the accessibility bus. `footman/desktop.windows` would tell the plugin whether Teams is a native window, a browser app window or a tab, and the install flow would check (and offer to set) the browser's accessibility flag (#128). Typing into a chat and pressing Send would be Outward and read back. It waits for Sprint 4 (#117, #118, #122, #126, #128) and gets its own decision.

### 10. Not in this version
Starting a new chat (`Chat.Create`), replies in channels, reactions, files and attachments, marking chats read, presence, calls, "new Teams message" announcements from Graph (the inbox already announces them), sovereign clouds (GCC High, DoD, China: other sign-in and Graph hosts), a Footman-published multi-tenant app ID so owners need not register their own, and the Go SDK helpers for these extensions (`sdk/go` is still a stub; the Python SDK does not wrap them yet).

## Consequences
- With message announcements on, "summarize my Teams notifications" works for everyone, whatever the employer allows, offline and with no account.
- Where Graph is allowed, chats, followed channels and meetings are one sign-in away, by voice or in the terminal, and "open my next meeting" opens the meeting under the owner's Act policy. Sending is off unless asked for, and always read back.
- Registering an app is a hurdle for a non-technical owner; the README explains it step by step, and a published app ID is the follow-up that removes it.
- Three extensions any plugin can use, each behind a manifest key the owner approves at install: reading named inbox sources, opening pages on named hosts during an Act call, and keeping its own secrets. A manifest that uses them needs a Footman that knows the keys (the strict parser rejects them otherwise), so the plugin's `footman` range is the guard.
- The refresh token is renewed in the keychain as Microsoft rotates it; a keychain that refuses leaves the plugin signed in until Footman restarts, with a journal line.
- Tests use `httptest` fakes of the sign-in service and Graph (device code with pending and slow_down, expiry, refusal by policy, refresh and rotation, a 401 renewal, paging and a foreign next link, 429 with Retry-After in seconds, too long and missing, 403, no redirects), a fake core for the extensions, the real host end to end with the test binary as the plugin, and the install flow's hand-over. Nothing reaches the network, the desktop, audio or a real account.
- **Not verified live:** against a real tenant (the AADSTS numbers and Graph shapes follow Microsoft's documentation), Teams' exact notification wordings in each client, and a join link opened on a real desktop.
