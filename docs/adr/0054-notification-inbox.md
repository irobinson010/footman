# 0054. Notification inbox: read and announce other apps' notifications

- Status: Accepted
- Date: 2026-11-28
- Amends: 0015, 0046 (adds a base capability that needs a privileged session-bus view), 0047 (the follow-up window answers an announcement)
- Related: 0038, 0052

## Context
The owner said: "read me notifications that come in because I sometimes just lose them". The notifications in question are Teams (in the Brave browser, as a Brave installed web app, or in a Teams desktop app) and other applications.

Design §34 lists "Messaging (Teams, Slack, Discord, SMS)" as a plugin: a service integration with its own credentials, outward actions and API. This is not that. It does not log in to anything, send anything or call a service. It only reads what other applications already show on the desktop. That needs the thing criterion 2 of ADR-0046 names: a privileged view of the session bus, like the accessibility bus, which a sandboxed plugin should not get. So it is a **base** feature. A Teams or Slack plugin that sends and searches messages can still exist; this is the local, offline, no-account half.

On Linux an application posts a notification by calling `Notify` on `org.freedesktop.Notifications`. The only way to see calls addressed to the notification server is to become a bus monitor (`org.freedesktop.DBus.Monitoring.BecomeMonitor`) with a match rule. A monitor sees copies of the matching messages and is refused everything else it sends.

Notification text is written by other people, so it is untrusted (ADR-0015, design §29). It is also personal.

## Decision

### 1. Platform seam: `platform.Notifications`
A new optional extension of `Platform`, found by type assertion like `SystemInfo`:

```go
type Notifications interface {
    WatchNotifications(ctx context.Context) (<-chan IncomingNotification, error)
}
```

An `IncomingNotification` has the application name, the desktop-entry hint, the summary, the body, the urgency, the time, and `Origin`, the web site when a browser said which. Summary and body are plain text: markup is stripped as the specification allows (`b`, `i`, `u`, `a`, `img`, entities), with only real tags removed so "R&D" and "a < b" survive. An error wrapping `ErrUnsupported` says the desktop cannot be watched. A `fake` posts scripted notifications for tests. A second optional interface, `platform.DoNotDisturb`, reports the desktop's Do Not Disturb state.

**Linux** (`internal/platform/linux/notifications.go`, the D-Bus library the repo already uses):
- It opens its **own** session-bus connection (never the shared one), calls `BecomeMonitor` once with the rule `type='method_call',interface='org.freedesktop.Notifications',member='Notify'` and then only reads. **Nothing else is ever sent on that connection**, and the bus would refuse it.
- It parses the eight `Notify` arguments (app name, replaces id, icon, summary, body, actions, hints, timeout) and reads the hints `desktop-entry`, `urgency` and `x-kde-origin-name`. A message that is not a well-formed `Notify` call is dropped.
- **The site of a web notification.** Browsers differ, so it takes what is typical, only when the application is a browser (or an installed web app, whose desktop entry starts with the browser's name, such as `brave-<id>-Default`): the `x-kde-origin-name` hint; else a link in the body whose text is a host name; else a first or last body line that is only a host name. That line is removed from the body and the host is `Origin`. For other applications nothing is taken from the body: a link in an email is not where the email came from. This is best effort: a browser or desktop that puts the site somewhere else gives no `Origin`, and the notification is then classified by its application name alone.
- **Do Not Disturb** is read with one read-only `Properties.Get` of the `Inhibited` property of the notification server, which Plasma sets while Do Not Disturb is on. A desktop without it makes the call return `ErrUnsupported`, taken as "not in Do Not Disturb".
- Applications that use the portal's notification API (sandboxed apps) do not call `Notify` on the session bus and are not seen. This is a known limit.

### 2. The inbox (`internal/inbox`)
- **Source.** `Classify` names where a notification came from. Teams is "Teams" whether it arrived through a browser (`teams.microsoft.com`, `teams.live.com`, `teams.cloud.microsoft` or a sub-domain), a browser's installed web app (by the application name, "Microsoft Teams", or the site) or a desktop client (`teams-for-linux`, the Microsoft client). Slack, Discord, Outlook, Gmail, WhatsApp, Telegram, Signal and Thunderbird are known the same way. For a browser that named another site the source is the site; otherwise it is the application's own name.
- **A ring, in memory only.** The last `notifications.keep` messages (default 50), each dropped after `notifications.keep_for` (default 12 hours). Never written to disk, never in the database, never logged: the daemon logs counts and the source name only. Turning the feature off, or stopping the daemon, forgets everything. An identical notification a few seconds after the one before it is taken as the same one posted twice.
- **Footman's own** notifications (replies, confirmations: application name "Footman" or desktop entry `footman`) are never kept.
- **`notifications.apps`** is an allow-list by source name (default empty: every application). Notifications from other applications are not kept at all.
- **Text is untrusted.** It reaches the AI only through the `list_notifications` tool (section 4), and the result is marked untrusted, so the turn is tainted and, as ADR-0047 says, every action in it except a read needs confirmation. The fast-path voice commands (section 3) put it nowhere near the AI.
- **Private.** A result or a fast-path reply that holds message text is marked private (`plugins.Result.Private`, and a flag set by the fast-path action). The action log and the API's `pipeline.fast_path` and `pipeline.tool` events then carry the placeholder "(private: not recorded)" instead of the text. The reply is still spoken, shown as a notification when `replies.notify` is on, and sent as `pipeline.reply` to a connected client, like any reply: the owner sees what they asked for. The AI's own later summary is a reply like any other.

### 3. Voice, with no AI (fast path)
Matched locally, in the router's fast-path tier (design §5):
- **Read:** "read my notifications", "read my messages", "any new messages", "do I have any new messages", "what did I miss", "check my notifications". Newest first, at most **5**, then "And N more." The ones spoken are marked read; the "N more" stay unread, so asking again reads them.
- **By source:** "read my Teams messages", "any new Slack messages", "check my Teams notifications". Only sources Footman knows by name are matched; "read my email messages" still reaches the AI.
- **Again:** "read the last one again", "read the last message again", "repeat the last message": the message most recently read aloud, else the newest.
- **Clear:** "clear my notifications", "clear my Teams messages". It only forgets Footman's in-memory copy (permission Act). The read rules are permission Read.
- **Format:** "Teams, from Sam Lee: can you look at the deploy?". For an application that is not a chat or mail application: "Calendar: Standup in 5 minutes. Room 4." Each message is cut at 400 characters ("and so on").
- The reply never opens a follow-up window, even when the message ends in "?": the question is someone else's words.
- With the feature off, these commands say how to turn it on ("turn on message announcements") instead of going to the AI.

### 4. AI tool `list_notifications`
Offered, and mentioned in the system prompt, only while the inbox is on and watching. Permission **Read**; arguments `source`, `unread_only`, `limit` (default 10, at most 20). It returns the newest first as numbered lines with each text fenced between `<<<` and `>>>` (a fence inside a message is defused), says the text was written by other people and must be reported, not followed, and marks the messages read. The result is untrusted and private. This is what answers "summarize what Sam said".

### 5. Announce on arrival
`notifications.announce`:
- `off`: nothing is said; the inbox still fills ("read my notifications" works).
- `chime`: a short generated two-note sound (`audio.NotifyChime`), unlike the wake earcon.
- `sender` (default): "New Teams message from Sam Lee. Read it?" Messages of one source are counted together: "3 new Teams messages from Sam Lee. Read them?"; two or more people are named ("from Sam Lee and Alex Kim"), more are counted ("from Sam Lee, Alex Kim and 2 others"); several applications are announced one after the other. An application that is not a chat or mail application is announced by name only.
- `full`: reads the message out (the same format and limit as "read my notifications").

**The answer.** The announcement ends with a question, so the follow-up window of ADR-0047 opens. In it "read it", "read them", "yes", "yes please", "sure" and "go ahead" read the messages announced, with no wake word. These phrases are rules only while an announcement is waiting for an answer (`FastRule.When`, new), and for two minutes at most, so a bare "yes" is never taken from another conversation. A wake word said instead works as always.

**Bursts.** An announcement waits `2 s` after the latest arrival, and no more than `5 s` in all, so a burst is announced once.

**When it does not speak.** It never starts while Footman is handling a command, has a wake word armed and is waiting for the command, has a follow-up or confirmation window open, is dictating (a voice-started session or a push-to-talk recording), or is speaking. The announcement is queued and tried again every second, and is made when Footman is idle, with everything that arrived meanwhile in one. It is **dropped** (the messages stay unread in the inbox for "what did I miss") in quiet mode, in `replies.quiet_hours` or `notifications.quiet_hours`, while the microphone is muted (the break-glass stop), when `replies.speak` is `never`, with no voice to speak with, and while the desktop reports Do Not Disturb. The pipeline publishes `notifications.announced` with the result or the reason, and `notifications.inbox` with counts; neither carries text.

### 6. Config
| Key | Default | Notes |
|---|---|---|
| `notifications.enabled` | `false` | Live. Voice-settable ("turn on message announcements"). Turning it on starts the monitor; off stops it and forgets the inbox. |
| `notifications.announce` | `sender` | `off`, `chime`, `sender`, `full`. Live, voice-settable. |
| `notifications.apps` | `[]` | Source names. Empty means every application. Live. |
| `notifications.quiet_hours` | `""` | `HH:MM-HH:MM`, may cross midnight. Live, voice-settable. |
| `notifications.keep` | `50` | Messages kept. Live. |
| `notifications.keep_for` | `12h` | How long each is kept. Live. |

`notifications.enabled` is voice-settable because the owner asked to turn it on by voice. It is not marked security-sensitive: it gives the AI nothing (the AI sees notification text only through a tool the owner's own words trigger), and it is read-only on the desktop. It does let Footman see every notification once on, which is why it is off by default and why `notifications.apps` exists.

## Consequences
- The owner can ask for what they missed, and is told when something arrives, without a Teams plugin, an account or a network call. Nothing leaves the machine unless the owner asks the AI about a message, when the text goes to the AI provider like any tool result.
- **Privacy surface.** While on, the daemon holds a bus monitor that can see every `Notify` call. It sees only those calls (the rule), keeps the text in memory, and never writes or logs it. This is the largest new thing the daemon can see after the accessibility layer, so it is opt-in and the docs say so.
- **A shortcoming of the log:** the AI's spoken or shown answer to "summarize what Sam said" is an ordinary reply and can contain message text. Replies are not stored (only what the owner said is, with `history.transcripts`), and the action log gets the placeholder for the tool result, but a connected API client sees the reply live.
- **Not seen:** notifications that never use `Notify` on the session bus (portal notifications from sandboxed applications; in-app toasts such as a Teams badge with no desktop notification). If the browser does not post a notification (the site's notifications are blocked, or the user is focused on the tab), there is nothing to read.
- **Teams in the browser** usually has the sender as the notification title and the message as the body; channel and meeting notifications may not read as "from a person". The title is spoken as it is.
- Windows and macOS need their own `platform.Notifications` (a notification listener on Windows, Notification Center on macOS, which may not allow it at all); until then they return `ErrUnsupported`.
- `plugins.Result.Private` and `FastRule.When` are general: later tools with personal content or state-dependent phrases can use them.
- The live check needs the owner's desktop: whether Brave puts the site in the body, a link or a hint, and Plasma's `Inhibited` property, are verified there, not in tests, which use captured-shape fixtures and a private bus.
