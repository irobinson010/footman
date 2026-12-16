package jobs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/irobinson010/footman/internal/jobs"
)

func collect(j jobs.Job) []jobs.Update {
	var out []jobs.Update
	for u := range j.Updates() {
		out = append(out, u)
	}
	return out
}

// Go reports progress, then a final update with the result and its diff.
func TestGoSucceeds(t *testing.T) {
	j := jobs.Go(ctx(t), "job-1", func(_ context.Context, report jobs.Report) (jobs.Result, error) {
		report(jobs.Running, "started")
		return jobs.Result{Summary: "Done.", Diff: "+x"}, nil
	})
	res, err := j.Wait(ctx(t))
	if err != nil || res.Summary != "Done." {
		t.Fatalf("Wait = %+v, %v", res, err)
	}
	us := collect(j)
	if len(us) != 2 || us[0].Message != "started" || us[1].Status != jobs.Succeeded || us[1].Diff != "+x" || us[1].Message != "Done." {
		t.Errorf("updates = %+v", us)
	}
	if j.ID() != "job-1" || j.Status() != jobs.Succeeded {
		t.Errorf("job %s is %v", j.ID(), j.Status())
	}
}

// Cancel ends the function's context; the job is Cancelled and says what
// the function left behind.
func TestGoCancel(t *testing.T) {
	started := make(chan struct{})
	j := jobs.Go(ctx(t), "job-1", func(c context.Context, _ jobs.Report) (jobs.Result, error) {
		close(started)
		<-c.Done()
		return jobs.Result{Summary: "Cancelled. The changes are kept."}, c.Err()
	})
	<-started
	j.Cancel()
	if _, err := j.Wait(ctx(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v", err)
	}
	us := collect(j)
	last := us[len(us)-1]
	if last.Status != jobs.Cancelled || last.Message != "Cancelled. The changes are kept." {
		t.Errorf("final = %+v", last)
	}
	j.Cancel() // safe again
}

// Progress nobody reads is dropped rather than blocking the job, and the
// final update still arrives.
func TestGoDropsUnreadProgress(t *testing.T) {
	j := jobs.Go(ctx(t), "job-1", func(_ context.Context, report jobs.Report) (jobs.Result, error) {
		for range 1000 {
			report(jobs.Running, "tick")
		}
		return jobs.Result{}, errors.New("boom")
	})
	if _, err := j.Wait(ctx(t)); err == nil || err.Error() != "boom" {
		t.Fatalf("Wait = %v", err)
	}
	us := collect(j)
	if last := us[len(us)-1]; last.Status != jobs.Failed || last.Message != "boom" {
		t.Errorf("final = %+v", last)
	}
}
