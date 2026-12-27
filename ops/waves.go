package ops

import (
	"context"

	"github.com/gatework/netops/v2/rollout"
)

// RunWaves runs a reviewed schedule in order. The caller owns each wave's
// domain checks, lease and session. A wave reports its failed targets; an
// infrastructure error stops execution irrespective of the failure budget.
// Pending contains the waves never started, including on interruption.
func RunWaves[W any](ctx context.Context, waves []W, strategy rollout.Strategy, run func(context.Context, W) (int, error)) ([]W, bool, error) {
	tracker := rollout.NewTracker(strategy)
	for i, w := range waves {
		if err := ctx.Err(); err != nil {
			return waves[i:], tracker.Stopped(), err
		}
		failures, err := run(ctx, w)
		tracker.Finish(failures)
		if err != nil {
			return waves[i+1:], true, err
		}
		if tracker.Stopped() {
			return waves[i+1:], true, ctx.Err()
		}
	}
	return nil, false, ctx.Err()
}
