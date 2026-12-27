package journal

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // register the SQLite driver

	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/disk"
)

//go:embed schema.sql
var schema string

const databaseName = "journal.sqlite"

// Open opens or creates a private journal. The caller must call Close.
// A nil clock uses time.Now.
func Open(root string, now func() time.Time) (*Journal, error) {
	return open(context.Background(), root, now, true)
}

// OpenExisting opens the standalone journal read-only without creating files.
// The caller must call Close.
func OpenExisting(ctx context.Context, root string) (*Journal, error) {
	return open(ctx, root, nil, false)
}

func open(ctx context.Context, root string, now func() time.Time, create bool) (*Journal, error) {
	if root == "" {
		return nil, errors.New("journal: missing root")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mode, dir, check := "ro", store.OpenExisting, disk.CheckDatabase
	if create {
		mode, dir, check = "rw", store.Open, prepareJournal
	}
	st, err := dir(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(st.Root(), databaseName)
	if err := check(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite", u.String()+"?mode="+mode+"&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(EXTRA)&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("journal: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if now == nil {
		now = time.Now
	}
	j := &Journal{db: db, now: now}
	if err := j.initialize(ctx, create); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return j, nil
}

// Never start a fresh journal next to a prior file-based execution history.
// Other application data (including reviewed plan directories) may share root.
func prepareJournal(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		for _, name := range []string{"audit.jsonl", "executions", "attempts"} {
			_, err := os.Lstat(filepath.Join(filepath.Dir(path), name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			// Another process can create the database and its first attempt
			// between the two lookups.
			if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
				return errors.New("journal: prior execution files require a separate journal root")
			}
			break
		}
	}
	return disk.PrepareDatabase(path)
}

// Close releases the database connection. Further operations return an error.
func (j *Journal) Close() error { return j.db.Close() }

func (j *Journal) initialize(ctx context.Context, create bool) error {
	if !create {
		var app, version int
		if err := j.db.QueryRowContext(ctx, versionQuery).Scan(&app, &version); err != nil {
			return err
		}
		return checkVersion(app, version)
	}
	return j.transact(ctx, func(tx *sql.Tx) error {
		var app, version int
		if err := tx.QueryRowContext(ctx, versionQuery).Scan(&app, &version); err != nil {
			return err
		}
		if app == 0 && version == 0 {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				_, err := tx.ExecContext(ctx, schema)
				return err
			}
		}
		return checkVersion(app, version)
	})
}

const versionQuery = "SELECT application_id,user_version FROM pragma_application_id,pragma_user_version"

func checkVersion(app, version int) error {
	if app != 0x474a4e4c || version != 2 {
		return errors.New("journal: unrecognized database format")
	}
	return nil
}

func (j *Journal) transact(ctx context.Context, write func(*sql.Tx) error) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("journal: begin write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction is already closed
	if err := write(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal: commit: %w", err)
	}
	return nil
}
