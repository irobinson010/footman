package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/core"
)

func init() {
	register(command{name: "ui", summary: "open the settings page in your browser (or print its one-time link)", run: cmdUI})
}

// openInBrowser opens a URL with the platform's launcher. A test seam: tests
// never start a browser.
var openInBrowser = func(ctx context.Context, url string) error {
	p, err := newPlatform()
	if err != nil {
		return err
	}
	return p.Launcher().OpenURL(ctx, url)
}

// cmdUI is `footman ui`: it asks the daemon for a one-time link to the local
// settings page (ADR-0072) and opens it, or prints it.
func cmdUI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, socket := clientFlags("ui", "[--print] [section]", stderr)
	printOnly := fs.Bool("print", false, "print the one-time link instead of opening it")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	section := ""
	switch fs.NArg() {
	case 0:
	case 1:
		section = strings.ToLower(fs.Arg(0))
		if !slices.Contains(core.Sections(), section) {
			_, _ = fmt.Fprintf(stderr, "footman ui: unknown section %q (want one of %s)\n", section, strings.Join(core.Sections(), ", "))
			return 2
		}
	default:
		fs.Usage()
		return 2
	}
	c := dial(ctx, *socket, stderr)
	if c == nil {
		return 1
	}
	defer func() { _ = c.Close() }()
	var res api.UILinkResult
	if err := c.Call(ctx, "ui.link", api.UILinkParams{Section: section}, &res); err != nil {
		return fail(stderr, err)
	}
	if *printOnly {
		_, _ = fmt.Fprintln(stdout, res.URL)
		return 0
	}
	if err := openInBrowser(ctx, res.URL); err != nil {
		_, _ = fmt.Fprintf(stderr, "footman: could not open a browser: %v\nOpen this link on this computer (it works once, for a minute):\n", err)
		_, _ = fmt.Fprintln(stdout, res.URL)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "Opening the settings page in your browser. If nothing opens, run `footman ui --print` and open the link it prints on this computer.")
	return 0
}
