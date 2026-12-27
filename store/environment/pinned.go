package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
)

// ErrReplayUnavailable indicates that a public projection has no original member for replay.
var ErrReplayUnavailable = errors.New("environment: private collection evidence unavailable")

// CollectionMembers loads verified captures and receipts from exactly one module and run.
// Selection uses each member's identity at acquisition time, including failed members.
// An unknown or foreign ID returns sql.ErrNoRows. A public-only copy cannot supply captures.
func CollectionMembers(ctx context.Context, path, module, collectionID string, selector device.Selector) ([]Member, error) {
	var members []Member
	err := Read(ctx, path, func(db *sql.DB) error {
		var private bool
		if err := db.QueryRowContext(ctx, "SELECT private FROM metadata, collections WHERE module=? AND collection_id=?", module, collectionID).Scan(&private); err != nil {
			return fmt.Errorf("environment: select pinned collection: %w", err)
		}
		if !private {
			return ErrReplayUnavailable
		}
		keys, err := selectedMemberKeys(ctx, db, collectionID, selector)
		if err != nil {
			return err
		}
		for _, key := range keys {
			m, err := loadMember(ctx, db, collectionID, key)
			if err != nil {
				return err
			}
			members = append(members, m)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return members, nil
}

func selectedMemberKeys(ctx context.Context, db *sql.DB, id string, selector device.Selector) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT m.device_key,p.device_json FROM members m
		LEFT JOIN private_members p USING(collection_id,device_key) WHERE m.collection_id=? ORDER BY m.device_key`, id)
	if err != nil {
		return nil, fmt.Errorf("environment: enumerate collection members: %w", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		var encoded []byte
		if err := rows.Scan(&key, &encoded); err != nil {
			return nil, fmt.Errorf("environment: read pinned identity: %w", err)
		}
		if encoded == nil {
			return nil, ErrReplayUnavailable
		}
		var d device.Device
		if err := json.Unmarshal(encoded, &d); err != nil {
			return nil, fmt.Errorf("environment: decode pinned identity: %w", err)
		}
		// A damaged identity must not disappear from a targeted read.
		if cache.DeviceKey(d, d.Labels["view"]) != key {
			return nil, integrityError("replay_identity_mismatch")
		}
		if selector.Match(d) {
			keys = append(keys, key)
		}
	}
	return keys, errors.Join(rows.Err())
}
