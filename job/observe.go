package job

import "context"

type observerKey struct{}

// Observe attaches a progress observer to scheduled work under ctx. It is
// called synchronously after a round ends and may receive concurrent jobs.
func Observe(ctx context.Context, observe func(Run)) context.Context {
	return context.WithValue(ctx, observerKey{}, observe)
}
