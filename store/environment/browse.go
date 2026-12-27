package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// BatchSummary is public metadata about an immutable run. Failure counts
// include selected devices with no usable acquisition.
type BatchSummary struct {
	ID       string `json:"collection_id"`
	Started  string `json:"started_at"`
	Finished string `json:"finished_at"`
	Members  int    `json:"members"`
	Failed   int    `json:"failed"`
}

// MemberSummary excludes credentials, labels, command text and bodies.
type MemberSummary struct {
	Key          string       `json:"device_key"`
	DeviceID     string       `json:"device_id"`
	Platform     string       `json:"platform"`
	Source       cache.Source `json:"source"`
	Failure      failure.Code `json:"failure,omitempty"`
	Observations int          `json:"observations"`
}

func privateScope(ctx context.Context, db *sql.DB, ref CollectionRef) error {
	if err := checkPrivate(ctx, db, ref.Environment); err != nil {
		return err
	}
	if ref.Module == "" {
		return ErrReplayUnavailable
	}
	if ref.ID == "" {
		return nil
	}
	var ok bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM collections WHERE module=? AND collection_id=?)", ref.Module, ref.ID).Scan(&ok); err != nil {
		return fmt.Errorf("environment: verify scope: %w", err)
	}
	if !ok {
		return ErrReplayUnavailable
	}
	return nil
}

// ListBatches returns runs newest first, strictly after the optional cursor
// ref.ID in that ordering. Later commits cannot shift a page offset.
func ListBatches(ctx context.Context, path string, ref CollectionRef, limit int) ([]BatchSummary, error) {
	if limit < 1 || limit > 101 {
		return nil, errors.New("environment: invalid batch limit")
	}
	out := make([]BatchSummary, 0, limit)
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx, `SELECT collection_id,started_at,finished_at,
    (SELECT count(*) FROM members m WHERE m.collection_id=c.collection_id),
    (SELECT count(*) FROM members m WHERE m.collection_id=c.collection_id AND failure<>'')
   FROM collections c WHERE module=? AND (?='' OR
   (coalesce(nullif(finished_at,''),started_at),collection_id) <
   (SELECT coalesce(nullif(finished_at,''),started_at),collection_id FROM collections WHERE collection_id=?))
   ORDER BY coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC LIMIT ?`, ref.Module, ref.ID, ref.ID, limit)
		if err != nil {
			return fmt.Errorf("environment: list batches: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var b BatchSummary
			if err := rows.Scan(&b.ID, &b.Started, &b.Finished, &b.Members, &b.Failed); err != nil {
				return fmt.Errorf("environment: read batch: %w", err)
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListMembers uses historical inventory for the selected run. Never join
// current device fields onto an older acquisition.
func ListMembers(ctx context.Context, path string, ref CollectionRef, offset, limit int) ([]MemberSummary, error) {
	if ref.ID == "" || offset < 0 || limit < 1 || limit > 101 {
		return nil, errors.New("environment: invalid member page")
	}
	out := make([]MemberSummary, 0, limit)
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx, `SELECT m.device_key,p.device_json,m.source,m.failure,
   (SELECT count(*) FROM observations o WHERE o.collection_id=m.collection_id AND o.device_key=m.device_key)
   FROM members m LEFT JOIN private_members p USING(collection_id,device_key)
   WHERE m.collection_id=? ORDER BY m.device_key LIMIT ? OFFSET ?`, ref.ID, limit, offset)
		if err != nil {
			return fmt.Errorf("environment: list members: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var m MemberSummary
			var raw []byte
			var d device.Device
			if err := rows.Scan(&m.Key, &raw, &m.Source, &m.Failure, &m.Observations); err != nil {
				return fmt.Errorf("environment: read member: %w", err)
			}
			if json.Unmarshal(raw, &d) != nil || cache.DeviceKey(d, d.Labels["view"]) != m.Key || m.Failure != "" && !m.Failure.Valid() {
				return errors.New("environment: invalid member metadata")
			}
			if !m.Source.Available() {
				m.Source = cache.SourceUnavailable
			}
			m.DeviceID, m.Platform = d.ID, d.Platform
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// VerifiedMember contains command receipts aligned with the private outputs.
// Consume the pair as read-only data for the lifetime of one projection.
type VerifiedMember struct {
	Member
	Proofs []cache.CommandReceipt
}

// PinnedMember verifies the environment, producer, batch and device in the
// same generation. A missing member never falls back to a prior success.
func PinnedMember(ctx context.Context, path string, ref CollectionRef, key string) (VerifiedMember, error) {
	if ref.ID == "" || key == "" {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	var m VerifiedMember
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		var err error
		m, err = loadVerifiedMember(ctx, db, ref.ID, key)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrReplayUnavailable
		}
		return err
	})
	if err != nil {
		return VerifiedMember{}, err
	}
	return m, nil
}

// ListScopedBatches counts only authorized historical members, before applying
// the page limit. A cursor must refer to a batch visible to the same filter.
// The query never reads command bodies or joins against today's inventory.
func ListScopedBatches(ctx context.Context, path string, ref CollectionRef, limit int, allow func(device.Device) bool) ([]BatchSummary, error) {
	if allow == nil || limit < 1 || limit > 101 {
		return nil, ErrReplayUnavailable
	}
	out := make([]BatchSummary, 0, limit)
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx, `SELECT c.collection_id, c.started_at, c.finished_at, m.device_key, m.failure, p.device_json
 FROM collections c JOIN members m USING(collection_id)
 JOIN private_members p USING(collection_id,device_key)
 WHERE c.module=? AND (?='' OR (coalesce(nullif(c.finished_at,''),c.started_at),c.collection_id) <=
 (SELECT coalesce(nullif(finished_at,''),started_at),collection_id FROM collections WHERE collection_id=?))
 ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC`, ref.Module, ref.ID, ref.ID)
		if err != nil {
			return fmt.Errorf("environment: list scoped batches: %w", err)
		}
		defer rows.Close()
		return readScopedBatches(rows, ref.ID, limit, allow, &out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func readScopedBatches(rows *sql.Rows, before string, limit int, allow func(device.Device) bool, out *[]BatchSummary) error {
	cursor := before
	for rows.Next() {
		var row BatchSummary
		var key string
		var code failure.Code
		var raw []byte
		if err := rows.Scan(&row.ID, &row.Started, &row.Finished, &key, &code, &raw); err != nil {
			return err
		}
		if cursor != "" && row.ID != cursor {
			return ErrReplayUnavailable
		}
		if len(*out) == limit && (*out)[len(*out)-1].ID != row.ID {
			break
		}
		var d device.Device
		if json.Unmarshal(raw, &d) != nil || cache.DeviceKey(d, d.Labels["view"]) != key || code != "" && !code.Valid() {
			return ErrReplayUnavailable
		}
		if !allow(d) {
			continue
		}
		if row.ID == before {
			cursor = ""
			continue
		}
		if len(*out) == 0 || (*out)[len(*out)-1].ID != row.ID {
			*out = append(*out, row)
		}
		last := &(*out)[len(*out)-1]
		last.Members++
		if code != "" {
			last.Failed++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if cursor != "" {
		return ErrReplayUnavailable
	}
	return nil
}
