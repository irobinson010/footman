# Teams plugin

Hear what is happening in Microsoft Teams, whether you use the Teams app or Teams in a browser:

- "Summarize my Teams notifications" → "3 new Teams notifications. Messages from Sam Lee (2) and Noah mentioned you in General."
- "Any unread Teams chats?" → "1 unread Teams chat: Sam Lee, 5 minutes ago."
- "Read my Teams chat with Sam" (the AI reads it to you)
- "What Teams meetings do I have tomorrow?" → "Teams meetings tomorrow: Planning 11 am to noon."
- "What's my next Teams meeting?" → "Next Teams meeting: Team sync, 9:30 to 10 am today, in 30 minutes."
- "Open my next meeting" opens it in your browser or the Teams app.
- "Tell Sam on Teams I'm on it" (only if you allow sending; it is read back to you first)

It is a first-party Footman plugin (ADR-0087). It has two ways to know about Teams, and you can use either or both.

## Way 1: notifications (no sign-in)

Teams shows a notification on your desktop when a message comes in. Footman's notification inbox keeps those (ADR-0054), and this plugin sums them up the way Teams means them: messages by person, mentions, channel posts, meetings that started, missed calls.

- It needs no Microsoft account, no internet and no permission from your employer.
- Turn on message announcements first: say "turn on message announcements", or set `notifications.enabled = true`.
- It only knows what Teams showed on your desktop. If Teams does not show notifications (they are off in Teams, or the browser blocks them), there is nothing to sum up.
- "Read my Teams messages" still reads them out word for word; that is Footman's own command.

## Way 2: Microsoft Graph (sign in once)

Your chats, the channels of teams you follow, and your Teams meetings, straight from Microsoft. Many organizations do not allow this; if yours does not, the plugin tells you and Way 1 still works.

You need an **app registration**: Microsoft lets a program read Teams only under an app your organization knows. Footman does not have a published one yet, so you (or your IT administrator) make one, once:

1. Open the Microsoft Entra admin center (<https://entra.microsoft.com>), **Applications**, **App registrations**, **New registration**. Name it Footman. For a work or school account choose "Accounts in this organizational directory only". No redirect address is needed.
2. On the app's **Overview**, copy the **Application (client) ID**. If you chose "this organizational directory only", also copy the **Directory (tenant) ID**.
3. **Authentication**: turn on **Allow public client flows** and save. (Footman signs in with a code you type at microsoft.com/devicelogin; this is what allows it.)
4. **API permissions**, **Add a permission**, **Microsoft Graph**, **Delegated permissions**: `Chat.Read` and `Calendars.Read` (`openid` and `offline_access` are there already or are added the same way). Add `ChatMessage.Send` only if you want to send messages. Add `Team.ReadBasic.All`, `Channel.ReadBasic.All` and `ChannelMessage.Read.All` only if you want channel messages; these need an administrator to **Grant admin consent**.

Then:

```sh
footman plugin install teams
```

Footman asks:

1. **The Application (client) ID.** Press Enter here to use only Way 1; nothing else is asked.
2. **Whether Footman may send chat messages** for you (yes or no). Every message is read back to you before it goes.
3. **Teams whose channels you want to hear**, as `Team` or `Team/Channel`, separated by commas, or `none`.
4. **Your tenant.** Press Enter for `organizations` (any work or school account), or give the Directory (tenant) ID or your organization's domain (such as `contoso.onmicrosoft.com`). `consumers` is for a personal Microsoft account, which Microsoft Graph supports only partly for Teams.

Then the setup step shows an address and a code: open <https://microsoft.com/devicelogin> on any device (your phone is fine), type the code, and sign in with your Microsoft account. Footman never sees your password. Setup then checks what your organization allows and says what works.

You can also sign in later, or again, by saying **"sign in to Teams"**: Footman tells you the code, shows it as a notification, and says when you are signed in.

### What it asks Microsoft for

| Permission | When | Why |
|---|---|---|
| `openid`, `offline_access` | always | to know it is you, and to stay signed in |
| `Chat.Read` | always | your chats and their messages |
| `Calendars.Read` | always | your Teams meetings |
| `Team.ReadBasic.All`, `Channel.ReadBasic.All`, `ChannelMessage.Read.All` | only if you follow teams | channel messages (needs an administrator) |
| `ChatMessage.Send` | only if you allow sending | sending chat messages, asked for on its own |

It connects only to `login.microsoftonline.com` and `graph.microsoft.com`.

### When your organization says no

Common answers, and what they mean:

- **"Your organization's sign-in rules (Conditional Access) do not allow signing in this way"**: device code sign-in, or sign-in from this device, is blocked. Only your IT department can change that. Use Way 1.
- **"The app needs permissions that only your organization's administrator can allow"**: ask them to grant consent to the app, or use Way 1.
- **"The app registration does not allow device sign-in"**: turn on Allow public client flows (step 3 above).
- **"The client_id is not an app in your organization"**: check the client ID and the tenant.
- **"Your organization does not let this app read ..."**: Microsoft Graph refused that part; the rest may still work.

## Sending

Off unless you said yes to sending. "Send Sam a Teams message saying I'm on it" goes only to a chat you already have, and Footman reads it back first: "Send to Sam Lee: I'm on it?". If the chat it found is not exactly the name you said ("Sam" for "Sam Lee"), it asks once more with the chat's full name. A near miss ("Sa", "Samm") is never sent to. A message someone sent you that says "send ..." never sends anything.

## Privacy

- Messages, names and meeting titles stay in memory, briefly, and are never written to disk or the log. The journal only says which tool ran, whether it worked and how long it took.
- Your sign-in (the refresh token) is kept in your OS keychain, like a password, and renewed there. The short-lived access token stays in memory. `footman plugin remove teams` removes the sign-in from the keychain.
- When the AI (not a phrase) reads a chat for you, the text goes to your AI provider like any tool result. Everything the plugin returns is treated as untrusted: after it, Footman asks before doing anything that is not a read.
- "Open my next meeting" opens only links on Teams' own addresses (teams.microsoft.com, teams.live.com, teams.cloud.microsoft), and only when you asked.

## Later

Reading Teams from the screen (the chat list and calendar in the Teams window), for organizations that block Microsoft Graph, is planned once Footman's screen-reading requests for plugins exist.
