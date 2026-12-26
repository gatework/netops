package environment

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"modernc.org/sqlite/vfs"
)

// ErrGenerationChanged requires the reader to discard a result that crossed a concurrent commit.
var ErrGenerationChanged = errors.New("environment: database changed during read")

type generation struct {
	info   os.FileInfo
	header []byte
}

type privateEnvironmentKey struct{}

// WithPrivateEnvironment binds all nested environment reads in this request
// to one private store. The guard is checked inside each stable read, even
// when a domain reopens the file after a different domain inspected it.
func WithPrivateEnvironment(ctx context.Context, name string) context.Context {
	if prior, ok := ctx.Value(privateEnvironmentKey{}).(string); ok && prior != name {
		name = ""
	}
	return context.WithValue(ctx, privateEnvironmentKey{}, name)
}

func checkPrivate(ctx context.Context, db *sql.DB, name string) error {
	if !validName.MatchString(name) {
		return ErrReplayUnavailable
	}
	var ok bool
	if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM metadata)=1 AND EXISTS(SELECT 1 FROM metadata WHERE environment=? AND private=1)", name).Scan(&ok); err != nil {
		return fmt.Errorf("environment: verify identity: %w", err)
	}
	if !ok {
		return ErrReplayUnavailable
	}
	return nil
}

// Read uses a read-only SQLite VFS with the WAL index in memory. Neither a closed
// WAL database nor an active WAL needs a writable -shm file. The VFS does not
// lock a concurrent writer, so discard any result spanning a file-generation change.
func Read(ctx context.Context, path string, query func(*sql.DB) error) error {
	return ReadSQLite(ctx, path, func(db *sql.DB) error {
		if err := checkVersion(ctx, db); err != nil {
			return err
		}
		if name, ok := ctx.Value(privateEnvironmentKey{}).(string); ok {
			if err := checkPrivate(ctx, db, name); err != nil {
				return err
			}
		}
		return query(db)
	})
}

// ReadSQLite opens a private native SQLite file with the same no-write VFS used
// for environment views. This supports migration and pre-existing domain archives.
func ReadSQLite(ctx context.Context, path string, query func(*sql.DB) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("sqlite: %w", err)
	}
	before, err := generations(path)
	if err != nil {
		return err
	}
	if before[0].info == nil {
		return fmt.Errorf("environment: read: %w", fs.ErrNotExist)
	}
	if before[2].info != nil {
		return errors.New("sqlite: rollback journal present; retry after the writer completes recovery")
	}
	readErr := readView(ctx, path, before[1].info == nil, query)
	after, err := generations(path)
	if err != nil {
		return err
	}
	if !sameGenerations(before, after) {
		return ErrGenerationChanged
	}
	return readErr
}

func readView(ctx context.Context, path string, noWAL bool, query func(*sql.DB) error) (err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("sqlite: open data directory: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	name, view, err := vfs.New(root.FS())
	if err != nil {
		return fmt.Errorf("sqlite: register read-only view: %w", err)
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	// Large historical joins may need temporary B-trees. The read-only VFS
	// cannot create their backing files, so keep each connection's scratch in memory.
	dsn := "file:" + url.PathEscape(filepath.Base(path)) + "?vfs=" + url.QueryEscape(name) + "&_pragma=locking_mode(EXCLUSIVE)&_pragma=query_only(ON)&_pragma=temp_store(MEMORY)"
	// A closed WAL-mode database has no log. Permit only this generation to open without
	// a journal file. A WAL appearing during the query invalidates the result.
	if noWAL {
		dsn += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("sqlite: open read-only database: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlite: connect read-only: %w", err)
	}
	return query(db)
}

func generations(path string) (out [3]generation, err error) {
	for i, suffix := range []string{"", "-wal", "-journal"} {
		name := path + suffix
		info, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("sqlite: inspect %s: %w", filepath.Base(name), err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return out, fmt.Errorf("sqlite: expected a private regular %s", filepath.Base(name))
		}
		f, err := os.Open(name)
		if err != nil {
			return out, fmt.Errorf("sqlite: open %s: %w", filepath.Base(name), err)
		}
		header := make([]byte, min(info.Size(), 100))
		_, err = io.ReadFull(f, header)
		if err = errors.Join(err, f.Close()); err != nil {
			return out, fmt.Errorf("sqlite: read generation: %w", err)
		}
		out[i] = generation{info, header}
	}
	return out, nil
}

func sameGenerations(a, b [3]generation) bool {
	for i, x := range a {
		y := b[i]
		if x.info == nil || y.info == nil {
			if x.info != y.info {
				return false
			}
			continue
		}
		if !os.SameFile(x.info, y.info) || x.info.Size() != y.info.Size() || !x.info.ModTime().Equal(y.info.ModTime()) || !bytes.Equal(x.header, y.header) {
			return false
		}
	}
	return true
}
