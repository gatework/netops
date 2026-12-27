package ops

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/lease"
)

var errLeaseLost = failure.New(failure.CodeUnconfirmed, "ops: wave lost its device lease")

func (r *DeployRequest[C]) prepareLeases(set evidence.Digest) {
	if r.Leases == nil {
		return
	}
	if r.Holder.Purpose == "" {
		r.Holder.Purpose = set.Short()
	}
	r.Holder.Purpose += "/" + rand.Text()
	if r.LeaseTTL <= 0 {
		r.LeaseTTL = time.Hour
	}
}

// guardLeases starts one renewer per wave. The caller joins it before reading
// or releasing the set, whose receipts are mutated by Renew.
func (r DeployRequest[C]) guardLeases(ctx context.Context, set *lease.Set, deadline time.Time) (context.Context, func() error) {
	if r.Leases == nil {
		return ctx, func() error { return nil }
	}
	work, stop := context.WithCancelCause(ctx)
	if !time.Now().Before(deadline) {
		stop(errLeaseLost)
		return work, func() error { return errLeaseLost }
	}
	done := make(chan struct{})
	expiry := time.AfterFunc(time.Until(deadline), func() { stop(errLeaseLost) })
	go func() {
		defer close(done)
		defer expiry.Stop()
		r.renewLeases(work, stop, set, deadline, expiry)
	}()
	return work, func() error {
		stop(nil)
		<-done
		if cause := context.Cause(work); errors.Is(cause, errLeaseLost) {
			return cause
		}
		return nil
	}
}

// Count each term from before the first store operation. This conservative
// monotonic bound includes acquisition time and works with a separate store
// clock. The expiry timer cancels device I/O even if Renew blocks.
func (r DeployRequest[C]) renewLeases(ctx context.Context, stop context.CancelCauseFunc, set *lease.Set, deadline time.Time, expiry *time.Timer) {
	for ctx.Err() == nil {
		next := time.NewTimer(time.Until(deadline) / 3)
		select {
		case <-ctx.Done():
			next.Stop()
			return
		case <-next.C:
		}
		start := time.Now()
		if !start.Before(deadline) {
			stop(errLeaseLost)
			return
		}
		if err := r.Leases.Renew(ctx, set, r.LeaseTTL); err != nil {
			stop(failure.Wrap(failure.CodeUnconfirmed, "renew wave leases", errors.Join(errLeaseLost, err)))
			return
		}
		if !expiry.Stop() || !time.Now().Before(deadline) {
			stop(errLeaseLost)
			return
		}
		deadline = start.Add(r.LeaseTTL)
		expiry.Reset(time.Until(deadline))
	}
}

// A device may already have finished verification when its wave loses
// exclusivity. Correct its receipt without replaying any device operation.
func recordLeaseLoss[C any](ctx context.Context, results []batch.Result[Outcome], tasks map[string]*waveTask[C]) error {
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), apply.DefaultPersistTimeout)
	defer cancel()
	var errs []error
	for i := range results {
		o := &results[i].Value
		rec := &o.Record
		if !rec.Sent() {
			continue
		}
		rec.Status, rec.Failure, rec.Stage = apply.StatusUncertain, failure.CodeUnconfirmed, apply.StageLease
		rec.Diagnostics = append(rec.Diagnostics, apply.Diagnostic{Code: rec.Failure, Stage: rec.Stage})
		rec.Unconfirmed = false
		if err := tasks[o.Device.ID].journal.Write(persist, *rec); err != nil {
			rec.Unconfirmed = true
			o.Codes = append(o.Codes, failure.CodeStorage)
			errs = append(errs, failure.Wrap(failure.CodeStorage, "record lease loss", err))
		}
	}
	return errors.Join(errs...)
}
