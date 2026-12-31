package environment

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gatework/netops/v2/device"
)

// PinnedBatch amortizes scope and statement preparation over a fleet. It is
// valid only in the Read callback which opened it. Every member retains the
// full header, command order, body and witness checks of PinnedMemberInView.
type PinnedBatch struct {
	db              *sql.DB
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
	// The driver copies blobs into []byte and Scan copies them again for
	// string fields. SQLite casts a blob byte-for-byte only in a UTF-8 DB.
	// Keep the blob path for other encodings. Both verify length and digest.
	var encoding string
	if err := db.QueryRowContext(ctx, "PRAGMA encoding").Scan(&encoding); err != nil {
		return nil, err
	}
	body := "b.body"
	if encoding == "UTF-8" {
		body = "CAST(b.body AS TEXT)"
	}
	header, err := db.PrepareContext(ctx, headerQuery)
	if err != nil {
		return nil, err
	}
	outputs, err := db.PrepareContext(ctx, outputColumns+body+outputTables+outputMember)
	if err != nil {
		defer header.Close()
		return nil, err
	}
	return &PinnedBatch{db: db, id: ref.ID, header: header, outputs: outputs}, nil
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
	rows, err := b.outputs.QueryContext(ctx, b.id, key)
	if err != nil {
		return VerifiedMember{}, err
	}
	return verifyOutputs(rows, b.id, key, m, nil, nil, nil)
}

// Close releases the two prepared statements.
func (b *PinnedBatch) Close() error { return errors.Join(b.outputs.Close(), b.header.Close()) }

// Devices verifies the immutable membership without retaining command bodies.
// Consumers must still use Member to authenticate each individual capture.
func (b *PinnedBatch) Devices(ctx context.Context) ([]device.Device, error) {
	if b == nil || b.db == nil || b.id == "" {
		return nil, ErrReplayUnavailable
	}
	const query = `SELECT m.device_key,` + headerColumns + `
 FROM members m LEFT JOIN private_members p USING(collection_id,device_key)
 WHERE m.collection_id=? ORDER BY m.device_key`
	rows, err := b.db.QueryContext(ctx, query, b.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []device.Device{}
	for rows.Next() {
		var h memberHeader
		var key string
		if err := rows.Scan(append([]any{&key}, h.columns()...)...); err != nil {
			return nil, err
		}
		m, err := h.verify(b.id, key)
		if err != nil {
			return nil, err
		}
		out = append(out, m.Device)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
