package operator

import "context"

type parallelLimitKey struct{}

// WithParallelLimit sets the maximum collection workers for one invocation.
// An inner call may narrow but cannot remove or raise an existing ceiling.
func WithParallelLimit(ctx context.Context, limit int) context.Context {
	previous, _ := ctx.Value(parallelLimitKey{}).(int)
	if limit < 1 || previous > 0 && previous <= limit {
		return ctx
	}
	return context.WithValue(ctx, parallelLimitKey{}, limit)
}

// LimitParallel applies the invocation ceiling after flags and local defaults
// have been resolved. Unbounded CLI invocations retain their normal precedence.
// Invalid worker counts remain invalid for the provider to reject.
func LimitParallel(ctx context.Context, workers, configured int) int {
	limit, _ := ctx.Value(parallelLimitKey{}).(int)
	if limit <= 0 {
		return workers
	}
	if configured > 0 {
		limit = min(limit, configured)
	}
	return min(limit, workers)
}
