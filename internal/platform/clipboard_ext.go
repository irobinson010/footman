package platform

import "context"

// ClipboardState is a saved clipboard: what a hands-free fallback restores
// after it used the clipboard as a scratch pad (ADR-0046 section 7, ADR-0069).
// It holds one data type, the best one: text if the clipboard had text, else
// the first other type (an image, say). A clipboard offering several types
// (rich text with a plain-text twin) keeps only that one; nothing else can be
// offered again through one wl-copy call.
type ClipboardState struct {
	// Empty is true when the clipboard held nothing.
	Empty bool
	// MIME is the saved type, such as "text/plain;charset=utf-8".
	MIME string
	// Data is the saved bytes.
	Data []byte
}

// ClipboardSaver is an optional extension of Clipboard that saves and
// restores the clipboard whatever it holds, so a fallback that borrows it
// (select all, copy, edit, paste) can give it back, images included. Callers
// check for it with a type assertion and fall back to ReadText and WriteText.
type ClipboardSaver interface {
	// Save reads the clipboard. It errors when the content is too large to
	// hold, in which case the caller must not touch the clipboard.
	Save(ctx context.Context) (ClipboardState, error)
	// Restore puts s back, replacing whatever the clipboard holds now.
	Restore(ctx context.Context, s ClipboardState) error
}

// PrimarySelection is an optional extension of Clipboard: the Wayland PRIMARY
// selection, which holds what is highlighted in most apps without any copy.
// Reading it leaves the clipboard alone.
type PrimarySelection interface {
	// ReadPrimary returns the selected text, or "" when nothing is selected
	// or the selection is not text.
	ReadPrimary(ctx context.Context) (string, error)
}
