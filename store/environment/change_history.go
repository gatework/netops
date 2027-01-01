package environment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ChangeEntry locates a receipt. State is an index hint only. A consumer must
// check the owning module's durable journal before declaring a change verified.
type ChangeEntry struct {
	Attempt
	PlanID string
}

// ChangeHistory returns recent attempt references for one private environment.
// A plan ID is optional. No database is created when no state exists.
func ChangeHistory(ctx context.Context, root, name, module, plan string, limit int) ([]ChangeEntry, error) {
	if limit < 1 || limit > 1001 {
		return nil, errors.New("environment: invalid change history query")
	}
	var entries []ChangeEntry
	err := visitChanges(ctx, root, name, module, plan, limit, func(e ChangeEntry) error {
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// VisitChangeHistory visits every attempt indexed for this module and optional
// plan, in plan and attempt ID order. ObservedAt dates the index update, not the
// underlying receipt. Discard the projection on error, including a concurrent
// change to the read generation. No database is created.
func VisitChangeHistory(ctx context.Context, root, name, module, plan string, visit func(ChangeEntry) error) error {
	return visitChanges(ctx, root, name, module, plan, 0, visit)
}

func visitChanges(ctx context.Context, root, name, module, plan string, limit int, visit func(ChangeEntry) error) error {
	if module == "" || visit == nil {
		return errors.New("environment: invalid change history query")
	}
	path, err := Path(root, name)
	if err != nil {
		return err
	}
	return Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		query := `SELECT a.plan_id, a.attempt_id, a.status, a.observed_at
FROM v1_attempts a JOIN v1_plans p USING(plan_id)
WHERE p.module=? AND (?='' OR a.plan_id=?)`
		args := []any{module, plan, plan}
		if limit == 0 {
			query += " ORDER BY a.plan_id, a.attempt_id"
		} else {
			query += " ORDER BY a.observed_at DESC, a.attempt_id LIMIT ?"
			args = append(args, limit)
		}
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("environment: list changes: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var e ChangeEntry
			var stamp string
			if err := rows.Scan(&e.PlanID, &e.ID, &e.Status, &stamp); err != nil {
				return fmt.Errorf("environment: change entry: %w", err)
			}
			if stamp != "" {
				e.ObservedAt, err = time.Parse(time.RFC3339Nano, stamp)
				if err != nil {
					return fmt.Errorf("environment: change time: %w", err)
				}
			}
			if err := visit(e); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}
