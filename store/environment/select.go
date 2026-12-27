package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gatework/netops/v2/device"
)

// Run identifies an indivisible acquisition, including unsuccessful members.
type Run struct {
	Module   string    `json:"module"`
	ID       string    `json:"collection_id"`
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at"`
}

// SelectRun picks one run for a module inside a Read callback. An explicit
// ID never falls back to another batch. Zero Run means no matching collection.
// A selector limits which runs qualify. Callers still filter individual members.
func SelectRun(ctx context.Context, db *sql.DB, module, id string, sel device.Selector) (Run, error) {
	// Fixed IDs are always handed to the domain, even when no member matches.
	// Without selectors use the covering collection index without decoding inventory.
	query := `SELECT collection_id,started_at,finished_at,NULL FROM v1_collections
        WHERE module=? AND (?='' OR collection_id=?) ORDER BY coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC LIMIT 1`
	if !sel.Empty() && id == "" {
		query = `SELECT c.collection_id,c.started_at,c.finished_at,coalesce(p.device_json,
            CASE WHEN NOT EXISTS (SELECT 1 FROM v1_members n JOIN v1_collections nc USING(collection_id)
                WHERE n.device_key=m.device_key AND n.collection_id<>m.collection_id AND
                coalesce(nullif(nc.finished_at,''),nc.started_at)>=coalesce(nullif(c.finished_at,''),c.started_at))
            THEN json_object('id',d.device_id,'mgmt',d.management_address,'name',d.name,'platform',d.platform,
                'site',d.site,'role',d.role,'vendor',d.vendor,'model',d.model,'labels',json(d.labels)) END)
            FROM v1_collections c JOIN v1_members m USING(collection_id) JOIN v1_devices d USING(device_key)
            LEFT JOIN private_members p USING(collection_id,device_key)
            WHERE c.module=? AND (?='' OR c.collection_id=?) ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC,m.device_key`
	}
	rows, err := db.QueryContext(ctx, query, module, id, id)
	if err != nil {
		return Run{}, fmt.Errorf("environment: read collections: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		ref := Run{Module: module}
		var at, end string
		var identity []byte
		if err := rows.Scan(&ref.ID, &at, &end, &identity); err != nil {
			return ref, fmt.Errorf("environment: read collection: %w", err)
		}
		if !sel.Empty() && id == "" {
			if identity == nil {
				continue
			}
			var d device.Device
			if err := json.Unmarshal(identity, &d); err != nil {
				return ref, fmt.Errorf("environment: decode member: %w", err)
			}
			if !sel.Match(d) {
				continue
			}
		}
		if at != "" {
			ref.Started, err = time.Parse(time.RFC3339Nano, at)
		}
		if err == nil && end != "" {
			ref.Finished, err = time.Parse(time.RFC3339Nano, end)
		}
		if err != nil {
			return ref, fmt.Errorf("environment: read collection time: %w", err)
		}
		return ref, nil
	}
	return Run{}, rows.Err()
}
