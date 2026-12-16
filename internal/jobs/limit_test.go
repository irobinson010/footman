package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/jobs"
	"github.com/irobinson010/footman/internal/jobs/fake"
	"github.com/irobinson010/footman/internal/registry"
)

const guard = 10 * time.Second

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), guard)
	t.Cleanup(cancel)
	return c
}

func newFake(t *testing.T) *fake.Worker {
	t.Helper()
	w, err := fake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// waitFor polls cond until it holds or the guard runs out.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// byID returns the fake's job for the task with the given ID.
func byID(t *testing.T, f *fake.Worker, id string) *fake.Job {
	t.Helper()
	for _, j := range f.Jobs() {
		if j.Task().ID == id {
			return j
		}
	}
	t.Fatalf("no job %s started", id)
	return nil
}

func start(t *testing.T, w jobs.Worker, id string) jobs.Job {
	t.Helper()
	j, err := w.Start(ctx(t), jobs.Task{ID: id, Prompt: "p"})
	if err != nil {
		t.Fatalf("Start(%s): %v", id, err)
	}
	return j
}

// Only limit() jobs run at once; the next waits, queued, and starts when
// one finishes, first come first served.
func TestLimitQueues(t *testing.T) {
	f := newFake(t)
	f.Queue(fake.Outcome{Hold: true, Result: jobs.Result{Summary: "one"}},
		fake.Outcome{Hold: true, Result: jobs.Result{Summary: "two"}},
		fake.Outcome{Hold: true, Result: jobs.Result{Summary: "three"}})
	var limit atomic.Int64
	limit.Store(2)
	w := jobs.Limit(f, func() int { return int(limit.Load()) })

	j1 := start(t, w, "job-1")
	j2 := start(t, w, "job-2")
	waitFor(t, "two jobs to start", func() bool { return len(f.Jobs()) == 2 })
	j3 := start(t, w, "job-3")
	waitFor(t, "job-3 to be queued", func() bool { return j3.Status() == jobs.Queued })
	time.Sleep(20 * time.Millisecond)
	if n := len(f.Jobs()); n != 2 {
		t.Fatalf("%d jobs started with a limit of 2", n)
	}

	byID(t, f, "job-1").Release()
	// The fake hands out outcomes in the order jobs reach it, which for
	// the first two is a race; only the third is sure to get "three".
	if _, err := j1.Wait(ctx(t)); err != nil {
		t.Fatalf("job-1: %v", err)
	}
	waitFor(t, "job-3 to start", func() bool { return len(f.Jobs()) == 3 })
	if got := f.Jobs()[2].Task().ID; got != "job-3" {
		t.Errorf("third started %s", got)
	}
	byID(t, f, "job-2").Release()
	byID(t, f, "job-3").Release()
	if _, err := j2.Wait(ctx(t)); err != nil {
		t.Errorf("job-2: %v", err)
	}
	if res, err := j3.Wait(ctx(t)); err != nil || res.Summary != "three" {
		t.Errorf("job-3 = %+v, %v", res, err)
	}

	// The updates tell the story, ending with the final one.
	var seen []jobs.Status
	for u := range j3.Updates() {
		seen = append(seen, u.Status)
	}
	if len(seen) < 3 || seen[0] != jobs.Queued || seen[len(seen)-1] != jobs.Succeeded {
		t.Errorf("job-3 updates = %v", seen)
	}
}

// Cancelling a queued job ends it at once and frees its place in the queue.
func TestLimitCancelQueued(t *testing.T) {
	f := newFake(t)
	f.Queue(fake.Outcome{Hold: true}, fake.Outcome{Result: jobs.Result{Summary: "later"}})
	w := jobs.Limit(f, func() int { return 0 }) // counts as 1

	j1 := start(t, w, "job-1")
	waitFor(t, "job-1 to start", func() bool { return len(f.Jobs()) == 1 })
	j2 := start(t, w, "job-2")
	j2.Cancel()
	if _, err := j2.Wait(ctx(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled queued job: %v", err)
	}
	if j2.Status() != jobs.Cancelled {
		t.Errorf("status %v", j2.Status())
	}
	j3 := start(t, w, "job-3")
	f.Jobs()[0].Release()
	if _, err := j1.Wait(ctx(t)); err != nil {
		t.Fatal(err)
	}
	res, err := j3.Wait(ctx(t))
	if err != nil || res.Summary != "later" {
		t.Fatalf("job-3 = %+v, %v", res, err)
	}
}

// A worker that is not available fails Start at once, before queueing.
func TestLimitUnavailable(t *testing.T) {
	w := jobs.Limit(unavailable{}, func() int { return 2 })
	_, err := w.Start(ctx(t), jobs.Task{ID: "job-1"})
	var ue *jobs.UnavailableError
	if !errors.As(err, &ue) || !errors.Is(err, jobs.ErrUnavailable) {
		t.Fatalf("Start = %v, want an UnavailableError", err)
	}
}

type unavailable struct{}

func (unavailable) Available() error {
	return &jobs.UnavailableError{Reason: "it isn't installed"}
}

func (unavailable) Start(context.Context, jobs.Task) (jobs.Job, error) {
	return nil, errors.New("Start called")
}

// A failure inside the queued job is the job's failure, with its message.
func TestLimitInnerFails(t *testing.T) {
	f := newFake(t)
	f.Queue(fake.Outcome{Err: errors.New("the tests failed")})
	j := start(t, jobs.Limit(f, func() int { return 1 }), "job-1")
	if _, err := j.Wait(ctx(t)); err == nil || err.Error() != "the tests failed" {
		t.Fatalf("Wait = %v", err)
	}
	var last jobs.Update
	for u := range j.Updates() {
		last = u
	}
	if last.Status != jobs.Failed || last.Message != "the tests failed" {
		t.Errorf("final update = %+v", last)
	}
}
