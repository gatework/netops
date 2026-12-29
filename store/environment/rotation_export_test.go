package environment

import (
	"context"
	"time"
)

// ObserveWrites measures the lifetime of successful BEGIN IMMEDIATE transactions in tests.
func ObserveWrites(ctx context.Context, observe func(time.Duration)) context.Context {
	return context.WithValue(ctx, writeObserverKey{}, observe)
}
