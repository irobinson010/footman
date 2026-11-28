// Command atspi is a read-only probe of the AT-SPI2 accessibility bus (issue
// #112, ADR-0046 section 10). It lists applications and dumps a bounded tree of
// roles, states, interfaces, action names and text lengths. It never invokes
// an action, edits text, moves focus or subscribes to events, and it never
// prints text or names unless asked (--include-text, --include-names), and
// then never for password-like elements. Throwaway spike code: nothing in the
// main module imports it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	// "probe" is accepted as an optional leading word.
	if len(args) > 0 && args[0] == "probe" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("atspi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o Options
	var out string
	var summary bool
	fs.StringVar(&o.App, "app", "", "only this application (case-insensitive substring of its name or process, for example brave, kate, konsole)")
	fs.IntVar(&o.Walk.MaxDepth, "depth", 6, "how many levels below the application root to fetch")
	fs.IntVar(&o.Walk.MaxNodes, "max-nodes", 600, "most elements to describe per application")
	fs.DurationVar(&o.Walk.Budget, "budget", 15*time.Second, "most time to spend walking one application")
	fs.DurationVar(&o.Walk.CallTimeout, "call-timeout", 2*time.Second, "time limit for each D-Bus call (a hung app costs this much per call)")
	fs.StringVar(&out, "out", "", "write the JSON report to this file (otherwise JSON goes to stdout and the summary to stderr)")
	fs.BoolVar(&summary, "summary", false, "print only the short summary (counts and names of roles, interfaces and applications; no element names or text) on stdout, the thing to paste back")
	fs.BoolVar(&o.ListOnly, "list", false, "only list the applications, do not walk them")
	fs.BoolVar(&o.Walk.Extents, "extents", false, "also read Component.GetExtents in screen and window coordinates (issue #112 Wayland question)")
	fs.BoolVar(&o.Focused, "focused", false, "also list the focused elements and the role path to each")
	fs.DurationVar(&o.Delay, "delay", 0, "wait this long before walking, to give you time to focus a scratch field")
	fs.BoolVar(&o.Walk.IncludeNames, "include-names", false, "SENSITIVE: add the first 40 characters of each element name to the JSON (window titles, link and message names can be private); never for password-like elements")
	fs.BoolVar(&o.IncludeText, "include-text", false, "SENSITIVE: add the first 80 characters of each text element to the JSON; never for password-like elements or terminals")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: atspi [probe] [flags]\n\nRead-only AT-SPI2 probe. Run it on the real desktop, never in CI. Flags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	o.Walk.IncludeText = o.IncludeText
	if o.Walk.MaxDepth < 0 || o.Walk.MaxNodes < 1 {
		fmt.Fprintln(stderr, "atspi: --depth must be >= 0 and --max-nodes >= 1")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	sess, closeSess, err := connectSession()
	if err != nil {
		fmt.Fprintln(stderr, "atspi:", err)
		return 1
	}
	defer closeSess()

	if o.Delay > 0 {
		fmt.Fprintf(stderr, "waiting %s before walking: focus the field you want to inspect now\n", o.Delay)
	}
	d := Deps{
		Session: sess,
		Dial:    connectBus,
		Proc:    readProc,
		Now:     time.Now,
		Sleep: func(ctx context.Context, d time.Duration) {
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
		},
	}
	rep, err := Run(ctx, d, o)
	if err != nil {
		fmt.Fprintln(stderr, "atspi:", err)
		return 1
	}

	switch {
	case out != "":
		f, err := os.Create(out)
		if err != nil {
			fmt.Fprintln(stderr, "atspi:", err)
			return 1
		}
		err = writeJSON(f, rep)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			fmt.Fprintln(stderr, "atspi:", err)
			return 1
		}
		writeSummary(stdout, rep)
		fmt.Fprintf(stdout, "\nfull JSON written to %s\n", out)
	case summary:
		writeSummary(stdout, rep)
	default:
		if err := writeJSON(stdout, rep); err != nil {
			fmt.Fprintln(stderr, "atspi:", err)
			return 1
		}
		writeSummary(stderr, rep)
	}
	return 0
}
