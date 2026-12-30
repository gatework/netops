package environment

import (
	"context"
	"database/sql"
	"time"

	"github.com/gatework/netops/v2/device"
)

// DeviceRunsSince returns IDs of authorized recent runs for one exact device,
// newest acquisition first. Consumers must still verify each projection and
// enforce its own observation window. No bodies are loaded here.
func DeviceRunsSince(ctx context.Context, path string, ref CollectionRef, key string, since time.Time, allow func(device.Device) bool) ([]string, error) {
	if key == "" || since.IsZero() || ref.ID != "" || allow == nil {
		return nil, ErrReplayUnavailable
	}
	var out []string
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		const query = `SELECT c.collection_id,` + headerColumns + `
 FROM members m JOIN collections c USING(collection_id)
 LEFT JOIN private_members p USING(collection_id,device_key)
 WHERE m.device_key=? AND c.module=? AND c.started_at>=?
 ORDER BY c.started_at DESC,c.collection_id DESC`
		rows, err := db.QueryContext(ctx, query, key, ref.Module, utc(since))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var h memberHeader
			if err := rows.Scan(append([]any{&id}, h.columns()...)...); err != nil {
				return err
			}
			d, _, _, err := h.summary(id, key)
			if err != nil {
				return err
			}
			if allow(d) {
				out = append(out, id)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
