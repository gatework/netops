package ops

import (
	"context"
	"sync/atomic"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// ChangeSet returns the approval subject for this deployment, without opening
// sessions. A save binds each reviewed plan (including target and baseline)
// to its own procedure. The hash domain versions this persistence policy.
func (r DeployRequest[C]) ChangeSet() (evidence.Digest, error) {
	if !r.Save && len(r.SaveProcedures) == 0 {
		return ChangeSet(r.Plans)
	}
	if !r.Save || len(r.SaveProcedures) != len(r.Plans) {
		return "", invalidSaveReview()
	}
	members := make([]evidence.Digest, len(r.Plans))
	seen := make(map[string]bool, len(r.Plans))
	for i, p := range r.Plans {
		if p == nil {
			return "", apply.ErrProtocol
		}
		id := p.Target().ID
		approved := r.SaveProcedures[id]
		if seen[id] {
			return "", invalidSaveReview()
		}
		seen[id] = true
		digest, err := p.Digest()
		if err != nil {
			return "", err
		}
		members[i], err = change.SaveMemberDigest(digest, id, approved)
		if err != nil {
			return "", invalidSaveReview()
		}
	}
	return change.SetDigest(members)
}

func invalidSaveReview() error {
	return failure.Wrap(failure.CodeInvalid, "ops: deploy", apply.ErrProtocol).Because("invalid_save_review")
}

func (a sessionApplier[C]) persist(ctx context.Context) (SaveReceipt, error) {
	saver, ok := a.s.(ReviewedSaver)
	if !ok || !a.procedure.Valid() {
		return SaveReceipt{}, failure.New(failure.CodeUnsupported, "reviewed save")
	}
	return ConfirmSave(ctx, saver, a.procedure)
}

// ConfirmSave dispatches one reviewed save after the caller has durably
// journaled and reauthorized its intent. Use only inside a journaled step.
// The receipt remains available on error. An acknowledgement alone does
// not establish independent startup verification.
func ConfirmSave(ctx context.Context, saver ReviewedSaver, approved evidence.Digest) (SaveReceipt, error) {
	if saver == nil || !approved.Valid() {
		return SaveReceipt{}, invalidSaveReview()
	}
	if err := ctx.Err(); err != nil {
		return SaveReceipt{}, err
	}
	var calls atomic.Uint32
	var entered atomic.Bool
	receipt, err := saver.SaveReviewed(ctx, approved, func(c context.Context) error {
		if calls.Add(1) != 1 {
			return apply.ErrProtocol
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.Err(); err != nil {
			return err
		}
		entered.Store(true)
		return nil
	})
	if err != nil {
		return receipt, err
	}
	if calls.Load() != 1 || !entered.Load() || !receipt.Attempted || !receipt.Sent || !receipt.Confirmed || receipt.Uncertain {
		return receipt, change.ErrUnverified
	}
	return receipt, nil
}
