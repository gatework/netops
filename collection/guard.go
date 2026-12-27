package collection

import (
	"context"
	"errors"

	"github.com/gatework/netops/v2/device"
)

type targetGuard struct{}

// WithTargetGuard adds a request-specific authorization check to device selection.
// Guards are cumulative so a narrower operation cannot replace caller restrictions.
func WithTargetGuard(ctx context.Context, guard func([]device.Device) error) context.Context {
	if guard == nil {
		return ctx
	}
	// Session work can outlive its initiating request. Chain only the checks.
	// ValidateTargets checks cancellation against the executing context.
	previous, _ := ctx.Value(targetGuard{}).(func([]device.Device) error)
	if previous == nil {
		return context.WithValue(ctx, targetGuard{}, guard)
	}
	return context.WithValue(ctx, targetGuard{}, func(ds []device.Device) error {
		if err := previous(ds); err != nil {
			return err
		}
		return guard(ds)
	})
}

// ValidateTargets checks the actual inventory matches before a provider dials.
func ValidateTargets(ctx context.Context, targets []device.Device) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if guard, ok := ctx.Value(targetGuard{}).(func([]device.Device) error); ok {
		if len(targets) == 0 {
			return errors.New("collection: empty guarded target set")
		}
		return guard(targets)
	}
	return nil
}
