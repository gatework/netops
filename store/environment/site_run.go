package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gatework/netops/v2/device"
)

// SelectSiteRun selects a single acquisition covering all requested sites
// inside a private Read. A fixed ID never falls back to another acquisition.
// Only the selected identity headers are verified. No device bodies are read.
func SelectSiteRun(ctx context.Context, db *sql.DB, module, id string, sites []string, allow func(device.Device) bool) (Run, error) {
	if len(sites) == 0 || slices.Contains(sites, "") || allow == nil {
		return Run{}, ErrReplayUnavailable
	}
	encoded, err := json.Marshal(sites)
	if err != nil {
		return Run{}, err
	}
	// Filter unrelated sites before materializing receipts. Never rely on
	// today's site for an older batch. A match must pass header verification
	// and the caller's historical device filter in the same generation.
	const query = `SELECT c.collection_id,m.device_key,` + headerColumns + `
 FROM collections c CROSS JOIN members m ON m.collection_id=c.collection_id
 JOIN private_members p USING(collection_id,device_key)
 WHERE c.module=? AND (?='' OR c.collection_id=?)
 AND json_extract(p.device_json,'$.site') IN (SELECT value FROM json_each(?))
 ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC`
	rows, err := db.QueryContext(ctx, query, module, id, id, string(encoded))
	if err != nil {
		return Run{}, err
	}
	defer rows.Close()
	match, err := firstSiteRun(rows, sites, allow)
	if err != nil || match == "" {
		return Run{}, err
	}
	if err := rows.Close(); err != nil {
		return Run{}, err
	}
	return SelectRun(ctx, db, module, match, device.Selector{})
}

func firstSiteRun(rows *sql.Rows, sites []string, allow func(device.Device) bool) (string, error) {
	var previous string
	found := map[string]bool{}
	for rows.Next() {
		var id, key string
		var h memberHeader
		if err := rows.Scan(append([]any{&id, &key}, h.columns()...)...); err != nil {
			return "", err
		}
		if id != previous {
			clear(found)
			previous = id
		}
		d, _, _, err := h.summary(id, key)
		if err != nil {
			return "", err
		}
		if !allow(d) {
			continue
		}
		found[d.Site] = true
		if !slices.ContainsFunc(sites, func(s string) bool { return !found[s] }) {
			return id, nil
		}
	}
	return "", rows.Err()
}
