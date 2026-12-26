package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// PrepareDatabase creates an empty SQLite database when missing and
// validates private database and sidecar files before a writer opens it.
func PrepareDatabase(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		if err := errors.Join(f.Close(), SyncDir(filepath.Dir(path))); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("disk: create: %w", err)
	}
	return CheckDatabase(path)
}

// CheckDatabase checks the SQLite database and any sidecars without creating files.
func CheckDatabase(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("disk: stat: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%w: %s", ErrUnsafe, filepath.Base(path+suffix))
		}
	}
	return nil
}
