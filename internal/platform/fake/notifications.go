package fake

import (
	"context"
	"fmt"
	"slices"

	"github.com/irobinson010/footman/internal/platform"
)

var (
	_ platform.Notifications = (*Platform)(nil)
	_ platform.DoNotDisturb  = (*Platform)(nil)
)

// watcher is one WatchNotifications call.
type watcher struct {
	ch  chan platform.IncomingNotification
	end context.CancelFunc
}

// WatchNotifications implements platform.Notifications. Notifications sent
// with Post arrive on the returned channel until ctx is done. It returns
// WatchErr, if set, without watching.
func (p *Platform) WatchNotifications(ctx context.Context) (<-chan platform.IncomingNotification, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.WatchErr != nil {
		return nil, p.WatchErr
	}
	wctx, cancel := context.WithCancel(ctx)
	w := &watcher{ch: make(chan platform.IncomingNotification, 64), end: cancel}
	p.watchers = append(p.watchers, w)
	p.watchStarts++
	go func() {
		<-wctx.Done()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.watchers = slices.DeleteFunc(p.watchers, func(x *watcher) bool { return x == w })
		close(w.ch)
	}()
	return w.ch, nil
}

// Post delivers n to every running watcher, as if another application had
// posted it, and returns how many watchers got it.
func (p *Platform) Post(n platform.IncomingNotification) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := 0
	for _, w := range p.watchers {
		select {
		case w.ch <- n:
			sent++
		default:
		}
	}
	return sent
}

// Watching returns how many watchers are running now.
func (p *Platform) Watching() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.watchers)
}

// WatchStarts returns how many times a watch has been started.
func (p *Platform) WatchStarts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.watchStarts
}

// EndWatches ends every running watch from the desktop's side, as if the bus
// had gone away: their channels close.
func (p *Platform) EndWatches() {
	p.mu.Lock()
	ws := slices.Clone(p.watchers)
	p.mu.Unlock()
	for _, w := range ws {
		w.end()
	}
}

// SetDoNotDisturb sets what DoNotDisturb reports.
func (p *Platform) SetDoNotDisturb(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dnd = on
}

// DoNotDisturb implements platform.DoNotDisturb with SetDoNotDisturb's value,
// or DNDErr when set.
func (p *Platform) DoNotDisturb(context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.DNDErr != nil {
		return false, fmt.Errorf("fake: %w", p.DNDErr)
	}
	return p.dnd, nil
}
