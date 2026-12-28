package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gatework/netops/v2/cache"
)

// MemberRef identifies an archived device in one immutable batch.
type MemberRef struct {
	CollectionID string `json:"collection_id"`
	DeviceKey    string `json:"device_key"`
}

// ReadIdentityConflicts verifies selected member headers in a private Read
// callback. Only explicit identity conflicts appear in the result. Missing or
// damaged evidence aborts the read. This does not verify command bodies.
func ReadIdentityConflicts(ctx context.Context, db *sql.DB, selected []MemberRef) (map[MemberRef]bool, error) {
	conflicts := make(map[MemberRef]bool)
	err := visitSelectedReceipts(ctx, db, selected, func(ref MemberRef, receipt *cache.Receipt) {
		if receipt.IdentityConflict() {
			conflicts[ref] = true
		}
	})
	if err != nil {
		return nil, err
	}
	return conflicts, nil
}

// Read all coverage indexes for each selected header in the same query.
// Fetching them separately per device would turn fleet reads into N+1 queries.
const coverageIndex = `(SELECT json_group_array(json_array(i.dimension,i.status,i.source,i.observed_at))
 FROM coverage i WHERE i.collection_id=m.collection_id AND i.device_key=m.device_key)`

func verifyCoverageIndex(receipt *cache.Receipt, encoded []byte) error {
	var rows [][4]string
	if err := json.Unmarshal(encoded, &rows); err != nil || len(rows) != len(receipt.Dimensions) {
		return integrityError("coverage_mismatch")
	}
	expected := make(map[string][3]string, len(rows))
	for _, d := range receipt.Dimensions {
		expected[string(d.Dimension)] = [3]string{string(d.Status), string(d.Source), utc(d.ObservedAt)}
	}
	for _, row := range rows {
		value, ok := expected[row[0]]
		if !ok || value != [3]string(row[1:]) {
			return integrityError("coverage_mismatch")
		}
		delete(expected, row[0])
	}
	return nil
}

type receiptVisitor func(MemberRef, *cache.Receipt)

func visitSelectedReceipts(ctx context.Context, db historyReader, selected []MemberRef, visit receiptVisitor) error {
	seen := make(map[MemberRef]bool, len(selected))
	refs := make([]MemberRef, 0, len(selected))
	for _, ref := range selected {
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	const headers = `SELECT m.collection_id,m.device_key,` + headerColumns + `
 FROM json_each(?) j JOIN members m ON m.collection_id=json_extract(j.value,'$.collection_id') AND m.device_key=json_extract(j.value,'$.device_key')
 JOIN private_members p USING(collection_id,device_key)`
	for batch := range slices.Chunk(refs, 256) {
		input, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		n, err := visitReceipts(ctx, db, visit, headers, string(input))
		if err != nil {
			return err
		}
		if n != len(batch) {
			return integrityError("missing_member")
		}
	}
	return ctx.Err()
}

// Stream private headers once per member. An unverifiable header or
// disagreement between the receipt and index aborts the read or rotation.
func visitReceipts(ctx context.Context, db historyReader, visit receiptVisitor, query string, args ...any) (int, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var ref MemberRef
		var h memberHeader
		if err := rows.Scan(append([]any{&ref.CollectionID, &ref.DeviceKey}, h.columns()...)...); err != nil {
			return 0, err
		}
		m, err := h.verify(ref.CollectionID, ref.DeviceKey)
		if err != nil {
			return 0, err
		}
		visit(ref, &m.Receipt)
		count++
	}
	return count, rows.Err()
}
