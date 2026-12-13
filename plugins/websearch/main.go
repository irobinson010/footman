// Command websearch-plugin is Footman's web search plugin: an MCP server over
// stdio that searches the web for AI providers that cannot do it themselves,
// such as Ollama and other local models (ADR-0078). It searches through the
// owner's own SearXNG server or the Brave Search API, and can read one public
// page as text.
//
// The host (internal/plugins/host, ADR-0053) starts it from the plugin's
// footman.toml and passes the owner's settings as FOOTMAN_CONFIG_*
// environment variables. It keeps nothing on disk and never logs a query,
// an address or the API key. See README.md and
// docs/adr/0078-web-search-plugin.md.
//
// `websearch-plugin setup` runs one test search and explains any problem;
// the install flow runs it once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		if !errors.Is(err, errSetupFailed) { // setup has already said what was wrong
			fmt.Fprintln(os.Stderr, "websearch plugin:", err)
		}
		stop()
		os.Exit(1)
	}
}

// run is main with its streams passed in, so tests can drive it.
func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	setup := len(args) > 0 && args[0] == "setup"
	if setup {
		args = args[1:]
	}
	fs := flag.NewFlagSet("websearch-plugin", flag.ContinueOnError)
	fs.SetOutput(errOut)
	build := registerFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := build()
	if err != nil {
		return err
	}
	if setup {
		return runSetup(ctx, cfg, searchClient(), out)
	}

	logf := func(format string, a ...any) { _, _ = fmt.Fprintf(errOut, "websearch: "+format+"\n", a...) }
	a := &app{logf: logf}
	if a.search, err = newSearcher(cfg, searchClient()); err != nil {
		a.cfgErr = err // say so for every search instead of failing at start
	}
	if cfg.FetchPages {
		a.fetch = newFetcher(nil)
	}
	srv := &server{app: a, out: out}

	// Read requests until the host closes stdin or asks us to stop.
	done := make(chan error, 1)
	go func() { done <- srv.serve(ctx, in) }()
	select {
	case err := <-done:
		if errors.Is(err, io.ErrClosedPipe) {
			return nil
		}
		return err
	case <-ctx.Done():
		return nil
	}
}
