package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// DimensionState keeps the latest attempt separate from an earlier usable answer.
// The answer is a reference. Use PinnedMember to load verified command bodies.
type DimensionState struct {
	DeviceKey      string             `json:"device_key"`
	Dimension      evidence.Dimension `json:"dimension"`
	AttemptID      string             `json:"attempt_id"`
	AttemptAt      time.Time          `json:"attempt_at"`
	Status         evidence.Status    `json:"status"`
	Source         cache.Source       `json:"source"`
	MemberFailure  failure.Code       `json:"member_failure,omitempty"`
	ObservedSource cache.Source       `json:"observed_source,omitempty"`
	CollectionID   string             `json:"collection_id,omitempty"`
	ObservedAt     time.Time          `json:"observed_at,omitzero"`
	Fallback       bool               `json:"fallback"`
}

const currentDimensionsSQL = `WITH scoped AS (
 SELECT v.collection_id,v.device_key,v.dimension,v.observed_at,v.status,v.source,
 coalesce(nullif(c.finished_at,''),c.started_at) AS finished
 FROM coverage v JOIN collections c USING(collection_id)
 WHERE c.module=?1 AND v.status!='not_requested'
 AND (?2='null' OR v.device_key IN(SELECT value FROM json_each(?2)))
 AND (?3='null' OR v.dimension IN(SELECT value FROM json_each(?3)))
), ranked AS (
 SELECT *,row_number() OVER(PARTITION BY device_key,dimension ORDER BY finished DESC,collection_id DESC) AS latest,
 first_value(CASE WHEN usable THEN collection_id END) OVER(
 PARTITION BY device_key,dimension ORDER BY usable DESC,observed_at DESC,collection_id DESC) AS best_id
 FROM (SELECT *,status='complete' AND source NOT IN ('fallback','unavailable') AND observed_at<>'' AS usable FROM scoped)
), failures AS (
 SELECT m.collection_id,m.device_key,m.failure,coalesce(nullif(c.finished_at,''),c.started_at) AS finished,
 row_number() OVER(PARTITION BY m.device_key ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,m.collection_id DESC) AS n
 FROM members m JOIN collections c USING(collection_id)
 WHERE c.module=?1 AND m.failure<>''
 AND (?2='null' OR m.device_key IN(SELECT value FROM json_each(?2)))
 AND NOT EXISTS(SELECT 1 FROM coverage v WHERE v.collection_id=m.collection_id AND v.device_key=m.device_key)
)
SELECT a.device_key,a.dimension,a.collection_id,a.finished,a.status,a.source,
 coalesce(b.collection_id,''),coalesce(b.observed_at,''),coalesce(b.source,''),coalesce(f.collection_id,''),coalesce(f.finished,''),coalesce(f.failure,m.failure)
 FROM ranked a LEFT JOIN coverage b ON b.collection_id=a.best_id AND a.device_key=b.device_key AND a.dimension=b.dimension
 LEFT JOIN failures f ON a.device_key=f.device_key AND f.n=1 AND (f.finished,f.collection_id)>(a.finished,a.collection_id)
 JOIN members m ON m.collection_id=a.collection_id AND m.device_key=a.device_key
 WHERE a.latest=1
 UNION ALL
 SELECT f.device_key,'',f.collection_id,f.finished,'failed','unavailable','','','','','',f.failure
 FROM failures f WHERE f.n=1 AND ?3='null' AND NOT EXISTS(SELECT 1 FROM scoped s WHERE s.device_key=f.device_key)
 ORDER BY 1,2`

// CurrentDimensions returns metadata only, without defaulting an explicit empty
// selection to the fleet. A nil target or dimension slice is unrestricted.
func CurrentDimensions(ctx context.Context, path, name, module string, targets []device.Device, dims []evidence.Dimension) ([]DimensionState, error) {
	var keys []string
	if targets != nil {
		keys = make([]string, 0, len(targets))
		for _, d := range targets {
			keys = append(keys, cache.DeviceKey(d, d.Labels["view"]))
		}
	}
	return CurrentDimensionKeys(ctx, path, name, module, keys, dims)
}

// CurrentDimensionKeys filters archived device keys before ranking attempts.
// Like CurrentDimensions, only nil selects every key or dimension.
func CurrentDimensionKeys(ctx context.Context, path, name, module string, keys []string, dims []evidence.Dimension) ([]DimensionState, error) {
	rows, _, err := currentSelection(ctx, path, name, module, keys, dims, false)
	return rows, err
}

// CurrentSelection also counts selected members that have never supplied
// any requested dimension. Both results come from one database generation.
func CurrentSelection(ctx context.Context, path, name, module string, keys []string, dims []evidence.Dimension) ([]DimensionState, int, error) {
	return currentSelection(ctx, path, name, module, keys, dims, true)
}

func currentSelection(ctx context.Context, path, name, module string, keys []string, dims []evidence.Dimension, count bool) ([]DimensionState, int, error) {
	var total int
	out := []DimensionState{}
	if !validName.MatchString(module) || !validName.MatchString(name) {
		return nil, 0, errors.New("environment: invalid observation scope")
	}
	if keys != nil && len(keys) == 0 || dims != nil && len(dims) == 0 {
		return out, 0, ctx.Err()
	}
	selected, err := json.Marshal(keys)
	if err != nil {
		return nil, 0, err
	}
	dimensions, err := json.Marshal(dims)
	if err != nil {
		return nil, 0, err
	}
	err = Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		if count {
			const selectedMembers = `SELECT count(DISTINCT m.device_key)
 FROM members m JOIN collections c USING(collection_id)
 WHERE c.module=?1 AND (?2='null' OR m.device_key IN(SELECT value FROM json_each(?2)))`
			if err := db.QueryRowContext(ctx, selectedMembers, module, string(selected)).Scan(&total); err != nil {
				return err
			}
		}
		rows, err := db.QueryContext(ctx, currentDimensionsSQL, module, string(selected), string(dimensions))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDimension(rows)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func scanDimension(rows *sql.Rows) (DimensionState, error) {
	var err error
	var d DimensionState
	var attempted, observed, failedID, failedAt string
	if err := rows.Scan(&d.DeviceKey, &d.Dimension, &d.AttemptID, &attempted, &d.Status, &d.Source, &d.CollectionID, &observed, &d.ObservedSource, &failedID, &failedAt, &d.MemberFailure); err != nil {
		return DimensionState{}, err
	}
	if d.MemberFailure != "" && !d.MemberFailure.Valid() {
		return DimensionState{}, integrityError("invalid_failure")
	}
	if failedID != "" {
		d.AttemptID, attempted, d.Status, d.Source = failedID, failedAt, evidence.StatusFailed, cache.SourceUnavailable
	}
	if attempted != "" {
		d.AttemptAt, err = time.Parse(time.RFC3339Nano, attempted)
		if err != nil {
			return DimensionState{}, err
		}
	}
	if observed != "" {
		d.ObservedAt, err = time.Parse(time.RFC3339Nano, observed)
		if err != nil {
			return DimensionState{}, err
		}
	}
	d.Fallback = d.CollectionID != "" && (!d.Status.Complete() || d.Source == cache.SourceFallback || d.Source == cache.SourceUnavailable)
	return d, nil
}
