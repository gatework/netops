package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// Capacity describes physical file sizes separately from logical body usage.
// Module counts include shared bytes, so they are not additive.
type Capacity struct {
	held              map[string]heldUsage
	MeasuredAt        string           `json:"measured_at,omitempty"`
	Generation        evidence.Digest  `json:"generation,omitempty"`
	DatabaseBytes     int64            `json:"database_bytes"`
	WALBytes          int64            `json:"wal_bytes"`
	BackupBytes       int64            `json:"managed_backup_bytes"`
	UsedBytes         int64            `json:"used_page_bytes"`
	ReusableBytes     int64            `json:"reusable_page_bytes"`
	BodyBytes         int64            `json:"body_bytes"`
	DeduplicatedBytes int64            `json:"deduplicated_bytes"`
	ModuleBytes       map[string]int64 `json:"module_logical_bytes"`
	Versions          int              `json:"visible_config_versions"`
	ExtraRuns         int              `json:"extra_config_collections"`
	ExtraBytes        int64            `json:"extra_config_logical_bytes"`
	Reasons           map[string]int   `json:"extra_config_reasons"`
	LastPrune         string           `json:"last_prune,omitempty"`
	LastRemoved       int              `json:"last_removed"`
	Growth            int64            `json:"used_bytes_since_prune,omitempty"`
}

// CapacityReport separates the database being rotated from its exported copy.
// SourceAfter describes a stable read after commit, not a transaction receipt.
// A failed sample never turns an already committed retirement into an error.
type CapacityReport struct {
	SourceBefore     *Capacity    `json:"source_before"`
	Backup           *Capacity    `json:"backup"`
	SourceAfter      *Capacity    `json:"source_after,omitempty"`
	AfterAttemptedAt string       `json:"after_attempted_at"`
	AfterIssue       failure.Code `json:"after_issue,omitempty"`
}

// measureAfter only reads the source after the write transaction has closed.
func (r *CapacityReport) measureAfter(ctx context.Context, path, name string, p Retention, now time.Time) {
	r.AfterAttemptedAt = utc(time.Now())
	r.SourceAfter, r.AfterIssue = nil, failure.CodeUnset
	summary, err := PreviewHistory(ctx, path, name, p, now)
	switch {
	case err == nil:
		r.SourceAfter = summary.Capacity
	case errors.Is(err, ErrGenerationChanged):
		r.AfterIssue = failure.CodeDrifted
	case errors.Is(err, context.Canceled):
		r.AfterIssue = failure.CodeCancelled
	case errors.Is(err, context.DeadlineExceeded):
		r.AfterIssue = failure.CodeTimeout
	default:
		r.AfterIssue = failure.CodeStorage
	}
}

// generationTag identifies the physical SQLite snapshot, not the approved set
// of candidates. Read rejects file changes that span this sample. Do not expose
// file names, file headers or operating-system identifiers.
func generationTag(state [3]generation) evidence.Digest {
	h := evidence.NewHasher("history-capacity/v1")
	for i, g := range state {
		if g.info != nil {
			h.Int("slot", int64(i)).Int("size", g.info.Size()).
				Int("mtime", g.info.ModTime().UnixNano()).String("header", string(g.header))
		}
	}
	return h.Sum()
}

func fileBytes(path string) (int64, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, integrityError("invalid_capacity_file")
	}
	return info.Size(), nil
}

func pageUsage(ctx context.Context, q querier) (used, free int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT (page_count-freelist_count)*page_size,freelist_count*page_size
 FROM pragma_page_count,pragma_freelist_count,pragma_page_size`).Scan(&used, &free)
	return
}

func recordPrune(ctx context.Context, tx *sql.Tx, now time.Time, removed int) error {
	if err := exec(ctx, tx, `CREATE TABLE IF NOT EXISTS private_rotation_v1(id INTEGER PRIMARY KEY CHECK(id=1),stamp TEXT NOT NULL,removed INTEGER NOT NULL,used INTEGER NOT NULL)`); err != nil {
		return err
	}
	used, _, err := pageUsage(ctx, tx)
	if err != nil {
		return err
	}
	return exec(ctx, tx, `INSERT INTO private_rotation_v1 VALUES(1,?,?,?) ON CONFLICT(id) DO UPDATE SET
 stamp=excluded.stamp,removed=excluded.removed,used=excluded.used`, utc(now), removed, used)
}

func capacity(ctx context.Context, db *sql.DB, path, name string, limit int, ids []string) (*Capacity, error) {
	c := &Capacity{Reasons: map[string]int{}, ModuleBytes: map[string]int64{}}
	state, err := generations(path)
	if err != nil {
		return nil, err
	}
	if state[0].info == nil {
		return nil, ErrGenerationChanged
	}
	c.MeasuredAt, c.Generation = utc(time.Now()), generationTag(state)
	c.DatabaseBytes = state[0].info.Size()
	if state[1].info != nil {
		c.WALBytes = state[1].info.Size()
	}
	for _, file := range []string{"before-prune.sqlite", "pending.sqlite"} {
		size, err := fileBytes(filepath.Join(filepath.Dir(path), ".retention", name, file))
		if err != nil {
			return nil, err
		}
		c.BackupBytes += size
	}
	if c.UsedBytes, c.ReusableBytes, err = pageUsage(ctx, db); err != nil {
		return nil, err
	}
	if ok, err := tablePresent(ctx, db, "private_rotation_v1"); err != nil {
		return nil, err
	} else if ok {
		if err = db.QueryRowContext(ctx, "SELECT stamp,removed,?-used FROM private_rotation_v1 WHERE id=1", c.UsedBytes).Scan(&c.LastPrune, &c.LastRemoved, &c.Growth); err != nil {
			return nil, err
		}
	}
	if err = db.QueryRowContext(ctx, "SELECT coalesce(sum(length(body)),0) FROM bodies").Scan(&c.BodyBytes); err != nil {
		return nil, err
	}
	if err = c.modules(ctx, db); err != nil {
		return nil, err
	}
	if err = c.measureHolds(ctx, db); err != nil {
		return nil, err
	}
	c.DeduplicatedBytes -= c.BodyBytes
	if err = c.configUsage(ctx, db, limit, ids); err != nil {
		return nil, err
	}
	return c, nil
}
func (c *Capacity) configUsage(ctx context.Context, db *sql.DB, limit int, ids []string) error {
	if limit == 0 {
		limit = 3
	}
	version, err := configIndexVersion(ctx, db)
	if err != nil {
		return err
	}
	held, err := heldIDs(ctx, db)
	if err != nil {
		return err
	}
	heldJSON, err := json.Marshal(held)
	if err != nil {
		return err
	}
	removed, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if err = db.QueryRowContext(ctx, version.selectSQL(versionRanking)+"SELECT count(*) FROM versions WHERE position<=?", limit).Scan(&c.Versions); err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, version.selectSQL(versionRanking+","+pureRuns+`, extra AS (
 SELECT DISTINCT s.collection_id FROM private_config_samples_v3 s
 LEFT JOIN versions v ON v.device_key=s.device_key AND v.collection_id=s.collection_id AND v.position<=?1
 WHERE v.collection_id IS NULL AND s.collection_id NOT IN (SELECT value FROM json_each(?2) WHERE value IS NOT NULL)
 ), reasons AS (
 SELECT collection_id,CASE
 WHEN collection_id IN (SELECT value FROM json_each(?3)) THEN 'hold'
 WHEN collection_id IN (SELECT collection_id FROM versions WHERE position<=?1) THEN 'shared_batch'
 WHEN collection_id NOT IN (SELECT collection_id FROM pure) THEN 'mixed_evidence'
 ELSE 'latest_or_unmanaged' END AS reason FROM extra)
 SELECT reason,count(DISTINCT collection_id),sum(o.bytes) FROM reasons JOIN observations o USING(collection_id)
 JOIN private_outputs p USING(observation_id) JOIN private_config_samples_v3 z USING(collection_id,device_key) WHERE p.command=z.cmd GROUP BY reason`), limit, string(removed), string(heldJSON))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var reason string
		var n int
		var size int64
		if err = rows.Scan(&reason, &n, &size); err != nil {
			return err
		}
		c.ExtraRuns += n
		c.ExtraBytes += size
		c.Reasons[reason] = n
	}
	return rows.Err()
}

func (c *Capacity) modules(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT module,sum(bytes) FROM observations JOIN collections USING(collection_id) GROUP BY module")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		var size int64
		if err = rows.Scan(&m, &size); err != nil {
			return err
		}
		c.ModuleBytes[m] = size
		c.DeduplicatedBytes += size
	}
	return rows.Err()
}
