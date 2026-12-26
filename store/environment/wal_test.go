package environment

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestBusyWALSwitch(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "env.sqlite")
	open := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", fileURI(path)+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	owner, writer := open(), open()
	ctx := t.Context()
	if _, err := owner.ExecContext(ctx, "CREATE TABLE item(id INTEGER); BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	var mode string
	switchMode := func(ctx context.Context) error {
		return writer.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode)
	}

	// The reserved lock makes the first attempt busy without depending on timing.
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := 0
	err := retryBusy(canceled, func(ctx context.Context) error {
		calls++
		err := switchMode(ctx)
		cancel()
		return err
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled switch: calls = %d, error = %v", calls, err)
	}

	calls = 0
	err = retryBusy(ctx, func(ctx context.Context) error {
		calls++
		err := switchMode(ctx)
		if calls == 1 {
			if _, releaseErr := owner.ExecContext(ctx, "ROLLBACK"); releaseErr != nil {
				t.Fatal(releaseErr)
			}
		}
		return err
	})
	if err != nil || calls != 2 || mode != "wal" {
		t.Fatalf("contended switch: calls = %d, mode = %q, error = %v", calls, mode, err)
	}
}

func TestBusyRetryPreservesOtherErrors(t *testing.T) {
	t.Parallel()
	problem := errors.New("database is locked (5) (SQLITE_BUSY)")
	calls := 0
	err := retryBusy(t.Context(), func(context.Context) error {
		calls++
		return problem
	})
	if !errors.Is(err, problem) || calls != 1 {
		t.Fatalf("calls = %d, error = %v", calls, err)
	}
}
