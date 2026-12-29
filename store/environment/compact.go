package environment

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// CompactHistory is an explicit offline operation. Callers must stop writers.
// Verify a fresh private backup and check working space before rebuilding pages.
func CompactHistory(ctx context.Context, path, name, backup string) (ExportReceipt, error) {
	var receipt ExportReceipt
	if backup == "" || backup == path {
		return receipt, errors.New("environment: new private backup required")
	}
	if err := CheckHistoryWriter(ctx, path, name); err != nil {
		return receipt, err
	}
	if err := VerifyHistory(ctx, path, name); err != nil {
		return receipt, err
	}
	before, err := generations(path)
	if err != nil {
		return receipt, err
	}
	receipt, err = WriteExport(ctx, path, backup, "", true)
	if err != nil {
		return receipt, err
	}
	if err = VerifyHistory(ctx, backup, name); err != nil {
		return receipt, err
	}
	after, err := generations(path)
	if err != nil {
		return receipt, err
	}
	// A read-only SQLite backup can create an empty WAL sidecar while
	// opening a closed WAL-mode database. No frame was committed.
	if before[1].info == nil && after[1].info != nil && after[1].info.Size() == 0 {
		after[1] = generation{}
	}
	if !sameGenerations(before, after) {
		return receipt, ErrGenerationChanged
	}
	db, err := OpenWriter(ctx, path, name)
	if err != nil {
		return receipt, err
	}
	if err = errors.Join(db.compact(ctx), db.Close()); err != nil {
		return receipt, err
	}
	return receipt, VerifyHistory(ctx, path, name)
}

func (s *DB) compact(ctx context.Context) error {
	checkpoint := func() error {
		var busy, logPages, written int
		if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &written); err != nil {
			return err
		}
		if busy != 0 {
			return errors.New("environment: database in use, stop readers and writers")
		}
		return nil
	}
	if err := checkpoint(); err != nil {
		return err
	}
	size, err := fileBytes(s.path)
	if err != nil {
		return err
	}
	available, err := availableBytes(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	if available/2 < uint64(size) {
		return fmt.Errorf("environment: compact requires twice the database size in free space (%d bytes)", size*2)
	}
	if _, err = s.db.ExecContext(ctx, "VACUUM"); err != nil {
		return err
	}
	return checkpoint()
}
