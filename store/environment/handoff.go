package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/evidence"
)

// CollectionRef identifies one immutable producer run inside a private environment.
// It is never resolved through a most-recent collection or a filesystem export.
type CollectionRef struct {
	Environment string `json:"environment"`
	Module      string `json:"module"`
	ID          string `json:"collection_id"`
}

// A projection is private to the authorized environment. It contains the
// producer's versioned domain facts and cannot be exported as a public view.
const projectionTable = `CREATE TABLE IF NOT EXISTS private_handoffs (
    collection_id TEXT NOT NULL,
    device_key TEXT NOT NULL,
    payload BLOB NOT NULL,
    digest TEXT NOT NULL,
    PRIMARY KEY(collection_id, device_key),
    FOREIGN KEY(collection_id, device_key) REFERENCES members
) WITHOUT ROWID`

func projectionDigest(ref CollectionRef, key string, receipt, payload []byte) evidence.Digest {
	return evidence.NewHasher("netops/collection-projection/v1").
		String("environment", ref.Environment).
		String("module", ref.Module).
		String("collection", ref.ID).
		String("identity", key).
		String("receipt", string(evidence.DigestOf(receipt))).
		String("projection", string(evidence.DigestOf(payload))).Sum()
}

func saveProjection(ctx context.Context, tx *sql.Tx, c Collection, key string, receipt, payload []byte) error {
	if !json.Valid(payload) {
		return errors.New("environment: invalid private projection")
	}
	ref := CollectionRef{Module: c.Module, ID: c.ID}
	if err := tx.QueryRowContext(ctx, "SELECT environment FROM metadata WHERE private=1").Scan(&ref.Environment); err != nil {
		return fmt.Errorf("environment: projection identity: %w", err)
	}
	if err := exec(ctx, tx, projectionTable); err != nil {
		return err
	}
	return exec(ctx, tx, "INSERT INTO private_handoffs VALUES(?,?,?,?)", c.ID, key, payload, projectionDigest(ref, key, receipt, payload))
}

// HandoffKeys lists immutable identities without opening the associated command
// bodies. The consumer must intersect the result with its authorized selection.
func HandoffKeys(ctx context.Context, path string, ref CollectionRef) ([]string, error) {
	var keys []string
	err := Read(ctx, path, func(db *sql.DB) error {
		rows, err := db.QueryContext(ctx, `SELECT device_key FROM members JOIN collections USING(collection_id)
            CROSS JOIN metadata WHERE environment=? AND private=1 AND module=? AND collection_id=? ORDER BY device_key`, ref.Environment, ref.Module, ref.ID)
		if err != nil {
			return fmt.Errorf("environment: handoff members: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return fmt.Errorf("environment: handoff identity: %w", err)
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("environment: enumerate handoff: %w", err)
		}
		if len(keys) == 0 {
			return ErrReplayUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// LoadHandoff checks ownership, receipt, command integrity and the private
// projection together in a stable SQLite generation. A failed member may have
// an empty projection. A consumer interprets only a schema it understands.
func LoadHandoff(ctx context.Context, path string, ref CollectionRef, key string) (Member, error) {
	var m Member
	err := Read(ctx, path, func(db *sql.DB) error {
		var receipt, payload []byte
		var digest string
		err := db.QueryRowContext(ctx, `SELECT p.receipt_json,h.payload,h.digest FROM collections
             JOIN private_members p USING(collection_id)
             JOIN private_handoffs h USING(collection_id,device_key) CROSS JOIN metadata
             WHERE environment=? AND private=1 AND module=? AND collection_id=? AND device_key=?`,
			ref.Environment, ref.Module, ref.ID, key).Scan(&receipt, &payload, &digest)
		if err != nil {
			return fmt.Errorf("environment: projection: %w", err)
		}
		if string(projectionDigest(ref, key, receipt, payload)) != digest {
			return integrityError("projection_integrity_mismatch")
		}
		v, err := loadVerifiedMember(ctx, db, ref.ID, key)
		if err != nil {
			return err
		}
		m = v.Member
		m.Projection = payload
		return nil
	})
	if err != nil {
		return Member{}, err
	}
	return m, nil
}
