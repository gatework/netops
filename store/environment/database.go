// Package environment stores immutable collections, private command evidence,
// and versioned operational SQL views in one SQLite database per environment.
package environment

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/gatework/netops/v2/store/disk"
)

//go:embed schema.sql
var schema string

//go:embed location_schema.sql
var locationSchema string

//go:embed location_vlan.sql
var locationVLANSchema string

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Path resolves the environment database without touching the filesystem.
func Path(dataRoot, name string) (string, error) {
	if dataRoot == "" || !validName.MatchString(name) {
		return "", errors.New("environment: invalid data root or environment name")
	}
	if filepath.Base(dataRoot) == "environment.sqlite" && filepath.Base(filepath.Dir(dataRoot)) == "data" {
		if n, err := DatabaseName(dataRoot); err != nil || n != name {
			return "", errors.New("environment: database identity mismatch")
		}
		return dataRoot, nil
	}
	return filepath.Join(dataRoot, name+".sqlite"), nil
}

// DB holds a private writer. Readers use Read instead.
type DB struct {
	db         *sql.DB
	path, name string
}

// OpenWriter opens an existing environment or initializes a private database.
func OpenWriter(ctx context.Context, path, name string) (*DB, error) {
	return openWriter(ctx, path, name, false)
}

// OpenDomainWriter opens the private environment for an existing domain adapter
// which owns its table schema and transaction lifecycle. The caller closes the DB.
func OpenDomainWriter(ctx context.Context, path, name string) (*sql.DB, error) {
	writer, err := OpenWriter(ctx, path, name)
	if err != nil {
		return nil, err
	}
	return writer.db, nil
}

// Adopt installs the environment schema on a staged copy of a domain database.
func Adopt(ctx context.Context, path, name string) (*DB, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, fmt.Errorf("environment: staged database: %w", err)
	}
	return openWriter(ctx, path, name, true)
}

func openWriter(ctx context.Context, path, name string, adopt bool) (*DB, error) {
	if !validName.MatchString(name) {
		return nil, errors.New("environment: invalid name")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("environment: path: %w", err)
	}
	if err := disk.PrepareDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := disk.PrepareDatabase(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", fileURI(path)+"?mode=rw&_txlock=immediate&_pragma=foreign_keys(ON)&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, fmt.Errorf("environment: open: %w", err)
	}
	if err := initialize(ctx, db, name, adopt); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	// Keep the last committed generation available to read-only queries while a
	// collector streams its transaction. Check identity before changing journal mode.
	var mode string
	if err := retryBusy(ctx, func(ctx context.Context) error {
		return db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode)
	}); err != nil {
		return nil, errors.Join(fmt.Errorf("environment: enable WAL: %w", err), db.Close())
	}
	if mode != "wal" {
		return nil, errors.Join(errors.New("environment: SQLite did not enable WAL"), db.Close())
	}
	return &DB{db: db, path: path, name: name}, nil
}

// Concurrent initializers can both hold read locks while switching to WAL.
// SQLite skips its busy handler when waiting could deadlock. Retry only the
// idempotent mode switch, never the initialization or collection transaction.
func retryBusy(ctx context.Context, attempt func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for delay := time.Millisecond; ; delay = min(delay*2, 100*time.Millisecond) {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := attempt(ctx)
		// Extended SQLite result codes carry their primary code in the low byte.
		if e, ok := errors.AsType[*sqlite.Error](err); !ok || e.Code()&0xff != sqlite3.SQLITE_BUSY {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func fileURI(path string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	return u.String()
}

func initialize(ctx context.Context, db *sql.DB, name string, adopt bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("environment: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction is already closed
	var objects int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return fmt.Errorf("environment: inspect: %w", err)
	}
	var app, version int
	if err = tx.QueryRowContext(ctx, versionQuery).Scan(&app, &version); err != nil {
		return fmt.Errorf("environment: inspect application: %w", err)
	}
	if app == 0 && (adopt || objects == 0 && version == 0) {
		if _, err = tx.ExecContext(ctx, schema+transcriptSchema); err != nil {
			return fmt.Errorf("environment: schema: %w", err)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO metadata VALUES(?,1)", name); err != nil {
			return fmt.Errorf("environment: initialize: %w", err)
		}
		if _, err = tx.ExecContext(ctx, "PRAGMA application_id=1196901718; PRAGMA user_version=2"); err != nil {
			return fmt.Errorf("environment: stamp: %w", err)
		}
	} else {
		if err = checkVersion(ctx, tx); err != nil {
			return err
		}
		var existing string
		var private bool
		if err = tx.QueryRowContext(ctx, "SELECT environment,private FROM metadata").Scan(&existing, &private); err != nil {
			return fmt.Errorf("environment: metadata: %w", err)
		}
		if existing != name || !private {
			return errors.New("environment: destination is a different environment or public export")
		}
	}
	// Preserve the original public view for unscoped consumers and archives.
	// Upgrade existing private stores atomically on the next authorized write.
	var scoped bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='view' AND name='v2_locations')`).Scan(&scoped); err != nil {
		return fmt.Errorf("environment: inspect location scope: %w", err)
	}
	if !scoped {
		if _, err = tx.ExecContext(ctx, locationSchema); err != nil {
			return fmt.Errorf("environment: install location scope: %w", err)
		}
	}
	if _, err = tx.ExecContext(ctx, locationVLANSchema); err != nil {
		return fmt.Errorf("environment: install location VLAN: %w", err)
	}
	// Install this additive index on first write to existing private stores.
	// Read-only archives continue to work without an upgrade.
	if _, err = tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS collections_newest ON collections(
 module,coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC)`); err != nil {
		return fmt.Errorf("environment: index collection history: %w", err)
	}
	// Existing stores may contain duplicates, including rows with a NULL
	// observation_id. Leave them intact and index the idempotency lookup.
	if _, err = tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS findings_lookup ON findings(
 collection_id,device_key,rule,observation_id,severity,status)`); err != nil {
		return fmt.Errorf("environment: index findings: %w", err)
	}
	if err = installConfigIndex(ctx, tx, app == 0); err != nil {
		return fmt.Errorf("environment: migrate configuration history: %w", err)
	}
	return errors.Join(tx.Commit())
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const versionQuery = "SELECT application_id,user_version FROM pragma_application_id,pragma_user_version"

func checkVersion(ctx context.Context, q querier) error {
	var app, version int
	if err := q.QueryRowContext(ctx, versionQuery).Scan(&app, &version); err != nil {
		return fmt.Errorf("environment: read version: %w", err)
	}
	if app != 1196901718 || version != 2 {
		return errors.New("environment: unrecognized database format")
	}
	return nil
}

// Close releases writer resources.
func (s *DB) Close() error { return errors.Join(s.db.Close()) }

type writeObserverKey struct{}

// Write commits a domain operation atomically with all its references.
func (s *DB) Write(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("environment: begin write: %w", err)
	}
	// BEGIN IMMEDIATE has acquired the writer lock. Exclude queueing time
	// and include COMMIT or ROLLBACK when measuring its duration.
	if observe, ok := ctx.Value(writeObserverKey{}).(func(time.Duration)); ok {
		started := time.Now()
		defer func() { observe(time.Since(started)) }()
	}
	defer tx.Rollback() //nolint:errcheck // rollback is only needed until commit
	if err = f(tx); err != nil {
		return err
	}
	return errors.Join(tx.Commit())
}

// DatabaseName identifies a managed database or a legacy <name>.sqlite file.
func DatabaseName(path string) (string, error) {
	base := filepath.Base(path)
	name := strings.TrimSuffix(base, ".sqlite")
	if base == "environment.sqlite" && filepath.Base(filepath.Dir(path)) == "data" {
		env := filepath.Dir(filepath.Dir(path))
		if filepath.Base(filepath.Dir(env)) != "environments" {
			return "", errors.New("environment: unexpected database location")
		}
		name = filepath.Base(env)
	}
	if !validName.MatchString(name) || !strings.HasSuffix(base, ".sqlite") {
		return "", errors.New("environment: invalid database name")
	}
	return name, nil
}
