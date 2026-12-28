package batch

import (
	"context"
	"time"
)

type progressKey struct{}

// Observe reports the number of finished devices in each batch under ctx. The
// first event announces the planned size; results of nested batches stay separate.
func Observe(ctx context.Context, report func(completed, total int)) context.Context {
	return context.WithValue(ctx, progressKey{}, report)
}

func observeBatch[T any](ctx context.Context, size int, events Events[T]) Events[T] {
	report, _ := ctx.Value(progressKey{}).(func(int, int))
	if report == nil || size == 0 {
		return events
	}
	report(0, size)
	original := events.Finished
	count := 0
	events.Finished = func(result Result[T]) {
		if original != nil {
			original(result)
		}
		count++
		report(count, size)
	}
	return events
}

// Monitor receives aggregate lifecycle counters without retaining captures.
// Its methods may run concurrently. A nested batch is part of the outer task.
type Monitor interface {
	DeviceTimeout() time.Duration
	Plan(n int)
	Start()
	Finish(state State)
	Persist() func()
}
type monitorKey struct{}
type taskKey struct{}

// WithMonitor attaches a shared observer for the lifetime of a command.
func WithMonitor(ctx context.Context, m Monitor) context.Context {
	return context.WithValue(ctx, monitorKey{}, m)
}

// Persisting marks the interval occupied by snapshot and receipt persistence.
func Persisting(ctx context.Context) func() {
	if m, ok := ctx.Value(monitorKey{}).(Monitor); ok {
		return m.Persist()
	}
	return func() {}
}
