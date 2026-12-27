package batch_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

func TestSuccessfulResults(t *testing.T) {
	t.Parallel()
	r := batch.Report[int]{Results: []batch.Result[int]{
		{State: batch.StateFailed}, {State: batch.StateSucceeded, Value: 4},
		{State: batch.StateSkipped}, {State: batch.StateSucceeded, Value: 2},
	}}
	for _, got := range [][]batch.Result[int]{r.SuccessfulResults(), r.Succeeded()} {
		if len(got) != 2 || got[0].Value != 4 || got[1].Value != 2 {
			t.Fatalf("unexpected successes: %v", got)
		}
		got[0].Value = 0
	}
	if r.Results[1].Value != 4 || (batch.Report[int]{}).SuccessfulResults() != nil {
		t.Fatal("result slice aliases the report or changed nil semantics")
	}
}

func fleet(n int) []device.Device {
	out := make([]device.Device, n)
	for i := range n {
		out[n-1-i] = device.Device{ID: fmt.Sprint("d", i), Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})}
	}
	return out
}

func TestRun(t *testing.T) {
	t.Parallel()
	completed := -1
	ctx := batch.Observe(t.Context(), func(done, total int) {
		if total != 5 || done != completed+1 {
			t.Errorf("batch progress %d/%d following %d", done, total, completed)
		}
		completed = done
	})
	rep, err := batch.Run(ctx, fleet(5), batch.Options[int]{
		Workers: 3, Timeout: time.Second,
		Task: func(ctx context.Context, d device.Device) (int, error) {
			if d.ID == "d2" {
				return 7, failure.New(failure.CodeAuth, "login")
			}
			return 1, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if completed != 5 {
		t.Fatalf("finished %d/5", completed)
	}
	s := rep.Summary()
	if s.Counts[batch.StateSucceeded] != 4 || s.Counts[batch.StateFailed] != 1 || s.Devices[0].Device.ID != "d0" {
		t.Errorf("summary %+v", s)
	}
	if r := rep.Results[2]; r.Value != 7 || r.Codes[0] != failure.CodeAuth {
		t.Errorf("partial value or codes lost: %+v", r)
	}
}

func TestRun_timeoutAndSinkFailure(t *testing.T) {
	t.Parallel()
	rep, err := batch.Run(t.Context(), fleet(4), batch.Options[int]{
		Workers: 1, Timeout: 10 * time.Millisecond,
		Task: func(ctx context.Context, d device.Device) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		},
		Sink: func(context.Context, batch.Result[int]) error { return errors.New("disk full") },
	})
	if err == nil || rep.SinkErr == nil {
		t.Fatal("sink failure not reported")
	}
	if rep.Results[0].Codes[0] != failure.CodeTimeout || rep.Results[3].State != batch.StateSkipped {
		t.Errorf("results %+v", rep.Results)
	}
}

func TestRun_rejectsDuplicates(t *testing.T) {
	t.Parallel()
	d := fleet(1)
	if _, err := batch.Run(t.Context(), append(d, d...), batch.Options[int]{Task: func(context.Context, device.Device) (int, error) { return 0, nil }}); !errors.Is(err, batch.ErrInvalid) {
		t.Errorf("duplicates: %v", err)
	}
}

func ExampleRun() {
	rep, _ := batch.Run(context.Background(), fleet(3), batch.Options[string]{
		Task: func(_ context.Context, d device.Device) (string, error) { return d.ID, nil },
	})
	for _, r := range rep.Results {
		fmt.Println(r.Device.Mgmt, r.State, r.Value)
	}
	// Output:
	// 192.0.2.1 succeeded d0
	// 192.0.2.2 succeeded d1
	// 192.0.2.3 succeeded d2
}

func TestRun_retryAndPartition(t *testing.T) {
	t.Parallel()
	ds := fleet(6)
	for i := range ds {
		ds[i].Site = fmt.Sprint("s", i%2)
	}
	var mu sync.Mutex
	running, peak := map[string]int{}, 0
	tries := map[string]int{}
	rep, err := batch.Run(t.Context(), ds, batch.Options[int]{
		Workers: 6, Partition: func(d device.Device) string { return d.Site }, PartitionLimit: 1,
		Retry: &batch.Retry{Attempts: 3, Backoff: time.Millisecond},
		Task: func(ctx context.Context, d device.Device) (int, error) {
			mu.Lock()
			running[d.Site]++
			peak = max(peak, running[d.Site])
			tries[d.ID]++
			n := tries[d.ID]
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			running[d.Site]--
			mu.Unlock()
			switch {
			case d.ID == "d1" && n < 3:
				return 0, failure.New(failure.CodeTimeout, "read")
			case d.ID == "d2":
				return 0, failure.New(failure.CodeAuth, "login")
			}
			return n, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if peak != 1 {
		t.Errorf("partition limit exceeded: %d at once", peak)
	}
	byID := map[string]batch.Result[int]{}
	for _, r := range rep.Results {
		byID[r.Device.ID] = r
	}
	if r := byID["d1"]; r.State != batch.StateSucceeded || r.Attempts != 3 {
		t.Errorf("transient failure not retried: %+v", r)
	}
	if r := byID["d2"]; r.State != batch.StateFailed || r.Attempts != 1 {
		t.Errorf("auth failure retried: %+v", r)
	}
	if rep.Results[0].Device.ID != "d0" {
		t.Error("results not in device order")
	}
}

func TestTaskSkipped(t *testing.T) {
	t.Parallel()
	check := func(r batch.Result[int]) {
		if r.State != batch.StateSkipped || r.Err != nil || len(r.Codes) != 0 || r.Value != 8 || r.Attempts != 1 {
			t.Errorf("skipped task: %+v", r)
		}
	}
	rep, err := batch.Run(t.Context(), fleet(1), batch.Options[int]{
		Retry:  &batch.Retry{Attempts: 2, Retryable: func([]failure.Code) bool { return true }},
		Task:   func(context.Context, device.Device) (int, error) { return 8, batch.ErrSkipped },
		Sink:   func(_ context.Context, r batch.Result[int]) error { check(r); return nil },
		Events: batch.Events[int]{Finished: check},
	})
	if err != nil || rep.Summary().Counts[batch.StateSkipped] != 1 || !rep.Results[0].Persisted {
		t.Fatalf("skipped: %+v, %v", rep, err)
	}
}

func TestSinkBoundedAfterCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rep, err := batch.Run(ctx, fleet(1), batch.Options[int]{
		Task:        func(context.Context, device.Device) (int, error) { cancel(); return 42, nil },
		SinkTimeout: time.Second,
		Sink: func(ctx context.Context, r batch.Result[int]) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second || ctx.Err() != nil || r.Value != 42 {
				t.Error("sink deadline or result missing")
			}
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) || !rep.Results[0].Persisted {
		t.Fatal(rep, err)
	}
}

func TestCancelInStartedPreventsTask(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rep, err := batch.Run(ctx, fleet(1), batch.Options[int]{
		Events: batch.Events[int]{Started: func(device.Device) { cancel() }},
		Task: func(context.Context, device.Device) (int, error) {
			t.Error("started task after cancellation")
			return 0, nil
		},
	})
	if !errors.Is(err, context.Canceled) || rep.Results[0].State != batch.StateSkipped || rep.Results[0].Attempts != 0 {
		t.Fatal(rep, err)
	}
}

func TestWorkerPanicCannotTriggerRetry(t *testing.T) {
	t.Parallel()
	rep, err := batch.Run(t.Context(), fleet(1), batch.Options[int]{
		Retry: &batch.Retry{Attempts: 2, Backoff: time.Millisecond, Retryable: func([]failure.Code) bool { return true }},
		Task:  func(context.Context, device.Device) (int, error) { panic("confidential") },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Results[0]
	if r.State != batch.StateFailed || r.Attempts != 1 || len(r.Codes) != 1 || r.Codes[0] != failure.CodeInternal || r.Err == nil || r.Err.Error() == "confidential" {
		t.Fatalf("unexpected failure %+v", r)
	}
}
