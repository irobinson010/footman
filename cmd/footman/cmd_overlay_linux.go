//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/irobinson010/footman/internal/platform/linux"
)

// The overlay helper of the numbered overlay (ADR-0068). The daemon starts it
// as `footman overlay-helper` and talks to it over stdin and stdout; it is not
// meant to be run by hand.
func init() {
	register(command{name: "overlay-helper", summary: "internal: draws the numbered overlay (started by the daemon)",
		run: func(ctx context.Context, _ []string, _, stderr io.Writer) int {
			if err := linux.RunOverlayHelper(ctx, os.Stdin, os.Stdout); err != nil {
				_, _ = fmt.Fprintln(stderr, "footman overlay-helper:", err)
				return 1
			}
			return 0
		}})
}
