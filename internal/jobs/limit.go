package jobs

import (
	"context"
	"sync"
)

// Available is implemented by a worker that can tell, before a job is
// queued, that it cannot run anything (it then returns an
// *UnavailableError).
type Available interface {
	Available() error
}

// Limit wraps w so that at most limit() of its jobs run at once; the rest
// wait, Queued, in the order they were started (design §19,
// jobs.max_concurrent). limit is read whenever a slot may open, so a change
// takes effect without a restart; a value under 1 counts as 1. Start still
// returns at once, and fails at once when w says it is not available.
func Limit(w Worker, limit func() int) Worker {
	return &limited{w: w, limit: limit}
}

type limited struct {
	w     Worker
	limit func() int

	mu      sync.Mutex
	running int
	waiting []chan struct{}
}

// Available implements Available by asking the wrapped worker.
func (l *limited) Available() error {
	if a, ok := l.w.(Available); ok {
		return a.Available()
	}
	return nil
}

func (l *limited) Start(ctx context.Context, t Task) (Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := l.Available(); err != nil {
		return nil, err
	}
	return Go(ctx, t.ID, func(ctx context.Context, report Report) (Result, error) {
		report(Queued, "queued")
		if err := l.acquire(ctx); err != nil {
			return Result{}, err
		}
		defer l.release()
		inner, err := l.w.Start(ctx, t)
		if err != nil {
			return Result{}, err
		}
		var last Update
		for u := range inner.Updates() {
			if !u.Status.Final() {
				report(u.Status, u.Message)
			}
			last = u
		}
		// The updates are closed, so the job is over and Wait returns at
		// once.
		res, err := inner.Wait(context.WithoutCancel(ctx))
		if last.Status == Cancelled {
			// Keep the worker's own word on what it left behind.
			return Result{Summary: last.Message}, context.Canceled
		}
		return res, err
	}), nil
}

func (l *limited) max() int {
	n := 1
	if l.limit != nil {
		n = max(l.limit(), 1)
	}
	return n
}

// acquire waits for a free slot, first come first served.
func (l *limited) acquire(ctx context.Context) error {
	l.mu.Lock()
	if l.running < l.max() && len(l.waiting) == 0 {
		l.running++
		l.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	l.waiting = append(l.waiting, ch)
	l.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		for i, c := range l.waiting {
			if c == ch {
				l.waiting = append(l.waiting[:i], l.waiting[i+1:]...)
				l.mu.Unlock()
				return ctx.Err()
			}
		}
		l.mu.Unlock()
		// The slot was granted as ctx ended: hand it on.
		l.release()
		return ctx.Err()
	}
}

func (l *limited) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running--
	for l.running < l.max() && len(l.waiting) > 0 {
		ch := l.waiting[0]
		l.waiting = l.waiting[1:]
		l.running++
		close(ch)
	}
}
