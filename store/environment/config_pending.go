package environment

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gatework/netops/v2/evidence"
)

// The private v3 tables deliberately depend on members. A v2 writer sees
// neither a v2 index nor a known dependency and cannot re-index or retire it.
const pendingDDL = holdsSQL + `
CREATE TABLE private_config_pending_v3(
 collection_id TEXT NOT NULL, device_key TEXT NOT NULL, observed_at TEXT NOT NULL,
 normalized TEXT NOT NULL, rule TEXT NOT NULL, cmd TEXT NOT NULL,
 reason TEXT NOT NULL CHECK(reason='retired_gap'), owner TEXT NOT NULL UNIQUE,
 left_collection TEXT NOT NULL, left_version TEXT NOT NULL, left_first TEXT NOT NULL,
 right_collection TEXT NOT NULL, right_version TEXT NOT NULL, right_first TEXT NOT NULL,
 PRIMARY KEY(collection_id,device_key),
 FOREIGN KEY(collection_id,device_key) REFERENCES members,
 FOREIGN KEY(left_collection,device_key) REFERENCES private_config_samples_v3(collection_id,device_key),
 FOREIGN KEY(right_collection,device_key) REFERENCES private_config_samples_v3(collection_id,device_key)
) WITHOUT ROWID;
CREATE INDEX private_pending_left ON private_config_pending_v3(left_collection,device_key);
CREATE INDEX private_pending_right ON private_config_pending_v3(right_collection,device_key);
`

const pendingKind = "configuration_pending"

type versionEdge struct {
	collection, version, first string
}

func (s *configSample) deferConfirmation(ctx context.Context, tx *sql.Tx, key, id string, left, right versionEdge) error {
	owner := configVersionID(key, id)
	if err := exec(ctx, tx, `INSERT INTO private_config_pending_v3 VALUES(?,?,?,?,?,?,'retired_gap',?,?,?,?,?,?,?)`,
		id, key, s.stamp, s.normalized, s.rule, s.command, owner,
		left.collection, left.version, left.first, right.collection, right.version, right.first); err != nil {
		return err
	}
	for _, collection := range []string{id, left.collection, right.collection} {
		if err := exec(ctx, tx, "INSERT INTO private_collection_holds VALUES(?,?,?)", collection, pendingKind, owner); err != nil {
			return err
		}
	}
	return nil
}

// Validate both directions. An orphaned internal hold is as suspicious as a
// missing hold. Evidence for a deferred observation is checked during replay.
func verifyPending(ctx context.Context, q querier) error {
	var invalid bool
	err := q.QueryRowContext(ctx, `WITH expected(collection_id,owner) AS (
 SELECT collection_id,owner FROM private_config_pending_v3 UNION ALL
 SELECT left_collection,owner FROM private_config_pending_v3 UNION ALL
 SELECT right_collection,owner FROM private_config_pending_v3
 ), actual AS (SELECT collection_id,owner FROM private_collection_holds WHERE kind=?)
 SELECT EXISTS(SELECT * FROM expected EXCEPT SELECT * FROM actual)
 OR EXISTS(SELECT * FROM actual EXCEPT SELECT * FROM expected)
 OR EXISTS(SELECT 1 FROM private_config_pending_v3 p
 LEFT JOIN private_config_samples_v3 l ON l.collection_id=p.left_collection AND l.device_key=p.device_key
 LEFT JOIN private_config_samples_v3 r ON r.collection_id=p.right_collection AND r.device_key=p.device_key
 WHERE l.version_id IS NOT p.left_version OR r.version_id IS NOT p.right_version OR p.left_version=p.right_version
 OR l.first_at<>p.left_first OR r.first_at<>p.right_first
 OR (l.observed_at,l.collection_id)>=(p.observed_at,p.collection_id)
 OR (r.observed_at,r.collection_id)<=(p.observed_at,p.collection_id)
 OR p.observed_at>p.right_first
 OR l.normalized<>p.normalized OR r.normalized<>p.normalized OR l.rule<>p.rule OR r.rule<>p.rule
 OR EXISTS(SELECT 1 FROM private_config_samples_v3 s WHERE s.collection_id=p.collection_id AND s.device_key=p.device_key))`, pendingKind).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return integrityError("invalid_pending_configuration")
	}
	return nil
}

// PendingConfiguration contains identifiers only. It is never a new version.
type PendingConfiguration struct {
	DeviceKey       string `json:"device_key"`
	Collection      string `json:"collection_id"`
	Observed        string `json:"observed_at"`
	Reason          string `json:"reason"`
	LeftCollection  string `json:"left_collection_id"`
	LeftVersion     string `json:"left_version_id"`
	LeftFirst       string `json:"left_first_observed_at"`
	RightCollection string `json:"right_collection_id"`
	RightVersion    string `json:"right_version_id"`
	RightFirst      string `json:"right_first_observed_at"`
}

// PendingPage counts each protected collection once, across all pages. Logical
// bytes include mixed evidence and can exceed the physical bytes of the bodies.
type PendingPage struct {
	Environment string                 `json:"environment"`
	Rows        []PendingConfiguration `json:"rows"`
	HasMore     bool                   `json:"has_more"`
	Total       int                    `json:"total"`
	Protected   int                    `json:"protected_collections"`
	Bytes       int64                  `json:"logical_bytes"`
}

// PendingConfigurations lists ambiguous observations for private operator review.
func PendingConfigurations(ctx context.Context, path, name string, limit, offset int) (PendingPage, error) {
	if limit < 1 || limit > 500 || offset < 0 || offset > 2147483647 {
		return PendingPage{}, errors.New("environment: invalid pending page")
	}
	out := PendingPage{Environment: name, Rows: []PendingConfiguration{}}
	err := Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		if err := requireConfigIndex(ctx, db); err != nil {
			return err
		}
		if err := verifyPending(ctx, db); err != nil {
			return err
		}
		if err := db.QueryRowContext(ctx, `WITH held AS (SELECT DISTINCT collection_id FROM private_collection_holds WHERE kind=?)
  SELECT (SELECT count(*) FROM private_config_pending_v3), (SELECT count(*) FROM held),
  (SELECT coalesce(sum(bytes),0) FROM observations JOIN held USING(collection_id))`, pendingKind).Scan(&out.Total, &out.Protected, &out.Bytes); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx, `SELECT device_key,collection_id,observed_at,reason,left_collection,left_version,left_first,
  right_collection,right_version,right_first FROM private_config_pending_v3 ORDER BY collection_id,device_key LIMIT ? OFFSET ?`, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r PendingConfiguration
			if err := rows.Scan(&r.DeviceKey, &r.Collection, &r.Observed, &r.Reason, &r.LeftCollection, &r.LeftVersion, &r.LeftFirst, &r.RightCollection, &r.RightVersion, &r.RightFirst); err != nil {
				return err
			}
			out.Rows = append(out.Rows, r)
		}
		return rows.Err()
	})
	if err != nil {
		return PendingPage{}, err
	}
	out.HasMore = offset+len(out.Rows) < out.Total
	return out, nil
}

func hashProtections(ctx context.Context, q historyReader, h *evidence.Hasher) error {
	const holds = `SELECT json_array(collection_id,kind,owner) FROM private_collection_holds ORDER BY collection_id,kind,owner`
	const pending = `SELECT json_array(p.collection_id,p.device_key,p.observed_at,p.normalized,p.rule,p.cmd,p.reason,p.owner,
 p.left_collection,p.left_version,p.left_first,p.right_collection,p.right_version,p.right_first,
 m.digest,l.digest,r.digest) FROM private_config_pending_v3 p
 JOIN collection_hash m ON m.collection_id=p.collection_id JOIN collection_hash l ON l.collection_id=p.left_collection
 JOIN collection_hash r ON r.collection_id=p.right_collection ORDER BY p.collection_id,p.device_key`
	for _, row := range []struct{ table, query string }{{"private_collection_holds", holds}, {"private_config_pending_v3", pending}} {
		ok, err := tablePresent(ctx, q, row.table)
		if err != nil {
			return err
		}
		h.String("protections", row.table)
		if ok {
			if err = hashOrderedRows(ctx, q, h, row.table, row.query); err != nil {
				return err
			}
		}
	}
	return nil
}
