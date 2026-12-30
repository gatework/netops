package environment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/disk"
)

// Export copies the committed database to a new file. Public copies are
// populated only from the explicitly enumerated versioned projections.
func Export(ctx context.Context, path, destination string, private bool) error {
	return newFile(ctx, destination, func(tmp string) error {
		return exportDatabase(ctx, path, tmp, private)
	})
}

// ExportReceipt identifies the completed file and the source represented by its digest.
type ExportReceipt struct {
	Kind        string `json:"kind"`
	File        string `json:"file"`
	Environment string `json:"environment"`
	Source      string `json:"source"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
}

// WriteExport publishes a SQLite export or one raw observation and returns its receipt.
// The source is the database's environment name or the observation ID, respectively.
func WriteExport(ctx context.Context, path, destination, observationID string, private bool) (ExportReceipt, error) {
	if reservedSidecar(path, destination) {
		return ExportReceipt{}, errors.New("environment: export destination is a SQLite sidecar")
	}
	receipt := ExportReceipt{Kind: "public_sqlite", File: destination}
	if observationID != "" {
		if private || !strings.EqualFold(filepath.Ext(destination), ".txt") {
			return ExportReceipt{}, errors.New("environment: raw observations require a .txt destination and cannot be combined with private backup")
		}
		receipt.Kind, receipt.Source = "observation_text", observationID
	} else if private {
		receipt.Kind = "private_backup"
	}
	err := newFile(ctx, destination, func(tmp string) error {
		if observationID != "" {
			name, err := exportObservation(ctx, path, observationID, tmp)
			if err != nil {
				return err
			}
			receipt.Environment = name
		} else {
			if err := exportDatabase(ctx, path, tmp, private); err != nil {
				return err
			}
			if err := withSource(ctx, tmp, func(db *sql.DB) error {
				return errors.Join(db.QueryRowContext(ctx, "SELECT environment FROM metadata").Scan(&receipt.Environment))
			}); err != nil {
				return err
			}
			receipt.Source = receipt.Environment
		}
		f, err := os.Open(tmp)
		if err != nil {
			return fmt.Errorf("environment: read export: %w", err)
		}
		sum := sha256.New()
		receipt.Bytes, err = io.Copy(sum, f)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		receipt.SHA256 = hex.EncodeToString(sum.Sum(nil))
		return ctx.Err()
	})
	if err != nil {
		return ExportReceipt{}, err
	}
	return receipt, nil
}

// SQLite may create or remove these names when opening the source again.
// Compare file identity so that relative paths and directory aliases agree.
func reservedSidecar(path, destination string) bool {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if !strings.HasSuffix(strings.ToLower(destination), suffix) {
			continue
		}
		base, err := os.Stat(destination[:len(destination)-len(suffix)])
		if err != nil {
			return false
		}
		source, err := os.Stat(path)
		return err == nil && os.SameFile(source, base)
	}
	return false
}

func exportDatabase(ctx context.Context, path, tmp string, private bool) error {
	err := withSource(ctx, path, func(db *sql.DB) error {
		if err := checkVersion(ctx, db); err != nil {
			return err
		}
		if private {
			return onlineBackup(ctx, db, tmp)
		}
		return publicCopy(ctx, db, tmp)
	})
	if err != nil {
		return err
	}
	// A distributed snapshot must open on a read-only filesystem without
	// WAL sidecars. Change only the closed staging copy before hashing it.
	db, err := sql.Open("sqlite", fileURI(tmp)+"?mode=rw")
	if err != nil {
		return fmt.Errorf("environment: open export copy: %w", err)
	}
	var mode string
	err = db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode)
	if err == nil && mode != "delete" {
		err = errors.New("environment: export still requires a journal")
	}
	return errors.Join(err, db.Close())
}

// BackupDatabase copies a private SQLite database, including committed WAL pages,
// into a new file. Domain migration can inspect the copy and then Adopt it.
func BackupDatabase(ctx context.Context, source, destination string) error {
	return newFile(ctx, destination, func(tmp string) error {
		return withSource(ctx, source, func(db *sql.DB) error { return onlineBackup(ctx, db, tmp) })
	})
}

func withSource(ctx context.Context, path string, f func(*sql.DB) error) (err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("environment: source: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return disk.ErrUnsafe
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("environment: database path: %w", err)
	}
	db, err := sql.Open("sqlite", fileURI(path)+"?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(10000)")
	if err != nil {
		return fmt.Errorf("environment: source: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return f(db)
}

func onlineBackup(ctx context.Context, db *sql.DB, tmp string) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("environment: backup connection: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	err = conn.Raw(func(driverConn any) (err error) {
		b, ok := driverConn.(interface {
			NewBackup(uri string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("environment: SQLite driver has no backup API")
		}
		cp, err := b.NewBackup(fileURI(tmp))
		if err != nil {
			return fmt.Errorf("environment: backup: %w", err)
		}
		defer func() { err = errors.Join(err, cp.Finish()) }()
		for {
			if err = ctx.Err(); err != nil {
				return err
			}
			more, stepErr := cp.Step(256)
			if stepErr != nil {
				return fmt.Errorf("environment: backup step: %w", stepErr)
			}
			if !more {
				return nil
			}
		}
	})
	return errors.Join(err)
}

func publicCopy(ctx context.Context, src *sql.DB, tmp string) (err error) {
	from, err := src.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("environment: begin export: %w", err)
	}
	defer from.Rollback() //nolint:errcheck // read transaction
	var name string
	if err = from.QueryRowContext(ctx, "SELECT environment FROM metadata").Scan(&name); err != nil {
		return fmt.Errorf("environment: export identity: %w", err)
	}
	dest, err := OpenWriter(ctx, tmp, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dest.Close()) }()
	return dest.Write(ctx, func(to *sql.Tx) error {
		for _, table := range []string{"devices", "collections", "members", "coverage", "observations", "locations", "findings", "plans", "attempts"} {
			projection := "SELECT * FROM v1_" + table
			if table == "locations" {
				table, projection, err = locationProjection(ctx, from)
				if err != nil {
					return err
				}
			}
			if e := copyRows(ctx, from, to, projection, table); e != nil {
				return e
			}
		}
		if e := copyExtensions(ctx, from, to); e != nil {
			return e
		}
		return exec(ctx, to, "UPDATE metadata SET private=0")
	})
}

// Private row IDs must never cross the public export boundary.
func locationProjection(ctx context.Context, from *sql.Tx) (string, string, error) {
	var scoped, tagged bool
	if err := from.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='view' AND name='v2_locations'),
 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='view' AND name='v3_locations')`).Scan(&scoped, &tagged); err != nil {
		return "", "", fmt.Errorf("environment: inspect location scope: %w", err)
	}
	if !scoped {
		return "locations", "SELECT * FROM v1_locations", nil
	}
	const columns = "SELECT NULL,collection_id,device_key,observation_id,subject,kind,location,observed_at,region,vrf,vni"
	if tagged {
		return "scoped_locations", columns + ",vlan FROM v3_locations", nil
	}
	return "scoped_locations", columns + " FROM v2_locations", nil
}

func copyRows(ctx context.Context, from, to *sql.Tx, query, table string) (err error) {
	// table is selected by publicCopy's fixed projection list.
	rows, err := from.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("environment: select view: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("environment: columns: %w", err)
	}
	width := len(columns)
	if table == "scoped_locations" && columns[width-1] == "vlan" {
		width--
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", width), ",")
	stmt, err := to.PrepareContext(ctx, "INSERT INTO "+table+" VALUES("+placeholders+")") //nolint:gosec // table is a fixed core name or a validated projection identifier
	if err != nil {
		return fmt.Errorf("environment: prepare copy: %w", err)
	}
	defer func() { err = errors.Join(err, stmt.Close()) }()
	vals, ptrs := make([]any, len(columns)), make([]any, len(columns))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err = rows.Scan(ptrs...); err != nil {
			return fmt.Errorf("environment: view row: %w", err)
		}
		res, e := stmt.ExecContext(ctx, vals[:width]...)
		if e != nil {
			return fmt.Errorf("environment: copy row: %w", e)
		}
		if width < len(vals) && vals[width] != nil {
			if e := saveVLAN(ctx, to, res, vals[width]); e != nil {
				return e
			}
		}
	}
	return errors.Join(rows.Err())
}

// ExportText writes an exact response's original bytes after checking length and digest.
func ExportText(ctx context.Context, path, observationID, destination string) error {
	if !strings.EqualFold(filepath.Ext(destination), ".txt") {
		return errors.New("environment: output must be a .txt file")
	}
	return newFile(ctx, destination, func(tmp string) error {
		_, err := exportObservation(ctx, path, observationID, tmp)
		return err
	})
}

func exportObservation(ctx context.Context, path, observationID, destination string) (string, error) {
	var raw []byte
	var name, digest string
	var size int
	err := Read(ctx, path, func(db *sql.DB) error {
		return errors.Join(db.QueryRowContext(ctx, `SELECT m.environment,b.body,o.body_sha256,o.bytes FROM observations o JOIN private_outputs p USING(observation_id) JOIN bodies b ON b.digest=p.digest CROSS JOIN metadata m WHERE observation_id=?`, observationID).Scan(&name, &raw, &digest, &size))
	})
	if err != nil {
		return "", err
	}
	if string(evidence.DigestOf(raw)) != digest || len(raw) != size {
		return "", errors.New("environment: evidence digest mismatch")
	}
	return name, errors.Join(os.WriteFile(destination, raw, 0o600))
}

func newFile(ctx context.Context, path string, populate func(string) error) (err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("environment: destination: %w", err)
	}
	if _, e := os.Lstat(path); !errors.Is(e, fs.ErrNotExist) {
		if e != nil {
			return fmt.Errorf("environment: destination: %w", e)
		}
		return fmt.Errorf("environment: destination %w", fs.ErrExist)
	}
	stage, err := os.MkdirTemp(filepath.Dir(path), ".export-*")
	if err != nil {
		return fmt.Errorf("environment: stage: %w", err)
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "data")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("environment: create stage: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("environment: close stage: %w", err)
	}
	if err = populate(f.Name()); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	f, err = os.Open(f.Name())
	if err != nil {
		return fmt.Errorf("environment: reopen stage: %w", err)
	}
	if err = errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Link(f.Name(), path); err != nil {
		return fmt.Errorf("environment: publish export: %w", err)
	}
	return disk.SyncDir(filepath.Dir(path))
}
