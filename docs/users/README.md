# User documentation

This section is for people who install and use Footman: dictating text anywhere on your computer and talking to your assistant. You don't need to read about voice training, plugins or the internals to do that.

## Hands-free dictation

You don't need to hold a key. Say your assistant's name and one of these, and everything you say next is typed into the app you are in, until you stop it:

| To start | Say |
|---|---|
| Type into the current app | "Alfred, write", "Alfred, dictate", "Alfred, take a note" or "Alfred, start dictation" |
| Start a new note | "Alfred, write in a new note" (a `.txt` file) or "Alfred, write in a new document" (a `.md` file) in `~/Documents/Footman notes`, opened in your default editor |
| Continue in a file | "Alfred, open meeting notes and write". If several files match, Alfred reads out the top three; say "one", "two" or "three" (or "cancel") |

Use your own assistant's name (Alfred, Klaus, …). "Alfred, write hello" with words after it still types just "hello" and stops.

While dictating, a notification and the tray icon show that the microphone is live. To stop, say "stop dictation", "end dictation", "that's all" or "Alfred, stop" (as a whole sentence, so "stop dictation errors in the log" is typed as text), or say nothing for 60 seconds. "Stop everything" with the wake word stops it too. You can change the phrases (`dictation.stop_phrases`, also by voice) and the timeout (`dictation.idle_timeout`).

While dictating you can also say, as a whole sentence on its own: "new line", "new paragraph", "scratch that" (or "delete that"), "go to the end", "go to the start", "end of line", "start of line", "select all", "undo", "redo", "press enter", "press tab", "press escape" and "save". In a terminal Footman never presses Enter, even if you say "press enter", and leaves out undo, redo, save and select all; end of line, start of line, tab and escape still work. Details: [ADR-0045](../adr/0045-voice-started-dictation.md).

## Pressing keys

Say "Alfred, press control T", "press alt tab", "press escape", "press page down" or "press control shift T then escape". Say a count to repeat a key: "press down five times". You can name the modifiers control, shift, alt and super, the keys a to z, 0 to 9, F1 to F12, the arrows, home, end, page up, page down, tab, enter, escape, delete, backspace, space and some punctuation. Footman only takes a command that starts with "press" or "hit" and is all keys. In a terminal, "press enter" asks "Shall I press enter in the terminal?" first. Some chords are never pressed by voice (`keys.deny`: Control Alt Delete, Control Alt with an F key, Super Space, and Footman's own hotkeys). Details: [ADR-0059](../adr/0059-spoken-key-chords.md).

Say "Alfred, replace brown with red" to edit the text in the field you are in (an app that exposes its text to accessibility tools; it never reads password fields or terminals). It finds whole words nearest the cursor. With two matches it selects the nearest and asks "Replace this one?"; answer "yes", "next", "the second one" or "no". Also: "find brown", "select the last sentence" (or this paragraph, line or word; "select from A to B"), "replace all brown with red", "replace this with red", "delete that", "delete this sentence", "after thanks write kind regards", "insert kind regards after thanks", "go to the end of the paragraph", "go to the end and write see you soon", "undo that" and "put it back". Deleting more than 200 characters, or everything, asks for a click first (`handsfree.large_edit_chars`); "replace all" asks above five matches (`handsfree.replace_all_confirm`); a close but inexact match is never changed without your yes. Details: [ADR-0060](../adr/0060-spoken-text-editing.md).

## Coming soon

- Install: downloading the binary or running the install script
- Setup: `footman setup`, choosing a provider and a persona, and storing keys
- Everyday use: dictation, commands, personas, and the break-glass stop
- Uninstall: `footman uninstall` and the choices it offers for keeping config and data

For the full design in the meantime, see [docs/design.md](../design.md), especially §11 (install and uninstall).
