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

// Use the same coverage eligibility on current reads, conflict recovery and
// daily rotation. Identity still requires verification of the private header.
const usableCoverage = `v.status='complete' AND v.observed_at<>'' AND v.source NOT IN ('fallback','unavailable')`

// Empty receipts and receipts containing only unrequested placeholders
// describe a member-wide failure. They do not create a fictitious dimension.
const unscopedFailure = `m.failure<>'' AND NOT EXISTS(
 SELECT 1 FROM coverage v WHERE v.collection_id=m.collection_id AND v.device_key=m.device_key AND v.status<>'not_requested')`

const currentDimensionsSQL = `WITH scoped AS (
 SELECT v.collection_id,v.device_key,v.dimension,v.observed_at,v.status,v.source, ` + usableCoverage + ` AS usable,
 coalesce(nullif(c.finished_at,''),c.started_at) AS finished
 FROM coverage v JOIN collections c USING(collection_id)
 WHERE c.module=?1 AND v.status!='not_requested'
 AND (?2='null' OR v.device_key IN(SELECT value FROM json_each(?2)))
 AND (?3='null' OR v.dimension IN(SELECT value FROM json_each(?3)))
), ranked AS (
 SELECT *,row_number() OVER(PARTITION BY device_key,dimension ORDER BY finished DESC,collection_id DESC) AS latest,
 first_value(CASE WHEN usable THEN collection_id END) OVER(
 PARTITION BY device_key,dimension ORDER BY usable DESC,observed_at DESC,collection_id DESC) AS best_id
 FROM scoped
), failures AS (
 SELECT m.collection_id,m.device_key,m.failure,coalesce(nullif(c.finished_at,''),c.started_at) AS finished,
 row_number() OVER(PARTITION BY m.device_key ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,m.collection_id DESC) AS n
 FROM members m JOIN collections c USING(collection_id)
 WHERE c.module=?1 AND ` + unscopedFailure + `
 AND (?2='null' OR m.device_key IN(SELECT value FROM json_each(?2)))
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
// from the newest observation. Verify each selected receipt once, in batches.
func verifyCurrentIdentities(ctx context.Context, db historyReader, module string, states []DimensionState) error {
	refs := make([]MemberRef, 0, 2*len(states))
	for _, s := range states {
		refs = append(refs, MemberRef{s.AttemptID, s.DeviceKey})
		if s.CollectionID != "" {
			refs = append(refs, MemberRef{s.CollectionID, s.DeviceKey})
		}
	}
	conflicts := make(map[MemberRef]bool)
	fallbacks := make(map[coverageRef]bool)
	err := visitSelectedReceipts(ctx, db, refs, func(ref MemberRef, r *cache.Receipt) {
		if r.IdentityConflict() {
			conflicts[ref] = true
			return
		}
		for _, d := range r.Dimensions {
			if d.HasFallback() {
				fallbacks[coverageRef{ref, d.Dimension}] = true
			}
		}
	})
	if err != nil {
		return err
	}
	missing := make(map[dimensionRef]*DimensionState)
	for i := range states {
		s := &states[i]
		attempt := MemberRef{s.AttemptID, s.DeviceKey}
		answer := MemberRef{s.CollectionID, s.DeviceKey}
		if conflicts[attempt] {
			s.Status = evidence.StatusFailed
			s.MemberFailure = failure.CodeDrifted
		} else if fallbacks[coverageRef{attempt, s.Dimension}] {
			s.Source = cache.SourceFallback
		}
		if conflicts[answer] || fallbacks[coverageRef{answer, s.Dimension}] {
			missing[dimensionRef{s.DeviceKey, s.Dimension}] = s
			s.CollectionID, s.ObservedAt, s.ObservedSource = "", time.Time{}, ""
		}
	}
	if len(missing) > 0 {
		if err := previousObservations(ctx, db, module, missing); err != nil {
			return err
		}
	}
	for i := range states {
		s := &states[i]
		s.Fallback = s.CollectionID != "" && (!s.Status.Complete() ||
			s.Source == cache.SourceFallback || s.Source == cache.SourceUnavailable)
	}
	return ctx.Err()
}

type coverageRef struct {
	MemberRef
	Dimension evidence.Dimension `json:"dimension"`
}

type dimensionRef struct {
	Key       string
	Dimension evidence.Dimension
}

// Start from rejected keys so SQLite can use members_device. Stream and
// rank in Go to avoid sorting private receipt JSON or reading command bodies.
func previousObservations(ctx context.Context, db historyReader, module string, missing map[dimensionRef]*DimensionState) error {
	const candidates = `SELECT v.collection_id,v.device_key,v.dimension,v.observed_at,v.source,` + headerColumns + `
 FROM json_each(?1) j CROSS JOIN members m ON m.device_key=json_extract(j.value,'$.Key')
 JOIN coverage v ON v.collection_id=m.collection_id AND v.device_key=m.device_key AND v.dimension=json_extract(j.value,'$.Dimension')
 JOIN collections c ON c.collection_id=m.collection_id
 LEFT JOIN private_members p ON p.collection_id=m.collection_id AND p.device_key=m.device_key
 WHERE c.module=?2 AND ` + usableCoverage
	keys := make([]dimensionRef, 0, len(missing))
	for key := range missing {
		keys = append(keys, key)
	}
	input, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, candidates, string(input), module)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref dimensionRef
		var id, observed string
		var source cache.Source
		var h memberHeader
		if err := rows.Scan(append([]any{&id, &ref.Key, &ref.Dimension, &observed, &source}, h.columns()...)...); err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, observed)
		if err != nil {
			return err
		}
		s := missing[ref]
		if s == nil || at.Before(s.ObservedAt) || at.Equal(s.ObservedAt) && id <= s.CollectionID {
			continue
		}
		m, err := h.verify(id, ref.Key)
		if err != nil {
			return err
		}
		if m.Receipt.IdentityConflict() {
			continue
		}
		for _, d := range m.Receipt.Dimensions {
			if d.Dimension == ref.Dimension && !d.HasFallback() {
				s.CollectionID, s.ObservedSource, s.ObservedAt = id, source, at
				break
			}
		}
	}
	return rows.Err()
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
