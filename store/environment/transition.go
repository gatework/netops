package environment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/assess"
)

// TransitionCounts compares two frozen evaluations within the archive
// transaction. Bound memory to one device regardless of fleet size. The
// stored observation clock, not scan time, determines whether evidence is new.
func TransitionCounts(ctx context.Context, tx *sql.Tx, before, after string) (map[string]int, error) {
	counts := map[string]int{"new": 0, "persistent": 0, "resolved": 0, "incomparable": 0}
	if before == "" {
		return counts, nil
	}
	if before == after || after == "" {
		return nil, errors.New("environment: distinct evaluations required")
	}
	query, err := comparisonQuery(ctx, tx, before, after)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, query, before, after)
	if err != nil {
		return nil, fmt.Errorf("environment: compare evaluations: %w", err)
	}
	defer rows.Close()
	var previous, current []assess.Observation
	flush := func() {
		for _, change := range assess.Compare(previous, current) {
			counts[change.State]++
		}
		previous = previous[:0]
		current = current[:0]
	}
	var key string
	for rows.Next() {
		var o assess.Observation
		var id, at, support, proofs string
		if err := rows.Scan(&id, &o.DeviceKey, &o.Rule, &o.Subject, &o.Policy, &o.Status, &at, &support, &proofs); err != nil {
			return nil, fmt.Errorf("environment: compare evaluations: %w", err)
		}
		if key != o.DeviceKey {
			flush()
			key = o.DeviceKey
		}
		if err := observationClocks(&o, at, support); err != nil {
			return nil, err
		}
		o.Evidence, err = DecodeProofs(proofs)
		if err != nil {
			return nil, err
		}
		if id == before {
			previous = append(previous, o)
		} else {
			current = append(current, o)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("environment: compare evaluations: %w", err)
	}
	flush()
	return counts, nil
}
