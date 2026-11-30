//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/irobinson010/footman/internal/platform"
)

// maxSavedClipboard is the most clipboard data Save keeps (8 MiB). A larger
// clipboard makes Save fail, so the caller leaves the clipboard alone.
const maxSavedClipboard = 8 << 20

func noClipboard(res runResult) bool {
	for _, s := range []string{"Nothing is copied", "No selection", "No suitable type"} {
		if strings.Contains(res.Stderr, s) {
			return true
		}
	}
	return false
}

// Save implements platform.ClipboardSaver with wl-paste: it keeps the text
// type when there is one, else the first type offered.
func (c *Clipboard) Save(ctx context.Context) (platform.ClipboardState, error) {
	res, err := c.run(ctx, runSpec{Name: "wl-paste", Args: []string{"--list-types"}, Capture: true})
	switch {
	case errors.Is(err, errNoTool):
		return platform.ClipboardState{}, unsupportedTool("clipboard", clipboardHint, err)
	case err != nil && noClipboard(res):
		return platform.ClipboardState{Empty: true}, nil
	case err != nil:
		return platform.ClipboardState{}, fmt.Errorf("linux clipboard: list types: %w: %s", err, res.Stderr)
	}
	types := strings.Fields(res.Stdout)
	if len(types) == 0 {
		return platform.ClipboardState{Empty: true}, nil
	}
	pick := types[0]
	for _, t := range types {
		if strings.HasPrefix(t, "text/plain") {
			pick = t
			break
		}
	}
	res, err = c.run(ctx, runSpec{Name: "wl-paste", Args: []string{"--no-newline", "--type", pick}, Capture: true})
	if err != nil {
		return platform.ClipboardState{}, fmt.Errorf("linux clipboard: save %s: %w: %s", pick, err, res.Stderr)
	}
	if len(res.Stdout) > maxSavedClipboard {
		return platform.ClipboardState{}, fmt.Errorf("linux clipboard: %d bytes of %s is too large to save", len(res.Stdout), pick)
	}
	return platform.ClipboardState{MIME: pick, Data: []byte(res.Stdout)}, nil
}

// Restore implements platform.ClipboardSaver.
func (c *Clipboard) Restore(ctx context.Context, s platform.ClipboardState) error {
	if s.Empty {
		return c.WriteText(ctx, "")
	}
	_, err := c.run(ctx, runSpec{Name: "wl-copy", Args: []string{"--type", s.MIME}, Stdin: string(s.Data)})
	if errors.Is(err, errNoTool) {
		return unsupportedTool("clipboard", clipboardHint, err)
	}
	if err != nil {
		return fmt.Errorf("linux clipboard: restore: %w", err)
	}
	return nil
}

// ReadPrimary implements platform.PrimarySelection with wl-paste --primary.
func (c *Clipboard) ReadPrimary(ctx context.Context) (string, error) {
	res, err := c.run(ctx, runSpec{Name: "wl-paste", Args: []string{"--primary", "--no-newline", "--type", "text"}, Capture: true})
	switch {
	case err == nil:
		return res.Stdout, nil
	case errors.Is(err, errNoTool):
		return "", unsupportedTool("clipboard", clipboardHint, err)
	case noClipboard(res):
		return "", nil
	}
	return "", fmt.Errorf("linux clipboard: read primary: %w: %s", err, res.Stderr)
}

var (
	_ platform.ClipboardSaver   = (*Clipboard)(nil)
	_ platform.PrimarySelection = (*Clipboard)(nil)
)
