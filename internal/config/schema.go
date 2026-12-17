package config

import (
	"sort"
	"strings"
)

// Type is the value type of a config key.
type Type string

// Config value types.
const (
	String     Type = "string"
	Bool       Type = "bool"
	Int        Type = "int"
	Float      Type = "float"
	StringList Type = "string-list"
	// Secret is a string that must be a "keychain:<name>" reference.
	Secret Type = "secret"
)

// Reload says when a changed value takes effect.
type Reload string

// Reload modes.
const (
	Live    Reload = "live"
	Restart Reload = "restart"
)

// Key describes one config key. The schema is plain data so the web UI form,
// voice settings and generated docs can all read it.
type Key struct {
	// Path is the dotted key path. A "*" segment stands for a user-chosen
	// name, for example "ai.providers.*.model".
	Path        string   `json:"path"`
	Type        Type     `json:"type"`
	Default     any      `json:"default"` // nil for wildcard keys
	Description string   `json:"description"`
	Enum        []string `json:"enum,omitempty"`   // allowed values (or list items)
	Format      string   `json:"format,omitempty"` // "duration", "timerange", "hostport", "url" or "command" (list items)
	Min         *float64 `json:"min,omitempty"`
	Max         *float64 `json:"max,omitempty"`
	// VoiceSettable: the user may change this by voice. For a Sensitive
	// key it means voice may tighten it at once (Tightens has a direction
	// for it), while loosening it still needs a click.
	VoiceSettable bool   `json:"voice_settable"`
	Reload        Reload `json:"reload"`
	// Sensitive: loosening this needs a physical click (design §29), by
	// voice, the AI, a profile switch and on the settings page. Every key's
	// decision is in sensitive_test.go and ADR-0015 (#215).
	Sensitive bool `json:"security_sensitive"`
}

func f(v float64) *float64 { return &v }

var (
	onOff      = []string{"off", "simple", "smart"}
	permLevels = []string{"auto", "confirm", "deny"}
)

// schema is the single definition of every key. Order is documentation order.
var schema = []Key{
	{Path: "version", Type: Int, Default: int64(1), Description: "Config format version, used for migrations.", Reload: Restart, Min: f(1)},

	{Path: "user.name", Type: String, Default: "", Description: "What the assistant calls you.", VoiceSettable: true, Reload: Live},
	{Path: "user.language", Type: String, Default: "en", Description: "Language code for speech and replies.", VoiceSettable: true, Reload: Live},

	{Path: "user.location", Type: String, Default: "", Description: "Where you are, in your own words, such as \"Raleigh\" or \"Lyon, France\". Given to the AI, when set, so \"what's the weather\" needs no question. Never worked out from your network; sent to the AI provider like other context.", VoiceSettable: true, Reload: Live},

	{Path: "personas.default", Type: String, Default: "ashford", Description: "Persona used when none is addressed by name.", VoiceSettable: true, Reload: Live},
	{Path: "personas.listening", Type: StringList, Default: []string{"ashford"}, Description: "Personas that listen at once; more than one means several personas.", VoiceSettable: true, Reload: Live},
	{Path: "personas.overrides.*.title", Type: String, Description: "How this persona addresses you.", VoiceSettable: true, Reload: Live},
	{Path: "personas.overrides.*.quips", Type: String, Description: "How often this persona quips.", VoiceSettable: true, Reload: Live},

	{Path: "input.dictate.key", Type: String, Default: "F8", Description: "Hotkey for dictation.", Reload: Restart},
	{Path: "input.dictate.mode", Type: String, Default: "hold", Enum: []string{"hold", "toggle"}, Description: "Dictation hotkey: hold (hold to talk, releasing ends) or toggle (tap to talk; the end of speech or a second tap ends).", Reload: Restart},
	{Path: "input.command.key", Type: String, Default: "Shift+F8", Description: "Hotkey for spoken commands.", Reload: Restart},
	{Path: "input.command.mode", Type: String, Default: "hold", Enum: []string{"hold", "toggle"}, Description: "Command hotkey: hold (hold to talk, releasing ends) or toggle (tap to talk; the end of speech or a second tap ends).", Reload: Restart},
	{Path: "input.wake_word", Type: Bool, Default: true, Description: "Listen for the wake word.", VoiceSettable: true, Reload: Live},
	{Path: "input.microphone", Type: String, Default: "default", Description: "Microphone device name, or \"default\".", Reload: Live},
	{Path: "audio.agc", Type: Bool, Default: true, Description: "Normalise the microphone level before wake-word and speech detection, so a quiet microphone still works (ADR-0035).", Reload: Restart},
	{Path: "audio.agc_max_gain_db", Type: Float, Default: 24.0, Min: f(0), Max: f(40), Description: "Most the level normaliser may raise a quiet microphone, in dB.", Reload: Restart},
	{Path: "audio.prefer_echo_cancel", Type: Bool, Default: false, Description: "When input.microphone is \"default\", use an echo-cancelling source (such as PipeWire's echo-cancel) if one is present.", Reload: Restart},

	{Path: "dictation.cleanup", Type: String, Default: "simple", Enum: onOff, Description: "Transcript cleanup level.", VoiceSettable: true, Reload: Live},
	{Path: "dictation.commands", Type: String, Default: "simple", Enum: onOff, Description: "Spoken editing commands such as \"new line\".", VoiceSettable: true, Reload: Live},
	{Path: "dictation.terminal_mode", Type: Bool, Default: true, Description: "Switch dictation to code mode (symbols, no capitals, never Enter) when the focused app is a terminal.", VoiceSettable: true, Reload: Live},
	{Path: "dictation.stop_phrases", Type: StringList, Default: []string{"stop dictation", "end dictation", "that's all"}, Description: "Phrases that end a voice-started dictation session (\"<wake word>, write\"). They count only as the whole utterance, so \"stop dictation errors\" is typed. \"<wake word>, stop\" and the break-glass stop always end it too (ADR-0045).", VoiceSettable: true, Reload: Live},
	{Path: "dictation.idle_timeout", Type: String, Default: "60s", Format: "duration", Description: "End a voice-started dictation session after this much silence. 0s never ends it (ADR-0045).", Reload: Live},
	{Path: "dictation.notes_dir", Type: String, Default: "~/Documents/Footman notes", Description: "Folder for new notes and documents (\"<wake word>, write in a new note\"), which are opened in your default editor. A leading ~ is your home folder.", Reload: Live},
	{Path: "dictation.insert", Type: String, Default: "auto", Enum: []string{"auto", "type", "paste"}, Description: "How text is inserted into the focused app.", VoiceSettable: true, Reload: Live},

	{Path: "keys.deny", Type: StringList, Default: []string{"Ctrl+Alt+Delete", "Ctrl+Alt+F*", "Super+Space"}, Description: "Key chords never pressed by voice (\"press control alt delete\"). Modifiers are Ctrl, Shift, Alt and Super; the key may be F* (any function key) or * (any key). A chord with extra modifiers is denied too. Footman's own hotkeys are always denied (ADR-0046).", Sensitive: true, VoiceSettable: true, Reload: Live},

	{Path: "replies.speak", Type: String, Default: "when-voice", Enum: []string{"always", "when-voice", "never"}, Description: "When replies are spoken aloud.", VoiceSettable: true, Reload: Live},
	{Path: "replies.notify", Type: Bool, Default: true, Description: "Also show spoken replies as a desktop notification. Replies that are not spoken (quiet mode, quiet hours, replies.speak) are always shown.", VoiceSettable: true, Reload: Live},
	{Path: "replies.quiet", Type: Bool, Default: false, Description: "Quiet mode: no earcon or acknowledgement sound, and replies are shown rather than spoken. Also togglable with footman quiet on|off.", VoiceSettable: true, Reload: Restart},
	{Path: "replies.quiet_hours", Type: String, Default: "", Format: "timerange", Description: "Local time range with no spoken replies, like 22:00-07:00. Empty means none.", VoiceSettable: true, Reload: Live},

	{Path: "notifications.enabled", Type: Bool, Default: false, Description: "Watch the notifications other apps post (Teams in a browser or a desktop app, chat clients, mail) so Footman can read them to you and announce new ones (ADR-0054). Off by default: turning it on lets Footman see every notification on this desktop. The last few are kept in memory only, never on disk or in logs, and are forgotten when this is turned off.", VoiceSettable: true, Reload: Live},
	{Path: "notifications.announce", Type: String, Default: "sender", Enum: []string{"off", "chime", "sender", "full"}, Description: "What Footman does when a notification arrives: off (nothing; ask \"read my notifications\"), chime (a short sound), sender (says who it is from, such as \"New Teams message from Sam Lee. Read it?\", and a yes or \"read it\" reads it) or full (reads the whole message). Never while you dictate or give a command (it waits), in quiet mode, in quiet hours or in Do Not Disturb.", VoiceSettable: true, Reload: Live},
	{Path: "notifications.apps", Type: StringList, Default: []string{}, Description: "Only pay attention to these apps, by name, such as Teams or Slack. Empty means every app. Notifications from other apps are not kept at all.", Reload: Live},
	{Path: "notifications.quiet_hours", Type: String, Default: "", Format: "timerange", Description: "Local time range with no announcements, like 22:00-07:00. Empty means none. The messages still wait in the inbox for \"what did I miss\".", VoiceSettable: true, Reload: Live},
	{Path: "notifications.keep", Type: Int, Default: int64(50), Min: f(1), Max: f(500), Description: "How many notifications the inbox keeps (the newest).", Reload: Live},
	{Path: "notifications.keep_for", Type: String, Default: "12h", Format: "duration", Description: "How long a notification stays in the inbox, like 12h or 30m.", Reload: Live},

	{Path: "speech.stt.engine", Type: String, Default: "auto", Description: "Speech-to-text engine (whispercpp, sherpa-parakeet), or \"auto\" to pick by hardware.", Reload: Restart},
	{Path: "speech.stt.model", Type: String, Default: "auto", Description: "Speech-to-text model, or \"auto\".", Reload: Restart},
	{Path: "speech.stt.accelerator", Type: String, Default: "auto", Description: "Accelerator for speech-to-text: auto, cpu, gpu, vulkan or cuda. With auto, the CPU is used if the GPU engine cannot open; the others do not fall back.", Reload: Restart},
	{Path: "speech.vad.min_silence", Type: Float, Default: 0.5, Min: f(0.1), Max: f(5), Description: "Seconds of silence that end an utterance. Lower ends dictation sooner but splits it at short pauses.", Reload: Restart},
	{Path: "speech.wake.boost", Type: Float, Default: 3.0, Min: f(0.5), Max: f(4), Description: "Wake-word sensitivity: the boost given to the wake word's sounds. Higher wakes more often, including by mistake; 1 is strict, 3 normal (with speech.wake.verify), 4 loose.", Reload: Restart},
	{Path: "speech.wake.extra", Type: StringList, Default: []string{}, Description: "Extra wake words besides the listening and default personas' wake words and \"hey footman\", such as \"alfred\". They wake the default persona.", Reload: Live},
	{Path: "speech.wake.verify", Type: Bool, Default: true, Description: "Check each wake word with speech-to-text: the audio from just before it is transcribed, and the wake is dropped unless the transcript starts with a wake word. Lets the spotter be sensitive without false wakes; costs one transcription per wake.", Reload: Restart},
	{Path: "speech.wake.earcon", Type: Bool, Default: true, Description: "Play a short, quiet two-note sound the moment the wake word is heard (and when a follow-up window opens), and a softer falling one when the speech-to-text check does not confirm the wake word, so you know whether to say it again. Not played in quiet mode (replies.quiet).", VoiceSettable: true, Reload: Live},
	{Path: "speech.wake.debug", Type: Bool, Default: false, Description: "Debugging aid for tuning wake-word matching: when speech-to-text drops a wake word, the journal line includes what it heard (quoted, cut to 60 characters). Off by default because the text of speech that was not a command is otherwise never logged: with it on, speech picked up near a wake word ends up in the journal. Not settable by voice.", Reload: Live, Sensitive: true},
	{Path: "speech.followup.enabled", Type: Bool, Default: true, Description: "Keep listening, with no wake word, after a spoken reply that ends in a question (and when Footman asks you to confirm an action), so you can just answer. Needs the wake word listener. Also how a spoken \"yes\" or \"no\" answers a confirmation.", VoiceSettable: true, Reload: Live},
	{Path: "speech.followup.timeout", Type: String, Default: "8s", Format: "duration", Description: "How long the follow-up window waits in silence for your answer before it closes, like 8s or 12s. 0s closes it at once.", VoiceSettable: true, Reload: Live},
	{Path: "speech.wake.threshold", Type: Float, Default: 0.05, Min: f(0.01), Max: f(1), Description: "Score the wake word must reach. Changes little; use speech.wake.boost to tune sensitivity.", Reload: Restart},
	{Path: "speech.tts.engine", Type: String, Default: "persona", Description: "Text-to-speech engine; \"persona\" uses the persona's voice.", Reload: Live},
	{Path: "speech.unload_after", Type: String, Default: "10m", Format: "duration", Description: "Unload the speech models (speech-to-text, VAD, text-to-speech) after this much idle time, and load them again on next use. 0s keeps them loaded.", Reload: Live},

	{Path: "ai.mode", Type: String, Default: "cloud", Enum: []string{"cloud", "local-first", "offline"}, Description: "Where AI requests may go.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "ai.provider", Type: String, Default: "claude", Description: "Name of the provider (under ai.providers) to use. It decides which service gets your words, so changing it needs a click.", Reload: Live, Sensitive: true},
	{Path: "ai.web_search", Type: Bool, Default: true, Description: "Let the AI search the web to answer questions about current things (weather, prices, scores, opening hours, news), when its provider can. Search queries go to the provider. Turning it off by voice is always allowed; turning it on needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "ai.context.turns", Type: Int, Default: int64(6), Min: f(0), Max: f(20), Description: "How many of the latest questions and answers the AI remembers across wake-word commands, so \"open those links\" works after an answer. Kept in memory only, never saved or logged. 0 turns it off.", VoiceSettable: true, Reload: Live},
	{Path: "ai.context.ttl", Type: String, Default: "10m", Format: "duration", Description: "How long after your last request the AI forgets the conversation it remembers (ai.context.turns), like 10m or 30m. 0s means it never expires on its own. Saying \"start over\" also clears it.", VoiceSettable: true, Reload: Live},
	{Path: "ai.providers.*.api_key", Type: Secret, Description: "Keychain reference such as keychain:claude. Never the key itself.", Reload: Live, Sensitive: true},
	{Path: "ai.providers.*.model", Type: String, Description: "Model name.", Reload: Live, Sensitive: true},
	{Path: "ai.providers.*.effort", Type: String, Enum: []string{"low", "medium", "high", "xhigh", "max", "default"}, Description: "How hard the model thinks before it answers, for providers and models that have the setting (Claude 4.6 and newer). Empty means low, the fastest, which suits a spoken reply; \"default\" leaves it to the model (Claude Haiku 5.5 uses medium, which adds seconds before the first word).", Reload: Live, Sensitive: true},
	{Path: "ai.providers.*.reasoning", Type: String, Enum: []string{"auto", "strip", "none"}, Description: "How a local model's reasoning, written in the reply between <think> and </think>, is kept from being spoken (Ollama and OpenAI-compatible servers). Empty or auto strips it when the reply opens with <think>; strip is for models whose chat template opens <think> itself, so the reply starts with reasoning and only </think>: nothing is spoken until </think>; none speaks the reply as it is.", Reload: Restart, Sensitive: true},
	{Path: "ai.providers.*.url", Type: String, Description: "Base URL for self-hosted providers.", Reload: Live, Sensitive: true},
	{Path: "ai.budget.*.monthly_usd", Type: Float, Description: "Monthly spend limit in US dollars for this cloud provider (ADR-0088). Footman adds up an estimate of what each call costs; at the limit it stops using the provider until next month and says so. 0 or unset means no limit.", Min: f(0), Reload: Live, Sensitive: true},
	{Path: "ai.budget.*.warn_at", Type: Float, Description: "Show a warning notification, once a month, when this fraction of the budget is used (ADR-0088). 0 or unset means 0.8.", Min: f(0), Max: f(1), Reload: Live, Sensitive: true},

	{Path: "context.local", Type: StringList, Default: []string{"system"}, Enum: contextItems, Description: "What a local AI may see besides your words (system: OS, desktop, hardware, time, ADR-0043; screen: text and element names read from the focused window, ADR-0046).", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "context.cloud", Type: StringList, Default: []string{"system"}, Enum: contextItems, Description: "What a cloud AI may see besides your words (system: OS, desktop, hardware, time, ADR-0043; screen: text and element names read from the focused window, ADR-0046).", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "handsfree.secret_words", Type: StringList, Default: DefaultSecretWords(), Description: "Words that make a field or window sensitive when they appear in its name (whole words, any case): hands-free control never reads, searches, copies or types into it (ADR-0046 section 9). Adding words works by voice; removing them needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "handsfree.deny_apps", Type: StringList, Default: DefaultDenyApps(), Description: "Apps whose windows hands-free control treats as sensitive: nothing in them is read, searched, copied or typed into (ADR-0046 section 9). Adding apps works by voice; removing them needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "handsfree.large_edit_chars", Type: Int, Default: int64(200), Min: f(1), Description: "A spoken text edit that would remove more than this many characters (or all the text) asks first, and only a click can approve it (ADR-0046 section 3, ADR-0060).", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "handsfree.replace_all_confirm", Type: Int, Default: int64(5), Min: f(1), Description: "\"Replace all\" asks first when there are more matches than this (ADR-0060).", VoiceSettable: true, Reload: Live},
	{Path: "handsfree.edit_mode", Type: String, Default: "select-then-type", Enum: []string{"select-then-type", "direct"}, Description: "How a spoken text edit reaches the app: select the text and type over it, so the app's own undo works (select-then-type), or change it through the accessibility interface directly (direct). ADR-0046 section 3.", Reload: Live},
	{Path: "handsfree.clipboard_apps", Type: StringList, Default: []string{}, Description: "Apps where hands-free editing may use the clipboard round trip when it cannot see the text (select all, copy, edit, paste back; your clipboard is saved and restored): application names such as org.kde.kate, or plain-text for every app the recipes mark as plain text. It moves the cursor and can lose formatting, so it is off for every app until you add it (ADR-0046 section 7, ADR-0069).", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "handsfree.recipes_file", Type: String, Default: "", Description: "A JSON file of your own app recipes (key sequences using an app's own Find and Replace) laid over the built-in ones; an app with the same id replaces the built-in recipe. Empty means the built-in recipes only (ADR-0069).", Reload: Live, Sensitive: true},

	{Path: "handsfree.max_numbers", Type: Int, Default: int64(99), Min: f(1), Max: f(999), Description: "The most numbered badges \"show numbers\" draws over the active window, nearest the cursor first (ADR-0068).", Reload: Live},
	{Path: "handsfree.numbers_timeout", Type: String, Default: "15s", Format: "duration", Description: "How long numbered badges stay up before they hide themselves (ADR-0068).", Reload: Live},

	{Path: "handsfree.accessibility", Type: String, Default: "off", Enum: []string{"off", "auto", "on"}, Description: "Screen control through the desktop's accessibility service (ADR-0046, ADR-0062). off: Footman does not touch it. auto: turns the desktop-wide accessibility switch on when the first hands-free command needs it and back off when Footman stops. on: the same, but at start-up, so apps you open afterwards expose themselves. Change it with `footman a11y enable` and `footman a11y disable`; it takes effect when the service restarts.", Reload: Restart, Sensitive: true},
	{Path: "files.extra_roots", Type: StringList, Default: []string{}, Description: "Folders searched for files by voice besides Documents, Downloads, Desktop, Pictures, Music and Videos (absolute paths; a leading ~ is your home folder). Hidden folders, links and other mounts are never entered (ADR-0067).", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "files.exclude", Type: StringList, Default: []string{"node_modules", "__pycache__", "site-packages", "venv", "vendor", "snap", "steamapps", "target", "dist", "build", "Trash"}, Description: "Folders never searched or offered when you open or find files by voice: a folder name or glob such as node_modules or *.cache, or an absolute path (ADR-0067).", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "files.search_timeout", Type: String, Default: "1500ms", Format: "duration", Description: "How long one file search may walk your folders before it answers with what it has, like 1500ms or 3s (ADR-0067).", Reload: Live},
	{Path: "files.max_entries", Type: Int, Default: int64(100000), Min: f(1000), Max: f(5000000), Description: "How many files and folders one search looks at before it stops (ADR-0067).", Reload: Live},

	{Path: "reading.max_chars", Type: Int, Default: int64(20000), Min: f(200), Max: f(500000), Description: "The most characters \"read this\", \"read the clipboard\" and \"read the terminal\" speak in one go. Past it Footman stops and says how many words it left out (ADR-0070).", Reload: Live},
	{Path: "reading.terminal_lines", Type: Int, Default: int64(15), Min: f(1), Max: f(500), Description: "The most lines \"read the terminal\" speaks: the last ones of the last command's output, or of the screen when no shell prompt is found (ADR-0070).", Reload: Live},
	{Path: "reading.ai_max_chars", Type: Int, Default: int64(8000), Min: f(200), Max: f(100000), Description: "The most characters of highlighted or copied text the AI is given for \"explain this\" and \"summarize this\". It only sees it when context.local or context.cloud includes selection (or clipboard for copied text). Raising it sends more of your text to the AI (ADR-0070).", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "memory.enabled", Type: Bool, Default: false, Description: "Reserved for long-term memory (design section 18), which is not built yet: nothing reads this setting and it is not shown on the settings page.", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "history.transcripts", Type: Bool, Default: true, Description: "Keep transcripts of what you said.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "history.retention_days", Type: Int, Default: int64(30), Min: f(0), Description: "Days to keep transcripts; 0 keeps none.", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "permissions.read", Type: String, Default: "auto", Enum: permLevels, Description: "Policy for read-only actions.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.act", Type: String, Default: "auto", Enum: permLevels, Description: "Policy for actions that change things.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.destructive", Type: String, Default: "confirm", Enum: permLevels, Description: "Policy for destructive actions.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.outward", Type: String, Default: "confirm", Enum: permLevels, Description: "Policy for actions that send things outside.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.trusted_opens", Type: Bool, Default: false, Description: "Let open_url and open_app run on the permissions.act policy even when untrusted content (a web search, a page, a message) is in the task. Off by default: Footman then asks before opening anything it was not told to open by name, because a web page could make it open a link that carries your data (ADR-0073). What you name yourself (\"open Amazon\") never asks. Turning this on removes that protection for opening links and apps.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.action_log", Type: Bool, Default: true, Description: "Record every action in the action log.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "permissions.action_log_retention_days", Type: Int, Default: int64(90), Min: f(0), Description: "Days to keep action log entries.", Reload: Live, Sensitive: true},

	{Path: "speaker.mode", Type: String, Default: "off", Enum: []string{"off", "limit", "owner-only"}, Description: "Speaker recognition (ADR-0077): what voices other than yours may do, once you have taught Footman your voice (footman voice enroll, or Permissions, Your voice, in the settings page). off: every voice is treated as yours. limit: a voice Footman does not know may only ask questions and have things read; anything that acts, sends, deletes or changes settings is refused. owner-only: a voice it does not know is ignored. Stop, cancel and quiet work for every voice. Without an enrolled voice it has no effect. It is not a defense against recordings or voice clones. Tightening works by voice; loosening needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "speaker.threshold", Type: Float, Default: 0.6, Min: f(0.2), Max: f(0.95), Description: "How alike a voice must sound to yours (cosine similarity of speaker embeddings, 0.2 to 0.95) to count as you. Higher refuses strangers more surely but may refuse you on a bad microphone; the settings page shows the last score. Raising it works by voice; lowering it needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "speaker.guest_minutes", Type: Int, Default: int64(60), Min: f(5), Max: f(720), Description: "How long a voice you allow as a guest (with a click, never by voice) may ask questions and do everyday things (not send, delete, run commands or change settings). Guests are kept in memory only. Shortening works by voice; lengthening needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "speaker.adapt", Type: Bool, Default: true, Description: "Slowly fold your clearly recognized commands into your voice profile, so a cold or another microphone does not lock you out. What you enrolled always keeps most of the weight. Turning it off works by voice; on needs a click.", VoiceSettable: true, Reload: Live, Sensitive: true},

	{Path: "commands.shell", Type: String, Default: "off", Enum: []string{"off", "ask", "allowlist"}, Description: "Let the AI run commands on this computer for you (ADR-0076). off: it cannot, and tells you so. ask: every command asks first and shows the exact command line; a spoken yes is enough for a short command known only to read, anything else needs a click. allowlist: commands that match commands.allow run without asking, the rest ask as in ask. Command output is untrusted, and commands that delete, install, use sudo, write files or chain with a shell always need a click. It cannot be turned on by voice.", Reload: Live, Sensitive: true},
	{Path: "commands.allow", Type: StringList, Default: []string{"uptime", "df -h", "free -h", "ip -brief addr", "curl -s https://ifconfig.me", "hostname", "date", "whoami", "nvidia-smi", "sensors"}, Format: "command", Description: "Commands that run without asking when commands.shell is allowlist: a program and its arguments exactly as written (\"df -h\"), or ending in \" *\" for any further arguments (\"git log *\"). No shell operators (; | & > < $). Commands that delete, install, use sudo or write files still ask, whatever this says (ADR-0076).", Reload: Live, Sensitive: true},
	{Path: "commands.timeout", Type: String, Default: "20s", Format: "duration", Description: "How long a command may run before it is stopped, with everything it started (ADR-0076).", Reload: Live, Sensitive: true},
	{Path: "net.public_ip_url", Type: String, Default: "https://ifconfig.me/ip", Format: "url", Description: "The address \"what's my public IP\" asks (one HTTPS request, 5 second timeout). It must answer with the bare IP address (ADR-0076).", Reload: Live, Sensitive: true},

	{Path: "jobs.max_concurrent", Type: Int, Default: int64(2), Min: f(1), Description: "Background jobs that may run at once.", VoiceSettable: true, Reload: Live},
	{Path: "jobs.worker", Type: String, Default: "claude-code", Enum: []string{"builtin", "claude-code", "codex"}, Description: "Worker that runs background jobs.", Reload: Live, Sensitive: true},
	{Path: "jobs.code_edits.new_branch", Type: Bool, Default: true, Description: "Do code edits on a new git branch.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "jobs.code_edits.show_diff", Type: Bool, Default: true, Description: "Show the diff after a code edit.", VoiceSettable: true, Reload: Live, Sensitive: true},
	{Path: "plugin_host.dev_dir", Type: String, Default: "", Description: "A folder with one subfolder per plugin under development (<dir>/<id>/footman.toml). Plugins you install with footman plugin install load on their own; plugins in this folder load only when listed in plugin_host.dev_enabled (ADR-0053). A leading ~ is your home folder.", Reload: Restart, Sensitive: true},
	{Path: "plugin_host.dev_enabled", Type: StringList, Default: []string{}, Description: "Ids of the plugins in plugin_host.dev_dir to load. Every tool of such a plugin asks for confirmation on each call, whatever permissions.* says, unless the plugin also has a matching install approval (ADR-0053, ADR-0058).", Reload: Restart, Sensitive: true},
	{Path: "plugin_host.sandbox", Type: String, Default: "auto", Enum: []string{"auto", "always", "never"}, Description: "Run plugins in a bubblewrap sandbox on Linux, which shows each one only its own folders and the folders its manifest asks for, and the network only if it asks for it (ADR-0080). auto: use the sandbox when bubblewrap works, and otherwise run plugins without it, saying so once in the journal and in `footman plugin list`. always: never start a plugin without it. never: no sandbox at all. It cannot be loosened by voice.", Reload: Restart, Sensitive: true},
	{Path: "plugin_host.unsandboxed", Type: StringList, Default: []string{}, Description: "Ids of the plugins that may run outside the sandbox, with your full rights, when plugin_host.sandbox is auto or always. Also how you allow a plugin whose manifest asks to run unsandboxed (ADR-0080). It cannot be changed by voice.", Reload: Restart, Sensitive: true},

	{Path: "coaching.enabled", Type: Bool, Default: false, Description: "Speech coaching (ADR-0086): keep numbers on how you dictate (words, pace, filler words, corrections, long pauses, sentence length) in footman.db, for a weekly summary with a tip (\"how was my dictation this week\") and short exercises. Never the text or the audio. When Footman knows your voice, only your dictation counts.", VoiceSettable: true, Reload: Live},
	{Path: "coaching.retention_days", Type: Int, Default: int64(90), Min: f(1), Max: f(3650), Description: "Days to keep coaching numbers. Delete them all with `footman coaching forget` or the Speech coaching card.", VoiceSettable: true, Reload: Live},
	{Path: "coaching.fillers", Type: StringList, Default: []string{"um", "uh", "like", "you know", "sort of"}, Description: "Filler words coaching counts. Sounds such as \"um\" always count; words that are also ordinary words (\"like\", \"you know\") count only where set off by a comma or dash, and \"sort of\" not after \"a\" or \"what\".", VoiceSettable: true, Reload: Live},

	{Path: "ui.web", Type: Bool, Default: true, Description: "Serve the settings page on this computer only (127.0.0.1), opened by \"open settings\" or `footman ui` (ADR-0072). Off means no web server at all.", VoiceSettable: true, Reload: Restart, Sensitive: true},
	{Path: "ui.web_port", Type: Int, Default: int64(7381), Min: f(1024), Max: f(65535), Description: "Port of the settings page. It is only ever served on 127.0.0.1.", Reload: Restart},

	{Path: "web.listen", Type: String, Default: "127.0.0.1:7878", Format: "hostport", Description: "Reserved and not used: the settings page is always served on 127.0.0.1 at ui.web_port (ADR-0072), so this is not shown on the settings page. Only a loopback address is accepted.", Reload: Restart, Sensitive: true},

	{Path: "ui.tray", Type: Bool, Default: true, Description: "Show the tray icon (a StatusNotifierItem, as KDE Plasma draws it): whether the microphone is off, listening for the wake word or recording, with a menu to switch listening and quiet mode, stop everything, answer pending confirmations and quit (ADR-0071). Without a system tray the icon does not show.", VoiceSettable: true, Reload: Restart, Sensitive: true},

	{Path: "profiles.active", Type: String, Default: "", Description: "The profile in force: a [profiles.<name>] table of settings laid over the rest of this file, such as work, home or gaming (ADR-0085). Empty means none. Switch by voice (\"work mode\", \"back to normal\") or on the Settings page; a switch that would loosen a security-sensitive setting needs a click.", Reload: Live},
}

var contextItems = []string{"system", "window_title", "clipboard", "selection", "screen", "all"}

// DefaultSecretWords is the default of handsfree.secret_words.
func DefaultSecretWords() []string {
	return []string{"password", "passcode", "PIN", "secret", "token", "API key", "card number", "CVV", "security code"}
}

// DefaultDenyApps is the default of handsfree.deny_apps.
func DefaultDenyApps() []string {
	return []string{"KeePassXC", "Bitwarden", "1Password", "KWalletManager", "Seahorse"}
}

// Schema returns every known key, in documentation order. The result is a
// copy and safe to modify. Plugin tables ([plugins.<id>]) are free-form and
// not listed; see PluginsPrefix.
func Schema() []Key {
	out := make([]Key, len(schema))
	copy(out, schema)
	return out
}

// PluginsPrefix is the table that holds free-form per-plugin settings.
const PluginsPrefix = "plugins"

// Lookup finds the schema entry for a concrete dotted path, matching "*"
// segments. It returns false for unknown paths and for plugin settings.
func Lookup(path string) (Key, bool) {
	parts := strings.Split(path, ".")
	for _, k := range schema {
		if matchPath(strings.Split(k.Path, "."), parts) {
			return k, true
		}
	}
	return Key{}, false
}

func matchPath(pattern, parts []string) bool {
	if len(pattern) != len(parts) {
		return false
	}
	for i, p := range pattern {
		if p != "*" && p != parts[i] {
			return false
		}
	}
	return true
}

func isPlugin(path string) bool {
	return path == PluginsPrefix || strings.HasPrefix(path, PluginsPrefix+".")
}

// knownTables lists top-level tables, used for error hints.
func knownTables() []string {
	seen := map[string]bool{}
	for _, k := range schema {
		if i := strings.Index(k.Path, "."); i > 0 {
			seen[k.Path[:i]] = true
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
