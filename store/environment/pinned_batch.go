package environment

import (
	"context"
	"database/sql"
	"errors"
)

// PinnedBatch amortizes scope and statement preparation over a fleet. It is
// valid only in the Read callback which opened it. Every member retains the
// full header, command order, body and witness checks of PinnedMemberInView.
type PinnedBatch struct {
	id              string
	header, outputs *sql.Stmt
}

// OpenPinnedBatch fixes the environment, module and collection for all reads.
// Close the reader before the enclosing Read callback returns.
func OpenPinnedBatch(ctx context.Context, db *sql.DB, ref CollectionRef) (*PinnedBatch, error) {
	if ref.ID == "" {
		return nil, ErrReplayUnavailable
	}
	if err := privateScope(ctx, db, ref); err != nil {
		return nil, err
	}
	header, err := db.PrepareContext(ctx, headerQuery)
	if err != nil {
		return nil, err
	}
	outputs, err := db.PrepareContext(ctx, outputQuery)
	if err != nil {
		defer header.Close()
		return nil, err
	}
	return &PinnedBatch{ref.ID, header, outputs}, nil
}

// Member validates one member in the original physical order.
func (b *PinnedBatch) Member(ctx context.Context, key string) (VerifiedMember, error) {
	if b == nil || b.id == "" || key == "" {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	var h memberHeader
	err := b.header.QueryRowContext(ctx, b.id, key).Scan(h.columns()...)
	if errors.Is(err, sql.ErrNoRows) {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	if err != nil {
		return VerifiedMember{}, err
	}
	m, err := h.verify(b.id, key)
	if err != nil {
		return VerifiedMember{}, err
	}
	rows, err := b.outputs.QueryContext(ctx, false, "null", b.id, key)
	if err != nil {
		return VerifiedMember{}, err
	}
	return verifyOutputs(rows, b.id, key, m, nil, nil, nil)
}

// Close releases the two prepared statements.
func (b *PinnedBatch) Close() error { return errors.Join(b.outputs.Close(), b.header.Close()) }
