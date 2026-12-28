package batch_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

const panicValue = "confidential callback data"

func checkCallbackError(t *testing.T, err error) {
	t.Helper()
	if failure.Primary(err) != failure.CodeInternal || failure.Reason(err) != "callback_panic" || strings.Contains(err.Error(), panicValue) {
		t.Fatalf("unsafe or missing callback error: %v", err)
	}
}

func TestCallbackPanics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		state                batch.State
		attempts             int
		persisted, sinkError bool
	}{
		{"plan", batch.StateSkipped, 0, false, false},
		{"partition", batch.StateSkipped, 0, false, false},
		{"started", batch.StateFailed, 0, false, false},
		{"clock", batch.StateFailed, 0, false, false},
		{"classify", batch.StateFailed, 1, false, false},
		{"retry", batch.StateFailed, 1, false, false},
		{"sink", batch.StateSucceeded, 1, false, true},
		{"clone", batch.StateSucceeded, 1, false, true},
		{"finished", batch.StateSucceeded, 1, true, false},
		{"progress", batch.StateSucceeded, 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls int
			o := batch.Options[int]{
				Workers: 1,
				Task: func(context.Context, device.Device) (int, error) {
					calls++
					if tc.name == "classify" || tc.name == "retry" {
						return 42, context.DeadlineExceeded
					}
					return 42, nil
				},
				Sink: func(context.Context, batch.Result[int]) error { return nil },
			}
			ctx := t.Context()
			switch tc.name {
			case "plan":
				ctx = batch.Observe(ctx, func(int, int) { panic(panicValue) })
			case "partition":
				o.PartitionLimit = 1
				o.Partition = func(device.Device) string { panic(panicValue) }
			case "clock":
				o.Now = func() time.Time { panic(panicValue) }
			case "started":
				o.Events.Started = func(device.Device) { panic(panicValue) }
			case "retry":
				o.Retry = &batch.Retry{Attempts: 2, Retryable: func([]failure.Code) bool { panic(panicValue) }}
			case "classify":
				o.Classify = func(error) []failure.Code { panic(panicValue) }
			case "sink":
				o.Sink = func(context.Context, batch.Result[int]) error { panic(panicValue) }
			case "clone":
				o.CloneValue = func(int) int { panic(panicValue) }
			case "finished":
				o.Events.Finished = func(batch.Result[int]) { panic(panicValue) }
			case "progress":
				ctx = batch.Observe(ctx, func(n, _ int) {
					if n > 0 {
						panic(panicValue)
					}
				})
			}
			rep, err := batch.Run(ctx, fleet(4), o)
			checkCallbackError(t, err)
			if !rep.Interrupted || len(rep.Results) != 4 || calls != tc.attempts || (rep.SinkErr != nil) != tc.sinkError {
				t.Fatalf("lost result or replayed callback: %+v, calls=%d", rep, calls)
			}
			if tc.sinkError {
				checkCallbackError(t, rep.SinkErr)
			}
			first := rep.Results[0]
			if first.State != tc.state || first.Attempts != tc.attempts || first.Persisted != tc.persisted || first.Value != 42*tc.attempts {
				t.Fatalf("wrong device result: %+v", first)
			}
			if (tc.name == "classify" || tc.name == "retry") && !errors.Is(first.Err, context.DeadlineExceeded) {
				t.Errorf("lost original task failure: %v", first.Err)
			}
			if tc.state == batch.StateFailed {
				checkCallbackError(t, first.Err)
			}
			for _, remaining := range rep.Results[1:] {
				if remaining.State != batch.StateSkipped || remaining.Attempts != 0 {
					t.Fatalf("work after panic: %+v", remaining)
				}
			}
		})
	}
}

func TestStreamPanicJoinsPrefetchedWork(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, released := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	err := batch.Stream(ctx, fleet(10), batch.Options[int]{
		Workers: 2,
		Task: func(ctx context.Context, d device.Device) (int, error) {
			switch d.ID {
			case "d1":
				select {
				case <-started:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			case "d2":
				close(started)
				defer close(released)
				<-ctx.Done()
				return 0, ctx.Err()
			}
			return 1, nil
		},
	}, func(batch.Report[int]) error {
		calls.Add(1)
		panic(panicValue)
	})
	checkCallbackError(t, err)
	if ctx.Err() != nil || calls.Load() != 1 {
		t.Fatalf("consumer not stopped: calls=%d err=%v", calls.Load(), ctx.Err())
	}
	select {
	case <-released:
	default:
		t.Fatal("returned before prefetched task released resources")
	}
}

func TestCallbackPanicPreservesCallerCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rep, err := batch.Run(ctx, fleet(1), batch.Options[int]{
		Task: func(context.Context, device.Device) (int, error) { cancel(); return 10, nil },
		Sink: func(context.Context, batch.Result[int]) error { panic(panicValue) },
	})
	checkCallbackError(t, err)
	if !errors.Is(err, context.Canceled) || !rep.Interrupted || rep.Results[0].Value != 10 || rep.Results[0].Persisted {
		t.Fatalf("lost cancellation or partial result: %+v %v", rep, err)
	}
}
