package batch

import "context"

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
