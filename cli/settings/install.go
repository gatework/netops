package settings

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gatework/netops/v2/store/disk"
)

// InstallCopy publishes exactly the validated bytes. A hard link from a private
// temporary file provides atomic no-clobber installation even with two writers.
func InstallCopy(ctx context.Context, dest string, body []byte, dryRun, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if info, err := os.Lstat(dest); err == nil {
		if !info.Mode().IsRegular() {
			return disk.ErrUnsafe
		}
		if !replace {
			return fs.ErrExist
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if dryRun {
		return nil
	}
	dir := filepath.Dir(dest)
	if err := disk.PrepareDir(dir); err != nil {
		return err
	}
	if replace {
		_, err := disk.WriteFile(ctx, dest, body)
		return err
	}
	f, err := os.CreateTemp(dir, ".install-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(body)
	if err = errors.Join(err, f.Sync(), f.Close(), ctx.Err()); err != nil {
		return err
	}
	if err = os.Link(f.Name(), dest); err != nil {
		return err
	}
	return disk.SyncDir(dir)
}
