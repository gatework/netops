package batch_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

func TestTimeoutCoversRetryBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rep, err := batch.Run(t.Context(), fleet(1), batch.Options[int]{
			Timeout: time.Second, Retry: &batch.Retry{Attempts: 3, Backoff: 2 * time.Second},
			Task: func(context.Context, device.Device) (int, error) { return 42, failure.New(failure.CodeBusy, "read") },
		})
		if err != nil {
			t.Fatal(err)
		}
		got := rep.Results[0]
		if got.State != batch.StateFailed || !errors.Is(got.Err, context.DeadlineExceeded) || got.Attempts != 1 || got.Value != 42 || time.Since(start) != time.Second || got.Codes[0] != failure.CodeTimeout {
			t.Fatalf("device timeout reset: %+v after %v", got, time.Since(start))
		}
	})
}

func TestTimeoutCoversPartitionWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rep, err := batch.Run(t.Context(), fleet(2), batch.Options[int]{
			Timeout: time.Second, Workers: 2, PartitionLimit: 1, Partition: func(device.Device) string { return "core" },
			Task: func(ctx context.Context, _ device.Device) (int, error) {
				<-ctx.Done()
				time.Sleep(time.Second) // Simulate bounded cleanup on the first device.
				return 7, ctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var attempts int
		for _, r := range rep.Results {
			attempts += r.Attempts
			if r.State != batch.StateFailed || !errors.Is(r.Err, context.DeadlineExceeded) {
				t.Fatalf("missing timeout: %+v", r)
			}
		}
		if attempts != 1 {
			t.Fatalf("%d devices called despite queue deadline", attempts)
		}
	})
}

func TestSinkAndEventsCannotRewriteMetadata(t *testing.T) {
	t.Parallel()
	ds := fleet(1)
	ds[0].Labels = map[string]string{"view": "original"}
	check := func(r batch.Result[int]) {
		if r.Device.Labels["view"] != "original" || len(r.Codes) != 1 || r.Codes[0] != failure.CodeRejected {
			t.Errorf("metadata changed: %+v", r)
		}
	}
	mutate := func(r batch.Result[int]) {
		r.Device.Labels["view"] = "mutated"
		r.Codes[0] = failure.CodeAuth
	}
	rep, err := batch.Run(t.Context(), ds, batch.Options[int]{
		PartitionLimit: 1, Partition: func(d device.Device) string { d.Labels["view"] = "assigned"; return "one" },
		Task:   func(context.Context, device.Device) (int, error) { return 7, failure.New(failure.CodeRejected, "read") },
		Sink:   func(_ context.Context, r batch.Result[int]) error { check(r); mutate(r); return nil },
		Events: batch.Events[int]{Finished: func(r batch.Result[int]) { check(r); mutate(r) }},
	})
	if err != nil {
		t.Fatal(err)
	}
	check(rep.Results[0])
	if ds[0].Labels["view"] != "original" {
		t.Fatal("partition callback mutated inventory")
	}
}

func TestTimeoutIncludesWorkerAdmission(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rep, err := batch.Run(t.Context(), fleet(2), batch.Options[int]{
			Workers: 1, Timeout: time.Second,
			Task: func(ctx context.Context, _ device.Device) (int, error) {
				<-ctx.Done()
				time.Sleep(time.Second)
				return 0, ctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		queued := rep.Results[1]
		if queued.Attempts != 0 || !errors.Is(queued.Err, context.DeadlineExceeded) {
			t.Fatalf("queue consumed no time: %+v", queued)
		}
	})
}
