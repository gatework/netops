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
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return verifyCurrentIdentities(ctx, db, module, out)
	})
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// Check both clocks. Late publication can make the last attempt different
// from the newest observation. Only the selected headers need to be read,
// once per member, without scanning bodies or decoding historical receipts.
func verifyCurrentIdentities(ctx context.Context, db *sql.DB, module string, states []DimensionState) error {
	type member struct{ id, key string }
	conflicts := make(map[member]bool)
	conflict := func(id, key string) (bool, error) {
		ref := member{id: id, key: key}
		if value, ok := conflicts[ref]; ok {
			return value, nil
		}
		r, err := ReadReceipt(ctx, db, id, key)
		if err != nil {
			return false, err
		}
		value := r.IdentityConflict()
		conflicts[ref] = value
		return value, nil
	}
	for i := range states {
		s := &states[i]
		invalid, err := conflict(s.AttemptID, s.DeviceKey)
		if err != nil {
			return err
		}
		if invalid {
			s.Status = evidence.StatusFailed
			s.MemberFailure = failure.CodeDrifted
		}
		if s.CollectionID == "" {
			continue
		}
		rejected, err := conflict(s.CollectionID, s.DeviceKey)
		if err != nil {
			return err
		}
		if rejected {
			if err := previousObservation(ctx, db, module, s, conflict); err != nil {
				return err
			}
		}
		s.Fallback = s.CollectionID != "" && (!s.Status.Complete() ||
			s.Source == cache.SourceFallback || s.Source == cache.SourceUnavailable)
	}
	return ctx.Err()
}

// Only a rejected winner needs a second ranking. Keep the latest attempt even
// when a different member supplies the most recent trustworthy observation.
func previousObservation(ctx context.Context, db *sql.DB, module string, s *DimensionState,
	conflict func(string, string) (bool, error),
) error {
	const candidates = `SELECT v.collection_id,v.observed_at,v.source FROM coverage v
	JOIN collections c USING(collection_id) WHERE c.module=? AND v.device_key=? AND v.dimension=?
	AND v.collection_id<>? AND v.status='complete' AND v.source NOT IN ('fallback','unavailable')
	AND v.observed_at<>'' ORDER BY v.observed_at DESC,v.collection_id DESC`
	rows, err := db.QueryContext(ctx, candidates, module, s.DeviceKey, s.Dimension, s.CollectionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	type candidate struct {
		id, observed string
		source       cache.Source
	}
	var older []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.observed, &c.source); err != nil {
			return err
		}
		older = append(older, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	s.CollectionID, s.ObservedAt, s.ObservedSource = "", time.Time{}, ""
	for _, c := range older {
		rejected, err := conflict(c.id, s.DeviceKey)
		if err != nil {
			return err
		}
		if !rejected {
			s.CollectionID, s.ObservedSource = c.id, c.source
			s.ObservedAt, err = time.Parse(time.RFC3339Nano, c.observed)
			return err
		}
	}
	return nil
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
	return d, nil
}
