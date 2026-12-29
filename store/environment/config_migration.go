package environment

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/disk"
)

// ErrConfigIndexMissing blocks legacy writes until the operator has reviewed
// the source and created a verified backup. Raw reads remain available.
var ErrConfigIndexMissing = errors.New("environment: configuration index upgrade required, run netops history index --dry-run")

// ConfigurationIndexVersion is the private writer format. Public views retain their version.
const ConfigurationIndexVersion = 3

type configIndex int

// Only internal SELECT statements, never user-supplied SQL, pass through this
// adapter. The row shape of confirmed samples is identical in v2 and v3.
func (v configIndex) selectSQL(query string) string {
	if v == 2 {
		return strings.ReplaceAll(query, "private_config_samples_v3", "private_config_samples_v2")
	}
	return query
}

func configIndexVersion(ctx context.Context, q querier) (configIndex, error) {
	var count int
	var v1, v2, v3, pending, cutoff bool
	err := q.QueryRowContext(ctx, `SELECT count(*),
 count(*) FILTER(WHERE name='private_config_samples_v1'),
 count(*) FILTER(WHERE name='private_config_samples_v2'),
 count(*) FILTER(WHERE name='private_config_samples_v3'),
 count(*) FILTER(WHERE name='private_config_pending_v3'),
 count(*) FILTER(WHERE name='private_config_cutoff_v2')
 FROM sqlite_schema WHERE type='table' AND lower(name) GLOB 'private_config_*'`).Scan(&count, &v1, &v2, &v3, &pending, &cutoff)
	if err != nil {
		return 0, err
	}
	if cutoff {
		count--
	}
	switch {
	case v3 && pending && cutoff && count == 2:
		return 3, nil
	case v2 && cutoff && count == 1:
		return 2, nil
	case v1 && count == 1:
		return 1, nil
	case count == 0:
		return 0, nil
	default:
		return 0, integrityError("unknown_or_mixed_configuration_indexes")
	}
}

func requireConfigIndex(ctx context.Context, q querier) error {
	v, err := configIndexVersion(ctx, q)
	if err != nil {
		return err
	}
	if v != 3 {
		return ErrConfigIndexMissing
	}
	return nil
}

func installConfigIndex(ctx context.Context, tx *sql.Tx, fresh bool) error {
	if !fresh {
		return requireConfigIndex(ctx, tx)
	}
	if err := exec(ctx, tx, configIndexDDL+pendingDDL); err != nil {
		return err
	}
	return requireConfigIndex(ctx, tx)
}

// MigrateConfigurationIndex remains source-compatible for callers checking
// current databases. Legacy writes now require ApplyConfigurationIndex.
func MigrateConfigurationIndex(ctx context.Context, path, name string) error {
	return CheckHistoryWriter(ctx, path, name)
}

// CheckHistoryWriter checks index compatibility without opening a writer or
// creating staging files. Maintenance also validates the index under lock.
func CheckHistoryWriter(ctx context.Context, path, name string) error {
	return Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error { return requireConfigIndex(ctx, db) })
}

// IndexPreview identifies a specific source generation and target index.
type IndexPreview struct {
	Environment string          `json:"environment"`
	Version     int             `json:"index_version"`
	Target      int             `json:"target_version"`
	Digest      evidence.Digest `json:"digest"`
	content     evidence.Digest
	source      [3]generation
}

// A read-only online backup may open a zero-frame WAL. Neither the file nor
// its timestamp describes an additional committed generation.
func migrationState(path string) ([3]generation, error) {
	state, err := generations(path)
	if state[1].info != nil && state[1].info.Size() == 0 {
		state[1] = generation{}
	}
	return state, err
}

// PreviewConfigurationIndex checks the complete private evidence through
// the read-only VFS. No table or journal is installed by this operation.
func PreviewConfigurationIndex(ctx context.Context, path, name string) (IndexPreview, error) {
	before, err := migrationState(path)
	if err != nil {
		return IndexPreview{}, err
	}
	if err = VerifyHistory(ctx, path, name); err != nil {
		return IndexPreview{}, err
	}
	out := IndexPreview{Environment: name, Target: ConfigurationIndexVersion, source: before}
	err = Read(WithPrivateEnvironment(ctx, name), path, func(db *sql.DB) error {
		v, err := configIndexVersion(ctx, db)
		if err != nil {
			return err
		}
		out.Version = int(v)
		out.content, err = migrationContent(ctx, db, name, v)
		return err
	})
	if err != nil {
		return IndexPreview{}, err
	}
	after, err := migrationState(path)
	if err != nil {
		return IndexPreview{}, err
	}
	if !sameGenerations(before, after) {
		return IndexPreview{}, ErrGenerationChanged
	}
	out.Digest = evidence.NewHasher("config-index-migration-v3").String("generation", string(generationTag(before))).String("content", string(out.content)).Sum()
	return out, nil
}

func migrationContent(ctx context.Context, q historyReader, name string, v configIndex) (evidence.Digest, error) {
	h := evidence.NewHasher("config-index-source").String("environment", name).Int("source", int64(v)).Int("target", ConfigurationIndexVersion)
	if err := checkHistoryReferences(ctx, q); err != nil {
		return "", err
	}
	if err := hashProtections(ctx, q, h); err != nil {
		return "", err
	}
	if err := hashOrderedRows(ctx, q, h, "collections", `SELECT json_array(collection_id,module,started_at,finished_at,digest)
 FROM collections JOIN collection_hash USING(collection_id) ORDER BY collection_id`); err != nil {
		return "", err
	}
	if v >= 2 {
		if err := hashOrderedRows(ctx, q, h, "confirmed", v.selectSQL(`SELECT json_array(device_key,observed_at,collection_id,normalized,rule,first_at,version_id,cmd)
  FROM private_config_samples_v3 ORDER BY device_key,observed_at,collection_id`)); err != nil {
			return "", err
		}
	}
	if ok, err := tablePresent(ctx, q, "private_config_cutoff_v2"); err != nil {
		return "", err
	} else if ok {
		if err = hashOrderedRows(ctx, q, h, "cutoff", "SELECT json_array(collection_id,cutoff) FROM private_config_cutoff_v2 ORDER BY collection_id"); err != nil {
			return "", err
		}
	}
	if ok, err := tablePresent(ctx, q, "private_retired_collections"); err != nil {
		return "", err
	} else if ok {
		if v < 2 {
			var retired bool
			if err = q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM private_retired_collections)").Scan(&retired); err != nil {
				return "", err
			}
			if retired {
				return "", integrityError("incomplete_configuration_history")
			}
		}
		if err = hashOrderedRows(ctx, q, h, "retired", "SELECT json_array(collection_id,digest,retired_at) FROM private_retired_collections ORDER BY collection_id"); err != nil {
			return "", err
		}
	}
	return h.Sum(), nil
}

// ApplyConfigurationIndex creates a new private backup and verifies its
// logical contents before taking the write lock. Callers must stop all writers.
func ApplyConfigurationIndex(ctx context.Context, path, name, backup string, expected evidence.Digest) (ExportReceipt, error) {
	if !expected.Valid() || backup == "" {
		return ExportReceipt{}, ErrConfigIndexMissing
	}
	plan, err := PreviewConfigurationIndex(ctx, path, name)
	if err != nil {
		return ExportReceipt{}, err
	}
	if plan.Digest != expected {
		return ExportReceipt{}, ErrGenerationChanged
	}
	receipt, err := WriteExport(ctx, path, backup, "", true)
	if err != nil {
		return ExportReceipt{}, err
	}
	copyPlan, err := PreviewConfigurationIndex(ctx, backup, name)
	if err != nil {
		return receipt, err
	}
	if copyPlan.content != plan.content {
		return receipt, ErrGenerationChanged
	}
	if plan.Version != plan.Target {
		if err = plan.upgrade(ctx, path, backup, copyPlan.source); err != nil {
			return receipt, err
		}
	}
	return receipt, VerifyHistory(ctx, path, name)
}

func (p IndexPreview) upgrade(ctx context.Context, path, backup string, saved [3]generation) (err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	if err = disk.CheckDatabase(path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", fileURI(path)+"?mode=rw&_txlock=immediate&_pragma=foreign_keys(ON)")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction is already closed
	before, err := migrationState(path)
	if err != nil {
		return err
	}
	if !sameGenerations(before, p.source) {
		return ErrGenerationChanged
	}
	v, err := configIndexVersion(ctx, tx)
	if err != nil {
		return err
	}
	current, err := migrationContent(ctx, tx, p.Environment, v)
	if err != nil {
		return err
	}
	if current != p.content {
		return ErrGenerationChanged
	}
	if err = upgradeIndex(ctx, tx, v); err != nil {
		return err
	}
	if err = requireConfigIndex(ctx, tx); err != nil {
		return err
	}
	if err = verifyPending(ctx, tx); err != nil {
		return err
	}
	after, err := migrationState(backup)
	if err != nil {
		return err
	}
	if !sameGenerations(saved, after) {
		return ErrGenerationChanged
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return tx.Commit()
}

func upgradeIndex(ctx context.Context, tx *sql.Tx, v configIndex) error {
	if v == 2 {
		// The earlier raw evidence may have rotated. Never reconstruct published
		// identifiers or first observation times from only the surviving rows.
		return exec(ctx, tx, "ALTER TABLE private_config_samples_v2 RENAME TO private_config_samples_v3;"+pendingDDL)
	}
	if err := exec(ctx, tx, "DROP TABLE IF EXISTS private_config_samples_v1;"+configIndexDDL+pendingDDL); err != nil {
		return err
	}
	if err := exec(ctx, tx, `INSERT OR IGNORE INTO private_config_cutoff_v2
 SELECT collection_id,?1 FROM collections WHERE finished_at>?1`, utc(time.Now())); err != nil {
		return err
	}
	return backfillConfigIndex(ctx, tx)
}
