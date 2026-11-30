package fake

import (
	"context"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/platform"
)

// clipboardExt is the state behind the Clipboard's optional interfaces
// (platform.ClipboardSaver and platform.PrimarySelection). It is guarded by
// Clipboard.mu.
type clipboardExt struct {
	mime     string // a non-text type held instead of text, see SetOther
	data     []byte
	primary  string
	restores int
	// SaveErr and RestoreErr, if set, are returned by Save and Restore.
	SaveErr, RestoreErr error
}

// SetOther makes the clipboard hold data of a non-text type, such as an
// image, instead of text.
func (c *Clipboard) SetOther(mime string, data []byte) {
	c.mu.Lock()
	c.text, c.mime, c.data = "", mime, slices.Clone(data)
	c.mu.Unlock()
}

// Other returns the non-text type and data the clipboard holds, if any.
func (c *Clipboard) Other() (string, []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mime, slices.Clone(c.data)
}

// SetPrimary sets the PRIMARY selection.
func (c *Clipboard) SetPrimary(text string) {
	c.mu.Lock()
	c.primary = text
	c.mu.Unlock()
}

// ReadPrimary implements platform.PrimarySelection.
func (c *Clipboard) ReadPrimary(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.primary, nil
}

// Restores is how many times Restore was called.
func (c *Clipboard) Restores() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restores
}

// Save implements platform.ClipboardSaver.
func (c *Clipboard) Save(context.Context) (platform.ClipboardState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.SaveErr != nil {
		return platform.ClipboardState{}, c.SaveErr
	}
	switch {
	case c.mime != "":
		return platform.ClipboardState{MIME: c.mime, Data: slices.Clone(c.data)}, nil
	case c.text == "":
		return platform.ClipboardState{Empty: true}, nil
	}
	return platform.ClipboardState{MIME: "text/plain;charset=utf-8", Data: []byte(c.text)}, nil
}

// Restore implements platform.ClipboardSaver.
func (c *Clipboard) Restore(_ context.Context, s platform.ClipboardState) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restores++
	if c.RestoreErr != nil {
		return c.RestoreErr
	}
	c.text, c.mime, c.data = "", "", nil
	switch {
	case s.Empty:
	case strings.HasPrefix(s.MIME, "text/"):
		c.text = string(s.Data)
	default:
		c.mime, c.data = s.MIME, slices.Clone(s.Data)
	}
	return nil
}

var (
	_ platform.ClipboardSaver   = (*Clipboard)(nil)
	_ platform.PrimarySelection = (*Clipboard)(nil)
)
