package apply

import (
	"context"
	"errors"
	"slices"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/failure"
)

// Finalize records the final outcome once the device session has closed.
// Stage identifies an operation failure outside Execute (open, health, etc.).
// An attempt that never reached Execute must supply a failure.
func (a *Attempt[C]) Finalize(ctx context.Context, stage Stage, opErr, closeErr error) (Record, error) {
	if a == nil || a.state == nil {
		return Record{}, ErrProtocol
	}
	e := a.state
	if !e.busy.CompareAndSwap(false, true) {
		return a.Record(), ErrProtocol
	}
	defer e.publish()
	if e.finalized {
		return e.rec.Clone(), ErrProtocol
	}
	e.finalized = true
	if opErr == nil && !e.started && e.err == nil {
		opErr = ErrProtocol
	}
	switch stage {
	case StageOpen, StagePrecheck, StageWrite, StageVerify, StageClose, StageHealth, StageCheckpoint, StageSave, StageRestore, StageLease, StageJournal:
	default:
		stage = StagePrecheck
	}
	if opErr != nil {
		if e.err == nil {
			_ = e.fail(stage, opErr)
		} else if !errors.Is(e.err, opErr) {
			// A session may join extra cleanup failures to Execute's error.
			e.err = errors.Join(e.err, failure.Wrap(e.rec.Failure, "apply: operation", opErr))
		}
	}
	if closeErr != nil {
		_ = e.fail(StageClose, closeErr)
	}
	if err := ctx.Err(); err != nil && e.err == nil {
		_ = e.fail(stage, err)
	}
	e.rec.Finished = e.req.Now().UTC()
	if err := e.detached(ctx); err != nil {
		_ = e.fail(StageJournal, err)
		// Only repair the journal. Never repeat any device operation.
		if retry := e.detached(ctx); retry != nil {
			e.rec.Unconfirmed = true
			_ = e.fail(StageJournal, retry)
		}
	}
	return e.rec.Clone(), e.err
}

func (e *execution[C]) fail(stage Stage, cause error) error {
	e.rec.Status = StatusFailed
	if e.rec.Sent() {
		e.rec.Status = StatusUncertain
	}
	codes := e.req.Classify(cause)
	switch {
	case errors.Is(cause, change.ErrDrifted):
		codes = []failure.Code{failure.CodeDrifted}
	case errors.Is(cause, ErrProtocol):
		codes = []failure.Code{failure.CodeProtocol}
	case len(codes) == 0:
		codes = []failure.Code{failure.CodeInternal}
	}
	for i, code := range codes {
		if !code.Valid() {
			code = failure.CodeInternal
		}
		if e.rec.Failure == failure.CodeUnset {
			e.rec.Failure, e.rec.Stage = code, stage
		}
		if i == 0 {
			e.err = errors.Join(e.err, failure.Wrap(code, "apply: "+string(stage), cause))
		} else {
			e.err = errors.Join(e.err, failure.New(code, "apply: "+string(stage)))
		}
		d := Diagnostic{Code: code, Stage: stage}
		if !slices.Contains(e.rec.Diagnostics, d) {
			e.rec.Diagnostics = append(e.rec.Diagnostics, d)
		}
	}
	return e.err
}
