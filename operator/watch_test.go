package operator

import (
	"context"
	"testing"
	"time"

	"github.com/gatework/netops/job"
)

func TestWatchProgressAndCancellation(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	done := make(chan struct{})
	spec, err := job.ParseSpec("@every 1h", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	step := job.Job{Name: "watch", Spec: spec, Run: func(context.Context) (string, error) { return "1 observation", nil }}
	sched, err := job.NewScheduler([]job.Job{step}, job.Options{})
	if err != nil {
		t.Fatal(err)
	}
	watch := Operation{ID: "fixture.watch", Effect: "watch", Invoke: func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		sched.RunNow(ctx, step)
		close(started)
		<-ctx.Done()
		close(done)
		return nil, ctx.Err()
	}}
	ops, drain := WatchSession([]Operation{watch})
	defer drain()
	req, release := context.WithCancel(t.Context())
	doc, err := ops[0].Invoke(req, nil)
	release()
	if err != nil {
		t.Fatal(err)
	}
	id := doc["result"].(watchRun).ID
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never started")
	}
	args := map[string]any{"id": id}
	doc, err = ops[1].Invoke(t.Context(), args)
	r := doc["result"].(watchRun)
	if err != nil || r.Rounds != 1 || r.Last.Status != job.StatusSucceeded || r.State != "running" {
		t.Fatalf("status = %+v, %v", r, err)
	}
	doc, err = ops[2].Invoke(t.Context(), args)
	if err != nil || doc["result"].(watchRun).State != "cancelling" {
		t.Fatalf("cancel = %+v, %v", doc, err)
	}
	drain()
	select {
	case <-done:
	default:
		t.Fatal("session closed before watch")
	}
	doc, err = ops[1].Invoke(t.Context(), args)
	if err != nil || doc["result"].(watchRun).State != "cancelled" {
		t.Fatalf("terminal state = %+v, %v", doc, err)
	}
	if _, err := ops[0].Invoke(t.Context(), nil); err == nil {
		t.Fatal("closed session accepted a watch")
	}
}
