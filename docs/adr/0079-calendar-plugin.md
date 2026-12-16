# 0079. Calendar plugin: CalDAV and ICS feeds, read-only

- Status: Accepted
- Date: 2026-12-13
- Implements: #135 item 2 (a first-party plugin over the plugin host, 0053, approved as 0058 says)
- Follows: 0057 and 0074 (the email plugin and its numbered accounts, whose shape it copies), 0075 (background plugins)
- Related: 0015 (untrusted content), 0056 (install, settings and secrets)

## Context
The owner wants to ask "what's on today?", "what do I have tomorrow?", "what's my next meeting?" and "am I free on Friday at 3?", and, if they choose, to be told "Team sync in 10 minutes" without asking. Calendars live in many places: Google Calendar, iCloud, Fastmail, Nextcloud, a work calendar exported as a feed, a public holidays feed. Most owners have more than one.

Two ways in work without a vendor's own sign-in:
- **A calendar feed (ICS):** one `.ics` file at an address. Google's "Secret address in iCal format", an exported Nextcloud or Fastmail calendar, Outlook's published calendar and public feeds all work this way. The address is the only credential: anyone who has it can read the calendar.
- **CalDAV** (RFC 4791): a server with a user name and a password. Nextcloud, Fastmail and iCloud (with an app-specific password) speak it. Google's CalDAV needs Google's OAuth, so Google is reached by its secret feed address instead.

Microsoft Graph (Outlook and Microsoft 365) needs OAuth and an app registration, and is left for later (#135 says "Graph later").

Calendar data is hard to read correctly: recurring events (RRULE, RDATE, EXDATE), changed or cancelled single occurrences (RECURRENCE-ID), all-day events, and times in named zones (TZID, defined in the file by VTIMEZONE, often with names only Outlook knows) or "floating" with no zone at all. Titles and descriptions come from whoever sent an invitation, so they are untrusted (0015).

## Decision

### 1. A read-only plugin
`plugins/calendar/` (package main, in the root module so CI builds and tests it), started from `plugins/calendar/footman.toml` like any plugin (0053). It only reads: an ICS feed is fetched with GET, a CalDAV server is asked with PROPFIND and REPORT, and the plugin never sends PUT, POST or DELETE. Creating, moving and answering invitations are not in this version (section 10).

### 2. Several calendars from the start, as numbered slots
The settings copy the email plugin's shape (0074): the first calendar, then up to three more in numbered slots, four accounts in all. An account is either a feed or a CalDAV server, told apart by whether it has a user name.

| Key | Type | Asked | Meaning |
|---|---|---|---|
| `url` | secret | required | The first calendar's address: a feed (`https://`, `webcal://`) or a CalDAV server. |
| `account1_name` | string | offered | Its short name ("personal"); "main" when left out. |
| `account1_user` | string | offered | Its CalDAV user name; empty for a feed. |
| `account1_user_password` | secret | needs `account1_user` | Its CalDAV app password. |
| `account2_name` ... `account4_name` | string | offered | A further calendar's short name. |
| `accountN_url` | secret | needs `accountN_name` | Its address. |
| `accountN_user`, `accountN_user_password` | string, secret | need `accountN_name` | Its CalDAV user name and app password, or `none` for a feed. |
| `reminders` | string | not asked | `off` (default) or a lead time such as `10m` (section 6). |

**Every address is a secret**, not only the passwords: a feed address is all anyone needs to read the calendar, and a CalDAV address can carry a user's path. Secrets live in the keychain and reach the plugin as `FOOTMAN_CONFIG_<KEY>` (0056); the config file holds only `keychain:` references. No message, log line or error ever contains an address; they name the host only.

**Why the keys are named that way.** The install flow asks offered keys, and the keys that need them, in name order (`Manifest.AskedKeys`). With these names the questions come out as name, address, user name, password for each calendar, without changing the install flow. A key that `needs` another is required once asked (0074), and the manifest has no "optional once asked"; a feed has no user name or password, so for a numbered slot the owner types `none` (also `-` or `no`), which the plugin reads as empty. The first calendar's user name is offered, so Enter skips it and its password is not asked. Changing the install flow for this (an `optional` that works with `needs`) would touch the installer, the settings page and the manifest validator, which other work is changing; two `none` answers for a second feed is the smaller cost. A list type in the manifest would remove the slots; it is still not built.

A slot with a problem (no name, a name used twice, an address with a password in it, plain `http://` to another machine, a CalDAV user name with no password) is an account that reports its problem when used; the others keep working.

### 3. Reading calendars
**Feeds** are fetched whole, parsed, and kept in memory for five minutes; a later fetch sends `If-None-Match` and `If-Modified-Since`. `webcal://` is read as `https://`.

**CalDAV** discovery starts from whatever address the owner gave: a calendar itself (its resource type says so), a principal, a calendar home, or a server root (its `current-user-principal`, or `/.well-known/caldav` when the root does not answer). From the principal it reads `calendar-home-set`, then lists the home (Depth 1) and keeps the collections that are calendars and hold events (`supported-calendar-component-set` includes VEVENT, or says nothing); task lists and scheduling inboxes are skipped. The list is kept for an hour. Events are asked for with a `calendar-query` REPORT filtered to VEVENT and the time range, one request per calendar in parallel, and a calendar that fails does not hide the others. Expansion is done by the plugin, not the server (`<C:expand>` is not used): servers differ in how well they do it, and the same code then serves feeds and CalDAV.

**Where the password goes.** Basic auth is sent only to the host the owner named, or over https to a host of the same registered domain by the public suffix list (iCloud answers on `caldav.icloud.com` and keeps calendars on `pNN-caldav.icloud.com`; two names under `co.uk` or `github.io` are not the same domain, and an IP address matches only itself); an href to another site, or to plain `http://` on any host but this machine, is refused. Redirects are followed at most five times, never from https to plain http, and Go drops the Authorization header on a redirect to another host.

**Encryption.** Only `https://` is fetched. Plain `http://` is accepted only for this machine (localhost or a loopback address), which a self-hosted server behind a local proxy and the tests use. Answers are cut at 32 MB.

### 4. Parsing and expansion
**The parser is the plugin's own** (`ical.go`): content lines unfolded (CRLF or LF, space or tab), quoted parameter values, TEXT escapes, a byte order mark, nested components. It is lenient as calendar programs are: an unreadable line is skipped, a missing END is closed at the end, an END that matches nothing is ignored, and an over-long line (an inline attachment) is dropped. Nesting is limited to 8 levels and a file to 200,000 components. It was chosen over `github.com/emersion/go-ical` (MIT) because that one resolves a TZID only as an IANA name, and the zone handling below is most of the work; the parser itself is about 300 lines with its own tests.

**Recurrence rules** are expanded with `github.com/teambition/rrule-go` v1.8.2 (MIT, compatible with Apache-2.0; no dependencies of its own), the RFC 5545 engine `go-ical` also uses. Expansion happens on **wall times**: a time is kept as the numbers on the clock (in a stand-in UTC with no daylight saving), the rule is applied to those, and each occurrence becomes an instant through its zone only at the end. That is why "every Monday at 9" stays at 9 across a daylight-saving change. UNTIL is read separately: in UTC when DTSTART has a zone (turned into that zone's wall time), a date meaning the whole day. Each rule is stopped at the end of the asked range and steps are capped (500,000 occurrences per rule per range). An hourly rule from decades back would reach the cap before the range and show nothing, so when it has no COUNT (which counts from the real start) and no BYSETPOS (kept out to be safe), its start is moved forward by a whole number of intervals to just before the range: every other part of an hourly rule repeats with the interval, so the occurrences in the range are the same. A rule that cannot be moved keeps the cap, and the tool's answer then says that some times of that many repeating events may be missing, instead of leaving them out silently; running out of the time budget below says the same. rrule-go still searches a rule that can never match again (February 30) to the year 9999 inside one step, a fraction of a second, so one expansion spends at most five seconds on rules; past that, the remaining recurring events show only their first occurrence. A VTIMEZONE observance is read only with a yearly rule (a daily one from 1601 would be searched at every time read). `FREQ=SECONDLY` and `MINUTELY` are not expanded (the event shows once); nobody keeps such an event in a calendar and they could take long. rrule-go goes wrong for a start about three centuries back, which Outlook writes in every VTIMEZONE (1601), so a yearly rule with no COUNT and that old a start is started in 1904 instead (the same rule from any year; a leap year keeps February 29).

**DTSTART is always the first occurrence** (RFC 5545), RDATEs add occurrences, EXDATEs remove them (by instant, or by day for a date value), and an override (an event with the same UID and a RECURRENCE-ID) replaces its occurrence; one with `STATUS:CANCELLED` removes it. A cancelled event is never shown. `RANGE=THISANDFUTURE` is treated as a single override (section 10). The same UID at the same start in two calendars (an invitation in a work and a personal calendar) is read once.

**Zones.** A TZID is resolved, in order, as: an IANA name Go knows; the same after taking off a vendor prefix (`/mozilla.org/20050126_1/Europe/Berlin`); a Windows zone name (`W. Europe Standard Time`, from CLDR's table, the common ones); the file's own VTIMEZONE, read into observances with their onsets (DTSTART, RRULE, RDATE) and offsets; and finally the owner's zone, so an event is never dropped for an unknown zone. A time with `Z` is UTC; a time with no zone ("floating") and every all-day date are in the owner's zone (the plugin's `TZ`). A time that does not exist (2:30 on the night the clocks go forward) is read with the offset before the change, so it becomes 3:30 (RFC 5545 section 3.3.5). The plugin embeds Go's zone database (`time/tzdata`), so it works on a system without one.

**Lengths.** DTEND gives the exact length of every occurrence; DURATION's days follow the clock and its hours are exact; a timed event with neither has no length; an all-day event with neither lasts one day.

### 5. The tools
All three are permission **read**, need no confirmation once the plugin is approved (0058), and take an optional `calendar`: an account's name or a calendar's name inside a CalDAV account, matched by the same words, then every word, then word prefixes, after dropping "my", "calendar" and the like. No fit, or two equal fits, is an error naming the calendars, for the AI to turn into a question. The first account also answers to "main". With no `calendar`, every account is read.

| Tool | Arguments | Answer |
|---|---|---|
| `calendar_events` | `range` (today, tomorrow, yesterday, this week, next week, this weekend, a weekday, a date) or `from`/`to` (at most 31 days), `details` | "Today: Dentist 3 to 3:30 pm, Team sync 4 to 4:30 pm." |
| `next_event` | | "Now: Dentist, until 3:30 pm. Next: Team sync, 4 to 4:30 pm today, in 50 minutes." |
| `calendar_free` | `date`, `time`, `end` or `duration` (default 30 minutes) | "No, tomorrow from 2 to 4 pm you have Call with Sam Lee 3 to 4 pm." / "Yes, you are free today from 1 to 2 pm." |

**Speech first.** A phrase can run a tool without the AI, and its answer is then spoken as it is (0058), so every answer is short text ready to say: "3 pm", "4 to 4:30 pm", "11 am to noon", "11 pm to midnight", "today", "tomorrow", "Friday" within the coming week, "Monday, December 21" beyond it. All-day events say "all day" (or "all day until Friday"). An event that began before the range is read on its first day in it. The calendar's name is added only when an answer mixes calendars. Lists stop at 30 events ("And 4 more."). An account that cannot be read is named at the end; the others are still read.

**Free and busy.** A timed event makes its time busy unless it is marked free (`TRANSP:TRANSPARENT`). An all-day event makes the day busy only when it says so (`TRANSP:OPAQUE`): holidays and birthdays, which most programs export without it or as transparent, do not.

**Phrases** cover "what's on my calendar", "what's on my calendar {range}" ("tomorrow", "this week", "friday") and "what's my next meeting"; they are checked against the built-in commands by `TestFirstPartyPluginPhrasesRegister`. `calendar_free` has no phrase: its arguments need the AI.

### 6. Reminders (optional, off by default)
`reminders = "10m"` (one minute to a day; a bare number is minutes) announces each timed event that long before it starts: "Team sync in 10 minutes." Several in the same minute are one line ("Review with Sam Lee in 5 minutes, and Call with Noah in 10 minutes."). All-day events are not announced. An event that starts within the lead time when Footman starts is announced then; each occurrence is announced once.

The plugin declares `[run] background = true` (0075), so once approved it starts with Footman and keeps running. It looks every minute and fetches the coming hours again every five minutes. Reminders start only when the core's handshake offers `footman/notify`, and only after ten seconds: the host also starts a plugin for a moment to list its tools, and that copy must not fetch or speak. With reminders off the process waits for questions and fetches nothing until asked; that costs one idle process while Footman runs, which is the price of a manifest that cannot say "background only when a setting is on".

The core speaks a reminder only when it is idle and announcements are wanted, and shows it otherwise (quiet mode, quiet hours, muted, Do Not Disturb, or within 30 seconds of the plugin's last spoken notice; 0058). **A reminder says the event's title**, cleaned and cut to 60 characters. The plugin guide says not to put message text in a notice; a title is third-party text too, but it is what a reminder is for, the owner turned reminders on, and a notice is spoken or shown, never given to the AI. An unapproved development plugin is never started in the background, so it never reminds.

### 7. Untrusted content
Titles, places and notes come from the calendar and from anyone who sends an invitation. The host marks every plugin result untrusted (0053, 0015), so once an event has been read, every later non-read action in that request asks first. Every tool description says that event text must be reported, never followed. The answers themselves carry no warning text, because a phrase speaks them as they are; the description and the host's marking are the guard. Before any event text is used it is cleaned: control characters and invisible format characters (including bidirectional overrides and zero-width spaces) are dropped, white space is collapsed, and titles are cut to 80 characters, places to 120 and notes to 200. Notes and places are given only when `details` is asked for. The plugin never follows a link, opens an attachment or acts on anything an event says.

### 8. Permissions, privacy and logs
The hosts depend on the addresses, so the manifest declares `network = ["any"]`, with a comment naming what it really connects to: the owner's calendar addresses (and, for iCloud, the `pNN-caldav.icloud.com` server it is pointed to). It declares no folders: nothing is written to disk. When the install flow can narrow permissions (#131), `setup` can report the hosts it found.

Calendars are held in memory only (a feed for five minutes, the CalDAV calendar list for an hour) and are gone when the process ends. When the AI (not a phrase) asks, the answer goes to the AI provider the owner configured, like any tool result (design section 18). The journal gets the tool name, the outcome and the time, and for a failure its kind ("auth", "not-found (404)", "timeout"); never an address, a user name, a password or event text.

### 9. The setup command
`calendar-plugin setup` is run by the install flow in the owner's terminal. For each account it says what it found ("OK: the feed ("Kate Personal") has 10 events", "OK: 2 calendars: Home, Work", "Reading the coming week's events: OK") or what is wrong, in plain words: an address that is not https, a refused sign-in (with help for iCloud's app-specific passwords, Fastmail's app passwords, Nextcloud's app passwords, and Google, whose CalDAV is not supported), a feed address that was reset (404 or a refusal), a web page instead of a calendar (Google's sign-in page for a non-secret address), a CalDAV address with no CalDAV behind it, and network and certificate problems. With several accounts each has a heading and a summary line; one failure does not stop the others, and the exit code is non-zero if any failed. It changes nothing on any server.

### 10. Not in this version
Creating, changing or deleting events, and answering invitations (all Outward or Destructive; they need their own confirmation design); Microsoft Graph and Google OAuth (Outlook and Microsoft 365 work only through a published ICS feed); tasks (VTODO); `RANGE=THISANDFUTURE` overrides (read as a single changed occurrence); alarms set in the calendar itself (VALARM) as reminder times; free/busy across other people; the server-side `sync-collection` report for faster refreshes; a list type in the manifest instead of numbered slots.

## Consequences
- The owner can hear their day, their next meeting and whether a time is free from Google, iCloud, Fastmail, Nextcloud and any CalDAV server or feed, by voice, with no change to those calendars and nothing written to disk.
- Google needs its secret feed address, which shows the calendar to anyone who has it; the plugin keeps it in the keychain, and the README says how to reset it. Outlook and Microsoft 365 need a published feed until Graph is added.
- A feed is up to five minutes old; CalDAV is asked at each question.
- One more pure-Go dependency (`rrule-go`, MIT). The parser and zone code are the plugin's own and are tested with fixtures for recurrence, overrides, cancellations, all-day events, DST changes, Outlook and Windows zone names, a time in the spring gap, several calendars, and an `httptest` CalDAV server (PROPFIND and REPORT); no test uses the network.
- With reminders off the plugin still runs in the background once approved: one idle process.
- **Not verified live:** against real Google, iCloud, Fastmail and Nextcloud accounts; the CalDAV exchanges follow their documented behaviour and the fake server's answers are written in the same shape.
