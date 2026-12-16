package jobs

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Report sends a progress update with status s (Queued or Running) from a
// function run by Go. Progress that does not fit the job's buffer, because
// nobody is reading Updates, is dropped; the final update never is.
type Report func(s Status, message string)

// updateBuffer is how many updates a job holds for a slow reader, the final
// one included.
const updateBuffer = 32

// Go runs fn in a new goroutine as the job with the given ID and returns at
// once. The job starts Queued; fn moves it on with report. When fn returns,
// the job is Succeeded with fn's result, Cancelled if the job was cancelled
// or ctx ended, or Failed with fn's error. ctx must outlive the job, as for
// Worker.Start.
func Go(ctx context.Context, id string, fn func(ctx context.Context, report Report) (Result, error)) Job {
	ctx, cancel := context.WithCancel(ctx)
	j := &goJob{
		id:      id,
		status:  Queued,
		updates: make(chan Update, updateBuffer),
		done:    make(chan struct{}),
		cancel:  cancel,
	}
	go j.run(ctx, fn)
	return j
}

type goJob struct {
	id      string
	updates chan Update
	done    chan struct{}
	cancel  context.CancelFunc

	mu     sync.Mutex
	status Status
	result Result
	err    error
}

func (j *goJob) run(ctx context.Context, fn func(context.Context, Report) (Result, error)) {
	defer j.cancel()
	res, err := fn(ctx, j.report)
	j.mu.Lock()
	switch {
	case err == nil && ctx.Err() == nil:
		j.status, j.result = Succeeded, res
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		j.status, j.err = Cancelled, context.Canceled
		j.result = res // what was left behind, if anything, for the message
	default:
		j.status, j.err = Failed, err
	}
	u := Update{Status: j.status, Message: j.result.Summary, At: time.Now()}
	if j.status == Succeeded {
		u.Diff = j.result.Diff
	}
	switch {
	case j.status == Failed:
		u.Message = err.Error()
	case j.status == Cancelled && u.Message == "":
		u.Message = "cancelled"
	}
	j.mu.Unlock()
	j.updates <- u // the reporter never fills the last slot
	close(j.updates)
	close(j.done)
}

func (j *goJob) report(s Status, msg string) {
	if s.Final() {
		return
	}
	j.mu.Lock()
	j.status = s
	j.mu.Unlock()
	// Only fn's goroutine sends before the end, so the length cannot grow
	// between the check and the send.
	if len(j.updates) < cap(j.updates)-1 {
		j.updates <- Update{Status: s, Message: msg, At: time.Now()}
	}
}

func (j *goJob) ID() string { return j.id }

func (j *goJob) Status() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status
}

func (j *goJob) Updates() <-chan Update { return j.updates }

func (j *goJob) Wait(ctx context.Context) (Result, error) {
	select {
	case <-j.done:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == Succeeded {
		return j.result, nil
	}
	return Result{}, j.err
}

func (j *goJob) Cancel() { j.cancel() }
