package main

import (
	"context"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/platform"
)

// The "system" context item (ADR-0043): the daemon collects the machine's
// facts once at start (the desktop and session again later, if the daemon
// started before the desktop said them) and gives the pipeline their prompt block while the
// AI's context policy allows it, following config reloads.

// aiContextKey is the context policy that applies to the configured AI
// provider: context.local for a local one (see aiIsLocal), otherwise
// context.cloud.
func aiContextKey(cfg *config.Config) string {
	if aiIsLocal(cfg) {
		return "context.local"
	}
	return "context.cloud"
}

// machineFacts collects the computer's facts from the platform, or the
// portable basics when it cannot tell.
func machineFacts(ctx context.Context, plat platform.Platform, logf func(string, ...any)) platform.SystemFacts {
	if si, ok := plat.(platform.SystemInfo); ok {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		f, err := si.Facts(ctx)
		if err == nil && f.OS != "" {
			return f
		}
		if err != nil {
			logf("system facts: %v", err)
		}
	}
	return platform.BasicFacts()
}

// systemContext is the pipeline's system block for cfg: the facts, and
// user.location when set, while the AI's context policy includes "system",
// else "".
func systemContext(cfg *config.Config, facts platform.SystemFacts) string {
	if !config.ContextAllows(cfg.Strings(aiContextKey(cfg)), "system") {
		return ""
	}
	return core.SystemBlockAt(facts, cfg.String("user.location"))
}

// How long, and how often, the daemon looks again for the desktop and
// session when it started before the desktop imported its variables.
const (
	lateFactsEvery = 5 * time.Second
	lateFactsFor   = 2 * time.Minute
)

// lateFacts holds the machine facts, which the desktop and session can be
// added to after start.
type lateFacts struct {
	mu sync.Mutex
	f  platform.SystemFacts
}

func (l *lateFacts) get() platform.SystemFacts {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f
}

// watch collects the facts every interval, for at most total, until they
// name the desktop and session; it then keeps them and calls found.
func (l *lateFacts) watch(ctx context.Context, every, total time.Duration, collect func() platform.SystemFacts, found func(platform.SystemFacts)) {
	t := time.NewTicker(every)
	defer t.Stop()
	end := time.After(total)
	for {
		select {
		case <-ctx.Done():
			return
		case <-end:
			return
		case <-t.C:
		}
		f := collect()
		if f.Desktop == "" || f.Session == "" {
			continue
		}
		l.mu.Lock()
		l.f = f
		l.mu.Unlock()
		found(f)
		return
	}
}
