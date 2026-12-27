package environment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/evidence"
)

// RegisterHistoryView binds a private producer's archival view to its DDL.
// Expose collection_id, a deterministic non-null TEXT record for every
// non-rebuildable row, and valid (1 for consistent records). An integrity-only
// view may expose just discrepancies with valid=0. The view is never exported
// publicly. Register it in the transaction installing the private tables.
func RegisterHistoryView(ctx context.Context, tx *sql.Tx, name string) error {
	if !validName.MatchString(name) {
		return errors.New("environment: invalid history view")
	}
	if err := exec(ctx, tx, "CREATE TABLE IF NOT EXISTS private_history_views(name TEXT PRIMARY KEY, ddl TEXT NOT NULL) WITHOUT ROWID"); err != nil {
		return err
	}
	if err := exec(ctx, tx, `INSERT INTO private_history_views SELECT name,sql FROM sqlite_schema WHERE type='view' AND name=? ON CONFLICT(name) DO NOTHING`, name); err != nil {
		return err
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM private_history_views h JOIN sqlite_schema s ON s.name=h.name AND s.sql=h.ddl WHERE s.type='view' AND h.name=?)`, name).Scan(&ok); err != nil {
		return fmt.Errorf("environment: register history view: %w", err)
	}
	if !ok {
		return integrityError("invalid_history_view")
	}
	return nil
}

func historyViews(ctx context.Context, q historyReader) ([]string, error) {
	ok, err := tablePresent(ctx, q, "private_history_views")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT h.name,s.sql IS h.ddl FROM private_history_views h
 LEFT JOIN sqlite_schema s ON s.type='view' AND s.name=h.name ORDER BY h.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name, &ok); err != nil {
			return nil, err
		}
		if !ok || !validName.MatchString(name) {
			return nil, integrityError("invalid_history_view")
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func verifyHistoryViews(ctx context.Context, q historyReader) error {
	names, err := historyViews(ctx, q)
	if err != nil {
		return err
	}
	for _, name := range names {
		var invalid bool
		stmt := `SELECT EXISTS(SELECT 1 FROM "` + name + `" WHERE valid IS NOT 1 OR typeof(record)<>'text' OR collection_id IS NULL)`
		if err := q.QueryRowContext(ctx, stmt).Scan(&invalid); err != nil {
			return fmt.Errorf("environment: verify history view: %w", err)
		}
		if invalid {
			return integrityError("history_index_mismatch")
		}
	}
	return nil
}

func hashHistoryViews(ctx context.Context, q historyReader, h *evidence.Hasher, ids string) error {
	names, err := historyViews(ctx, q)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := hashHistoryView(ctx, q, h, ids, name); err != nil {
			return err
		}
	}
	return nil
}

func hashHistoryView(ctx context.Context, q historyReader, h *evidence.Hasher, ids, name string) error {
	stmt := `SELECT collection_id,record,valid IS 1 FROM "` + name + `"
 WHERE collection_id IN (SELECT value FROM json_each(?)) ORDER BY collection_id,record`
	rows, err := q.QueryContext(ctx, stmt, ids)
	if err != nil {
		return fmt.Errorf("environment: archive receipts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, record string
		var valid bool
		if err := rows.Scan(&id, &record, &valid); err != nil {
			return fmt.Errorf("environment: archive receipt: %w", err)
		}
		if !valid {
			return integrityError("history_index_mismatch")
		}
		h.String("history_view", name).String("collection", id).String("record", record)
	}
	return rows.Err()
}
