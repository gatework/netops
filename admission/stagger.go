package admission

import (
	"context"
	"hash/fnv"
	"time"
)

type scheduledRound struct{}

// Scheduled marks an explicitly enabled polling round. Manual refresh and
// device changes do not inherit delays from the scheduling policy.
func Scheduled(ctx context.Context) context.Context {
	return context.WithValue(ctx, scheduledRound{}, time.Now())
}

// WaitTurn spreads the initial connection burst over the first second of
// each round. Late workers and retries never pay another per-device delay.
func WaitTurn(ctx context.Context, key string) error {
	start, ok := ctx.Value(scheduledRound{}).(time.Time)
	if !ok || time.Since(start) >= time.Second {
		return ctx.Err()
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	wait := time.Until(start.Add(time.Duration(h.Sum32()%1000) * time.Millisecond))
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
