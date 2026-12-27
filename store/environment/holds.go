package environment

import (
	"context"
	"database/sql"
	"errors"
)

// ListHolds inspects explicit dependencies without initializing the hold table.
// Empty filter fields are unrestricted. Never expose private owners to MCP.
func ListHolds(ctx context.Context, path, name string, filter Hold, limit, offset int) ([]Hold, bool, error) {
	if limit < 1 || limit > 500 || offset < 0 || offset > 2147483647 {
		return nil, false, errors.New("environment: invalid holds page")
	}
	items := []Hold{}
	err := Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		if ok, err := tablePresent(ctx, db, "private_collection_holds"); err != nil || !ok {
			return err
		}
		rows, err := db.QueryContext(ctx, `SELECT collection_id,kind,owner FROM private_collection_holds
		 WHERE (?1='' OR collection_id=?1) AND (?2='' OR kind=?2) AND (?3='' OR owner=?3)
		 ORDER BY collection_id,kind,owner LIMIT ?4 OFFSET ?5`, filter.CollectionID, filter.Kind, filter.Owner, limit+1, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h Hold
			if err := rows.Scan(&h.CollectionID, &h.Kind, &h.Owner); err != nil {
				return err
			}
			items = append(items, h)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	return items[:min(len(items), limit)], len(items) > limit, nil
}
