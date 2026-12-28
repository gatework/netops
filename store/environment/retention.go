package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/evidence"
)

// Retention is scoped to explicitly managed modules. Unknown producers are never retired.
type Retention struct {
	Modules   []string `json:"modules"`
	FullDays  int      `json:"full_days"`
	DailyDays int      `json:"daily_days"`
}

// HistorySummary contains no device names, commands, credentials or paths.
type HistorySummary struct {
	Collections int             `json:"collections"`
	Held        int             `json:"held"`
	Candidates  int             `json:"candidates"`
	Reclaimable int64           `json:"reclaimable_body_bytes"`
	Digest      evidence.Digest `json:"digest"`
	Removed     int             `json:"removed"`
}

// Hold identifies an external dependent. Acquire before publishing that dependent.
// Release only after the last externally visible reference has been removed.
type Hold struct {
	CollectionID string `json:"collection_id"`
	Kind         string `json:"kind"`
	Owner        string `json:"owner"`
}

const holdsSQL = `CREATE TABLE IF NOT EXISTS private_collection_holds(
 collection_id TEXT NOT NULL REFERENCES collections ON DELETE RESTRICT,
 kind TEXT NOT NULL,owner TEXT NOT NULL,PRIMARY KEY(collection_id,kind,owner)) WITHOUT ROWID;`

const retiredSQL = `CREATE TABLE IF NOT EXISTS private_retired_collections(
 collection_id TEXT PRIMARY KEY,digest TEXT NOT NULL, retired_at TEXT NOT NULL) WITHOUT ROWID;
 CREATE TRIGGER IF NOT EXISTS reject_retired_collection BEFORE INSERT ON collections
 WHEN EXISTS(SELECT 1 FROM private_retired_collections WHERE collection_id=NEW.collection_id)
 BEGIN SELECT RAISE(ABORT,'retired collection'); END;
 CREATE INDEX IF NOT EXISTS private_outputs_digest ON private_outputs(digest);`

// SetHolds changes all specified references in one transaction.
func (s *DB) SetHolds(ctx context.Context, holds []Hold, protect bool) error {
	if protect {
		return s.ExchangeHolds(ctx, holds, nil)
	}
	return s.ExchangeHolds(ctx, nil, holds)
}

// ExchangeHolds moves retention ownership atomically. A projection that cannot
// acquire every referenced source keeps its pre-publication protection.
func (s *DB) ExchangeHolds(ctx context.Context, acquire, release []Hold) error {
	if len(acquire)+len(release) == 0 {
		return nil
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		return ExchangeHoldsIn(ctx, tx, acquire, release)
	})
}

// ExchangeHoldsIn binds a domain projection and its retention references to
// the same private environment transaction. The caller must roll back on error.
func ExchangeHoldsIn(ctx context.Context, tx *sql.Tx, acquire, release []Hold) error {
	if len(acquire) > 0 {
		if err := changeHolds(ctx, tx, acquire, true); err != nil {
			return err
		}
	}
	if len(release) > 0 {
		return changeHolds(ctx, tx, release, false)
	}
	return nil
}

func changeHolds(ctx context.Context, tx *sql.Tx, holds []Hold, protect bool) error {
	if err := exec(ctx, tx, holdsSQL); err != nil {
		return err
	}
	for _, h := range holds {
		if !validName.MatchString(h.Kind) || h.CollectionID == "" || h.Owner == "" || len(h.Owner) > 256 {
			return errors.New("environment: invalid retention owner")
		}
		stmt := "INSERT INTO private_collection_holds VALUES(?,?,?) ON CONFLICT DO NOTHING"
		if !protect {
			stmt = "DELETE FROM private_collection_holds WHERE collection_id=? AND kind=? AND owner=?"
		}
		if err := exec(ctx, tx, stmt, h.CollectionID, h.Kind, h.Owner); err != nil {
			return err
		}
	}
	return nil
}

type historyReader interface {
	querier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func tablePresent(ctx context.Context, q querier, name string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", name).Scan(&ok)
	return ok, err
}

// Include fresh attempts too. A new conflicting receipt must never displace
// the last usable observation of a device whose older runs may rotate.
const rotationHeaders = `WITH affected AS MATERIALIZED (
 SELECT DISTINCT c.module,m.device_key FROM collections c JOIN members m USING(collection_id)
 WHERE c.module IN(SELECT value FROM json_each(?1)) AND c.finished_at<>'' AND c.finished_at<?2
)
SELECT m.collection_id,m.device_key,` + headerColumns + `
 FROM affected a JOIN members m ON m.device_key=a.device_key
 JOIN collections c ON c.collection_id=m.collection_id AND c.module=a.module
 LEFT JOIN private_members p ON p.collection_id=m.collection_id AND p.device_key=m.device_key`

// Retain complete runs. A new publication of old data never advances its sample day.
// Keep the latest attempt, latest success and latest failure independently, including
// failures with no dimension. A verified configuration has its own acquisition path.
// Give the rejection keys TEXT affinity to permit indexed joins on both keys.
const candidatesSQL = `WITH rejected AS MATERIALIZED (
 SELECT CAST(json_extract(value,'$.collection_id') AS TEXT) AS collection_id,
 CAST(json_extract(value,'$.device_key') AS TEXT) AS device_key,
 CAST(json_extract(value,'$.dimension') AS TEXT) AS dimension FROM json_each(?5)
), observations_ranked AS (
 SELECT c.collection_id, m.device_key, c.module, coalesce(nullif(c.finished_at,''),c.started_at) AS finished,
 coalesce(v.dimension,'') AS dim, v.observed_at AS sampled, CASE WHEN r.collection_id IS NOT NULL AND v.status!='not_requested' THEN 'failed' ELSE coalesce(v.status,'') END AS status,
 CASE WHEN r.collection_id IS NULL AND ` + usableCoverage + ` THEN 1 ELSE 0 END AS usable
 FROM collections c JOIN members m USING(collection_id)
 LEFT JOIN coverage v USING(collection_id,device_key)
 LEFT JOIN rejected r USING(collection_id,device_key,dimension)
 WHERE c.module IN (SELECT value FROM json_each(?1))
), ranked AS (
 SELECT collection_id,finished,usable,status,sampled,
 row_number() OVER (PARTITION BY module,device_key,dim ORDER BY finished DESC,collection_id DESC) AS attempt,
 row_number() OVER (PARTITION BY module,device_key,dim,usable ORDER BY sampled DESC,collection_id DESC) AS success,
 row_number() OVER (PARTITION BY module,device_key,dim,status ORDER BY finished DESC,collection_id DESC) AS state,
 row_number() OVER (PARTITION BY module,device_key,dim,usable,substr(sampled,1,10) ORDER BY sampled DESC,collection_id DESC) AS daily
 FROM observations_ranked WHERE status<>'not_requested'
), guarded AS (
 SELECT collection_id FROM ranked WHERE attempt=1 OR (status='failed' AND state=1) OR
 (usable=1 AND (success=1 OR (sampled>=?3 AND daily=1)))
 UNION SELECT collection_id FROM (
 SELECT o.collection_id,row_number() OVER(PARTITION BY o.device_key ORDER BY o.observed_at DESC,o.collection_id DESC) AS n
 FROM observations o JOIN private_outputs p USING(observation_id) JOIN coverage v USING(collection_id,device_key)
 LEFT JOIN rejected r USING(collection_id,device_key,dimension)
 WHERE r.collection_id IS NULL AND p.command='running-config' AND v.dimension='configuration' AND ` + usableCoverage + `
 AND o.status='complete' AND o.observed_at=v.observed_at) WHERE n=1
 UNION SELECT collection_id FROM (
 SELECT c.collection_id,row_number() OVER(PARTITION BY c.module,m.device_key ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC) AS n
 FROM collections c JOIN members m USING(collection_id)) WHERE n=1
 UNION SELECT collection_id FROM (
 SELECT c.collection_id,row_number() OVER(PARTITION BY c.module,m.device_key ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC) AS n
 FROM collections c JOIN members m USING(collection_id) WHERE ` + unscopedFailure + `) WHERE n=1
)
SELECT c.collection_id,json_array(c.module,c.started_at,c.finished_at,h.digest) FROM collections c JOIN collection_hash h USING(collection_id)
 WHERE c.module IN(SELECT value FROM json_each(?1)) AND c.finished_at<>'' AND c.finished_at<?2
 AND c.collection_id NOT IN (SELECT collection_id FROM guarded)
 AND c.collection_id NOT IN (SELECT value FROM json_each(?4) WHERE value IS NOT NULL)
 ORDER BY c.collection_id`

func heldIDs(ctx context.Context, q historyReader) ([]string, error) {
	ok, err := tablePresent(ctx, q, "private_collection_holds")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT DISTINCT collection_id FROM private_collection_holds ORDER BY collection_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func rotationCandidates(ctx context.Context, q historyReader, p Retention, holds []string, now time.Time) (*sql.Rows, error) {
	modules, err := json.Marshal(p.Modules)
	if err != nil {
		return nil, err
	}
	protected, err := json.Marshal(holds)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	cutoff := utc(now.AddDate(0, 0, -p.FullDays))
	var rejected []coverageRef
	_, err = visitReceipts(ctx, q, func(ref MemberRef, r *cache.Receipt) {
		conflict := r.IdentityConflict()
		for _, d := range r.Dimensions {
			if conflict || d.HasFallback() {
				rejected = append(rejected, coverageRef{ref, d.Dimension})
			}
		}
	}, rotationHeaders, string(modules), cutoff)
	if err != nil {
		return nil, fmt.Errorf("environment: rotation receipts: %w", err)
	}
	conflicts, err := json.Marshal(rejected)
	if err != nil {
		return nil, err
	}
	return q.QueryContext(ctx, candidatesSQL, string(modules), cutoff, utc(now.AddDate(0, 0, -p.DailyDays)), string(protected), string(conflicts))
}

func historyPlan(ctx context.Context, q historyReader, name string, p Retention, now time.Time) (HistorySummary, []string, error) {
	var out HistorySummary
	if now.IsZero() || p.FullDays < 1 || p.DailyDays < p.FullDays || p.DailyDays > 36500 || len(p.Modules) == 0 {
		return out, nil, errors.New("environment: invalid retention policy")
	}
	for _, module := range p.Modules {
		if !validName.MatchString(module) {
			return out, nil, errors.New("environment: invalid retention module")
		}
	}
	if err := checkHistoryReferences(ctx, q); err != nil {
		return out, nil, err
	}
	holds, err := heldIDs(ctx, q)
	if err != nil {
		return out, nil, err
	}
	out.Held = len(holds)
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM collections").Scan(&out.Collections); err != nil {
		return out, nil, err
	}
	rows, err := rotationCandidates(ctx, q, p, holds, now)
	if err != nil {
		return out, nil, fmt.Errorf("environment: retention candidates: %w", err)
	}
	defer rows.Close()
	h := evidence.NewHasher("retention-v4").String("environment", name).
		Set("modules", p.Modules).Int("full_days", int64(p.FullDays)).Int("daily_days", int64(p.DailyDays))
	var ids []string
	for rows.Next() {
		var id, digest string
		if err := rows.Scan(&id, &digest); err != nil {
			return out, nil, err
		}
		ids = append(ids, id)
		h.String("collection", id).String("digest", digest)
	}
	if err := rows.Err(); err != nil {
		return out, nil, err
	}
	out.Candidates = len(ids)
	if len(ids) > 0 {
		payload, err := json.Marshal(ids)
		if err != nil {
			return out, nil, err
		}
		if err := hashReplayEvidence(ctx, q, h, string(payload)); err != nil {
			return out, nil, err
		}
		if err := hashHistoryViews(ctx, q, h, string(payload)); err != nil {
			return out, nil, err
		}
		if err := hashEvaluations(ctx, q, h, string(payload)); err != nil {
			return out, nil, err
		}
		err = q.QueryRowContext(ctx, `WITH targets AS (SELECT value FROM json_each(?)), freed AS (
 SELECT digest FROM private_outputs JOIN observations USING(observation_id) GROUP BY digest
 HAVING min(collection_id IN (SELECT value FROM targets))=1)
 SELECT coalesce(sum(length(body)),0) FROM bodies JOIN freed USING(digest)`, string(payload)).Scan(&out.Reclaimable)
		if err != nil {
			return out, nil, err
		}
	}
	out.Digest = h.Sum()
	return out, ids, nil
}

// PreviewHistory uses the read-only VFS. Even the first preview creates no schema.
func PreviewHistory(ctx context.Context, path, name string, p Retention, now time.Time) (HistorySummary, error) {
	var out HistorySummary
	err := Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		var err error
		out, _, err = historyPlan(ctx, db, name, p, now)
		return err
	})
	if err != nil {
		return HistorySummary{}, err
	}
	return out, nil
}

// VerifyHistory checks persisted witnesses and bodies, including failed members.
// Work in bounded pages because the read-only VFS allows one connection.
func VerifyHistory(ctx context.Context, path, name string) error {
	return Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		var valid bool
		if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pragma_foreign_key_check)
 AND NOT EXISTS(SELECT 1 FROM collections LEFT JOIN collection_hash USING(collection_id) WHERE digest IS NULL OR length(digest)<>64 OR digest GLOB '*[^0-9a-f]*')
 AND NOT EXISTS(SELECT 1 FROM pragma_quick_check WHERE quick_check<>'ok')`).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return integrityError("invalid_history")
		}
		if err := checkHistoryReferences(ctx, db); err != nil {
			return err
		}
		if err := verifyHistoryViews(ctx, db); err != nil {
			return err
		}
		if err := verifyProjections(ctx, db, name); err != nil {
			return err
		}
		return verifyHistoryMembers(ctx, db)
	})
}

func verifyHistoryMembers(ctx context.Context, db *sql.DB) error {
	var last [2]string
	for {
		page, err := historyPage(ctx, db, last)
		if err != nil {
			return err
		}
		for _, ref := range page {
			if _, err := loadMember(ctx, db, ref[0], ref[1]); err != nil {
				return err
			}
		}
		if len(page) == 128 {
			last = page[len(page)-1]
		}
		if len(page) < 128 {
			return nil
		}
	}
}

// PruneHistory only retires a previously previewed set, after verifying that
// the operator's private backup covers exactly those collection identities.
func PruneHistory(ctx context.Context, path, name, backup string, p Retention, now time.Time, expected evidence.Digest) (HistorySummary, error) {
	if backup == "" || backup == path || !expected.Valid() {
		return HistorySummary{}, errors.New("environment: missing retention backup or preview")
	}
	origin, err := os.Stat(path)
	if err != nil {
		return HistorySummary{}, err
	}
	copyState, err := generations(backup)
	if err != nil {
		return HistorySummary{}, err
	}
	if copyState[0].info == nil {
		return HistorySummary{}, os.ErrNotExist
	}
	if os.SameFile(origin, copyState[0].info) {
		return HistorySummary{}, errors.New("environment: retention backup aliases live database")
	}
	if err := VerifyHistory(ctx, backup, name); err != nil {
		return HistorySummary{}, err
	}
	saved, err := PreviewHistory(ctx, backup, name, p, now)
	if err != nil {
		return HistorySummary{}, err
	}
	if saved.Digest != expected {
		return HistorySummary{}, ErrGenerationChanged
	}
	if err := VerifyHistory(ctx, path, name); err != nil {
		return HistorySummary{}, err
	}
	db, err := OpenWriter(ctx, path, name)
	if err != nil {
		return HistorySummary{}, err
	}
	var result HistorySummary
	err = db.Write(ctx, func(tx *sql.Tx) error {
		current, ids, err := historyPlan(ctx, tx, name, p, now)
		if err != nil {
			return err
		}
		if current.Digest != expected {
			return ErrGenerationChanged
		}
		result = current
		if len(ids) == 0 {
			return nil
		}
		if err := exec(ctx, tx, retiredSQL); err != nil {
			return err
		}
		if err := retire(ctx, tx, ids, now); err != nil {
			return err
		}
		// Reject replacement, removal or a concurrent write to the copy
		// between verification and deletion. An error rolls back the batch.
		after, err := generations(backup)
		if err != nil {
			return err
		}
		if !sameGenerations(copyState, after) {
			return ErrGenerationChanged
		}
		result.Removed = len(ids)
		return nil
	})
	if err = errors.Join(err, db.Close()); err != nil {
		return HistorySummary{}, err
	}
	return result, nil
}

func retire(ctx context.Context, tx *sql.Tx, ids []string, now time.Time) error {
	var tables []string
	for _, table := range []string{"private_outcomes", "private_handoffs", "scoped_locations", "locations", "findings"} {
		ok, err := tablePresent(ctx, tx, table)
		if err != nil {
			return err
		}
		if ok {
			tables = append(tables, table)
		}
	}
	for chunk := range slices.Chunk(ids, 256) {
		raw, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		arg := string(raw)
		const selected = " WHERE collection_id IN (SELECT value FROM json_each(?))"
		if err := exec(ctx, tx, "INSERT INTO private_retired_collections SELECT collection_id,digest,? FROM collection_hash"+selected, utc(now), arg); err != nil {
			return err
		}
		for _, table := range tables {
			if err := exec(ctx, tx, "DELETE FROM "+table+selected, arg); err != nil {
				return err
			}
		}
		if err := exec(ctx, tx, "DELETE FROM private_outputs WHERE observation_id IN (SELECT observation_id FROM observations"+selected+")", arg); err != nil {
			return err
		}
		if err := exec(ctx, tx, "DELETE FROM bodies WHERE digest IN (SELECT body_sha256 FROM observations"+selected+") AND NOT EXISTS(SELECT 1 FROM private_outputs p WHERE p.digest=bodies.digest)", arg); err != nil {
			return err
		}
		for _, table := range []string{"observations", "coverage", "private_members", "members", "collection_hash", "collections"} {
			if err := exec(ctx, tx, "DELETE FROM "+table+selected, arg); err != nil {
				return err
			}
		}
	}
	return nil
}

func historyPage(ctx context.Context, db *sql.DB, last [2]string) ([][2]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT collection_id,device_key FROM members
 WHERE (collection_id,device_key)>(?,?) ORDER BY collection_id,device_key LIMIT 128`, last[0], last[1])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page [][2]string
	for rows.Next() {
		if err := rows.Scan(&last[0], &last[1]); err != nil {
			return nil, err
		}
		page = append(page, last)
	}
	return page, rows.Err()
}

// Findings and object evaluations can be attached after acquisition. Include
// their sorted content so a backup made before assessment cannot authorize
// deletion of the new evidence.
func hashEvaluations(ctx context.Context, q historyReader, h *evidence.Hasher, ids string) error {
	const findings = `SELECT json_array(collection_id,device_key,observation_id,rule,severity,status) AS data
 FROM findings WHERE collection_id IN (SELECT value FROM json_each(?1))`
	const outcomes = ` UNION ALL SELECT json_array(collection_id,device_key,observation_id,rule,severity,status,subject,policy,observed_at)
 FROM private_outcomes WHERE collection_id IN (SELECT value FROM json_each(?1))`
	present, err := tablePresent(ctx, q, "private_outcomes")
	if err != nil {
		return err
	}
	query := findings
	if present {
		query += outcomes
	}
	versions, err := tablePresent(ctx, q, "private_evaluations")
	if err != nil {
		return err
	}
	if versions {
		from, err := versionedRows(ctx, q)
		if err != nil {
			return err
		}
		query += ` UNION ALL SELECT json_array(collection_id,device_key,observation_id,rule,severity,status,subject,policy,observed_at,supporting_at,evaluation_id)
 FROM ` + from + ` WHERE collection_id IN (SELECT value FROM json_each(?1))`
	}
	proofs, err := tablePresent(ctx, q, "private_evaluation_evidence")
	if err != nil {
		return err
	}
	if proofs {
		query += ` UNION ALL SELECT json_array(collection_id,evaluation_id,device_key,rule,subject,dimension,observation_id,observed_at,quality)
 FROM private_evaluation_evidence WHERE collection_id IN (SELECT value FROM json_each(?1))`
	}
	headers, err := tablePresent(ctx, q, "private_evaluation_headers")
	if err != nil {
		return err
	}
	if headers {
		query += ` UNION ALL SELECT json_array(collection_id,evaluation_id,policy)
 FROM private_evaluation_headers WHERE collection_id IN (SELECT value FROM json_each(?1))`
	}
	return hashHistoryRows(ctx, q, h, ids, "evaluation", query+" ORDER BY data")
}
