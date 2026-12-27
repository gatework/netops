package operator

import (
	"context"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/job"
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

func TestWatchSnapshotsArgumentsAndProgress(t *testing.T) {
	t.Parallel()
	spec, err := job.ParseSpec("@every 1h", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	step := job.Job{Name: "watch", Spec: spec, Run: func(context.Context) (string, error) {
		return "", failure.New(failure.CodeStorage, "watch")
	}}
	sched, err := job.NewScheduler([]job.Job{step}, job.Options{})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	observed := make(chan map[string]any, 1)
	watch := Operation{ID: "fixture.watch", Effect: "watch", Invoke: func(ctx context.Context, args map[string]any) (map[string]any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
		}
		round := sched.RunNow(ctx, step)
		round.Codes[0] = failure.CodeInvalid
		observed <- args
		return nil, ctx.Err()
	}}
	ops, drain := WatchSession([]Operation{watch})
	defer drain()
	targets := []string{"sw1"}
	options := map[string]any{"targets": targets}
	input := map[string]any{"filters": []any{options}}
	doc, err := ops[0].Invoke(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	targets[0] = "sw2"
	delete(options, "targets")
	close(release)
	select {
	case args := <-observed:
		want := map[string]any{"filters": []any{map[string]any{"targets": []string{"sw1"}}}}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("worker arguments = %v, want %v", args, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not run")
	}
	id := doc["result"].(watchRun).ID
	for range 2 {
		status, err := ops[1].Invoke(t.Context(), map[string]any{"id": id})
		if err != nil {
			t.Fatal(err)
		}
		last := status["result"].(watchRun).Last
		if last == nil || len(last.Codes) != 1 {
			t.Fatalf("last round = %+v", last)
		}
		if last.Status != job.StatusFailed || last.Codes[0] != failure.CodeStorage {
			t.Errorf("last round changed: %+v", last)
		}
		last.Status, last.Codes[0] = job.StatusSucceeded, failure.CodeClosed
	}
}

func TestWatchProviderExit(t *testing.T) {
	for _, exit := range []func(){runtime.Goexit, func() { panic("private provider data") }} {
		w := &watches{runs: map[string]*watchRun{}}
		doc, err := w.start(t.Context(), "fixture.watch", nil, func(context.Context, map[string]any) (map[string]any, error) {
			exit()
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		w.wg.Wait()
		id := doc["result"].(watchRun).ID
		if w.runs[id].State != "failed" {
			t.Fatalf("status = %s", w.runs[id].State)
		}
		w.close()
	}
}
