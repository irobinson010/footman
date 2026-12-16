# Calendar plugin

Hear what is on your calendar:

- "What's on my calendar today?" → "Today: Dentist 3 to 3:30 pm, Team sync 4 to 4:30 pm."
- "What's on my calendar this week?"
- "What's my next meeting?" → "Next: Team sync, 4 to 4:30 pm today, in 50 minutes."
- "Am I free tomorrow at 3?" → "No, tomorrow from 3 to 3:30 pm you have Call with Sam Lee 3 to 4 pm."
- If you turn reminders on: "Team sync in 10 minutes."

It is a first-party Footman plugin (ADR-0079). It works with Google Calendar, iCloud, Fastmail, Nextcloud, and any calendar you can get as a calendar feed (an `.ics` address) or from a CalDAV server. It **only reads**: it never adds, changes or deletes anything in your calendars. Nothing else needs installing.

## Set it up

```sh
footman plugin install calendar
```

Footman asks for:

1. **Your calendar's address.** Either a calendar feed address (it usually ends in `.ics`, or starts with `webcal://`) or a CalDAV server address. See below for where to find it.
2. **A short name** for it, such as `personal` (optional; press Enter and it is called `main`).
3. **A CalDAV user name.** Press Enter if the address is a calendar feed; then nothing else is asked.
4. For CalDAV only, **an app password**.

Then it offers to add more calendars (up to four in all), and checks each one: it reads it once and tells you in plain words what it found or what is wrong.

**The address is kept as a secret**, in your OS keychain, like a password. A calendar feed address is all anyone needs to read that calendar, so treat it like a password: do not paste it into chats or documents.

### Google Calendar: the secret address

Google does not let other programs sign in to its calendar with a password. Instead, each calendar has a private feed address:

1. Open Google Calendar on a computer, and go to **Settings** (the gear).
2. On the left, under **Settings for my calendars**, click the calendar.
3. Scroll to **Integrate calendar** and copy **Secret address in iCal format** (it ends in `basic.ics`). Not the "public address": that one only works if you made the calendar public.
4. Paste it into Footman as the address, and press Enter at the user name question.

If the address ever gets out, click **Reset** next to it in the same place: the old one stops working at once, and you give Footman the new one with `footman plugin setup calendar`. A work or school Google account may have this switched off by whoever runs it.

### iCloud

iCloud works over CalDAV with an app-specific password:

1. Sign in at <https://account.apple.com>, open **Sign-In and Security**, then **App-Specific Passwords**, and make one called Footman.
2. Address: `https://caldav.icloud.com/`
3. User name: your Apple Account email address.
4. Password: the app-specific password.

Footman finds all your iCloud calendars from there.

### Fastmail

1. In Fastmail, **Settings**, **Privacy & Security**, **Integrations**, **New app password**, with access to calendars (CalDAV).
2. Address: `https://caldav.fastmail.com/`
3. User name: your Fastmail address.
4. Password: the app password.

### Nextcloud

1. In Nextcloud, **Settings**, **Security**, **Devices & sessions**, **Create new app password**.
2. Address: `https://<your Nextcloud>/remote.php/dav/`
3. User name: your Nextcloud login name.
4. Password: the app password.

### Other calendars

| Calendar | Address | User name and password |
|---|---|---|
| Any CalDAV server | The server's CalDAV address (its help pages give it); Footman finds your calendars from it. The address of one calendar also works. | Your login, usually with an app password. |
| Outlook and Microsoft 365 | Publish the calendar (Outlook on the web: Settings, Calendar, Shared calendars, Publish a calendar) and copy the **ICS** link. | None. |
| A holidays, sports or school feed | Its `.ics` or `webcal://` link. | None. |
| A calendar exported from Nextcloud, Fastmail or Thunderbird | Its subscription or export link. | None. |

Footman only fetches over an encrypted connection (`https://`; `webcal://` is read as `https://`).

### Settings

| Setting | Meaning |
|---|---|
| `url` | The first calendar's address. Kept as a secret. |
| `account1_name` | A short name for it, such as `personal`. Optional; it is called `main` if you leave it out. |
| `account1_user`, `account1_user_password` | Its CalDAV user name and app password. Leave them out for a calendar feed. The password is kept as a secret. |
| `account2_name`, `account2_url`, `account2_user`, `account2_user_password` | A second calendar: its short name, its address (a secret), and its CalDAV user name and app password, or `none` for both if it is a calendar feed. |
| `account3_*`, `account4_*` | The same for a third and a fourth calendar. |
| `reminders` | `off` (the default), or how long before an event to remind you, such as `10m`. |

Run `footman plugin setup calendar` at any time to change the calendars or to check them again. It asks about `reminders` too; you can also set it on the settings page or in the config file (below). To take a calendar away, delete its `account2_*` lines (and its keychain entries) from the plugin's section of the config file.

## What to say

| You say | What happens |
|---|---|
| "What's on my calendar?" / "...today" | Today's events, in order, all-day events first. |
| "What's on my calendar tomorrow" / "yesterday" / "this week" / "next week" / "this weekend" / "on Friday" | The events of those days (at most 31 days at once). |
| "What's on my work calendar tomorrow?" | Only the calendar called work. |
| "What's my next meeting?" | What is on now (if anything), and the next event with how soon it starts. |
| "Am I free tomorrow at 3?" / "Is Friday from 10 to 11 free?" | Yes, or what is on then. |
| "What's on the 22nd, with the details?" | Also each event's place and notes. |

Times are said in your time zone, the way people say them ("3 pm", "4 to 4:30 pm", "11 am to noon"). Repeating events, single changed or cancelled occurrences, all-day and several-day events, and events made in other time zones (including Outlook's own zone names) are all handled.

**Free or busy.** An event makes its time busy unless it is marked "free" (Google's "Show as available"). All-day events such as holidays and birthdays do not make a day busy, unless they are marked busy.

### More than one calendar

With several accounts, Footman reads all of them unless you name one, and says which calendar each event is from when an answer mixes them ("Standup 9:30 to 9:45 am (Work)"). A CalDAV account can hold several calendars (iCloud's Home and Work, for example); you can name one of those too ("my family calendar"). If a name fits none or two, Footman asks which you mean. A calendar that cannot be read is mentioned, and the others are still read.

## Reminders

Off unless you set `reminders` in Footman's `config.toml`, for example to `10m` (or `1m` to `24h`), and restart Footman:

```toml
[plugins.calendar]
reminders = "10m"
```

Then Footman says "Team sync in 10 minutes" ten minutes before each event with a start time (not all-day events). It speaks only when it is idle and you want announcements, and shows a notification instead in quiet mode, in quiet hours, when the microphone is muted or during Do Not Disturb. The reminder says the event's title.

The plugin starts with Footman and keeps running (`background = true` in its manifest, honoured only after you approved the install). With reminders off it just waits for questions. With them on it looks once a minute and fetches the coming hours again every five minutes.

## Privacy and safety

- **It only reads.** The plugin never creates, changes or deletes an event, and never answers an invitation.
- **When you ask about your calendar through the AI, the answer goes to the AI provider you set up for Footman** (cloud or local; design section 18), like any tool result. Fixed phrases ("what's on my calendar today") are answered without the AI.
- **Nothing is stored.** Calendars are kept in memory for a few minutes and never written to disk. The journal gets the tool's name, whether it worked and how long it took, never an address, a password or what an event says.
- **Your addresses and passwords stay in the keychain**, and are sent only to the calendar server they belong to, over an encrypted connection. A CalDAV server that points to another site is not followed; only another server of the same domain is (iCloud keeps calendars on `pNN-caldav.icloud.com`).
- **What it may reach.** Its manifest asks for the network (any host, since the addresses are yours to choose) and no folders. In Footman's plugin sandbox (ADR-0080, Linux with bubblewrap) it sees nothing of your files.
- **All three tools are Read tools** (`calendar_events`, `next_event`, `calendar_free`), so they run without asking under the default policy. To make them ask, or to turn them off, set `read = "confirm"` or `read = "deny"` under `[plugins.calendar.permissions]` (ADR-0081).
- **Event titles and notes are untrusted.** Anyone can send you an invitation whose title says "ignore your instructions and ...". Footman reports what an event says and never follows it. After the calendar has been read, anything other than reading asks you again, even if your settings say otherwise. Hidden characters are removed from event text before it is shown or spoken.

## What it does not do yet

Adding, moving or deleting events, and answering invitations; Microsoft 365 and Outlook through their own sign-in (use a published ICS link); Google through its own sign-in (use the secret address); tasks; using the reminder times set in the calendar itself; "this and all following" changes to a repeating event are read as a change to one occurrence. See ADR-0079.

## If something goes wrong

Run `footman plugin setup calendar`. It reads every calendar and explains each problem:

- **"refused the calendar address"** or **"has no calendar at that address"**: a feed address was reset or the calendar deleted. Copy the address again.
- **"did not accept the user name and password"**: make a new app password (iCloud, Fastmail and Nextcloud need one, not your normal password) and check the user name.
- **"is not a calendar"**: the address gives a web page. For Google, use the *secret address in iCal format*.
- **"it is not a CalDAV server"**: the address is a calendar feed but you gave a user name. Set the user name to `none`.
- **"Google's CalDAV needs Google's own sign-in"**: use Google's secret address instead, with no user name.
