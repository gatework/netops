package disk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/renameio/v2"
)

// ErrUnsafe reports a file or directory that is not private to the current
// user, is not of the expected kind, or exceeds a bound.
var ErrUnsafe = errors.New("disk: unsafe file")

// Receipt reports how far a replacement progressed. A failed write may
// still be Committed: the new content is visible but the directory entry
// was not synchronized.
type Receipt struct {
	Path      string `json:"path"`
	Committed bool   `json:"committed"`
	Durable   bool   `json:"durable"`
}

// WriteFile atomically replaces path with body (mode 0600) and synchronizes
// the parent directory. The parent must exist.
func WriteFile(ctx context.Context, path string, body []byte) (Receipt, error) {
	r := Receipt{Path: path}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if err := replaceFile(path, body); err != nil {
		return r, fmt.Errorf("disk: replace %s: %w", filepath.Base(path), err)
	}
	r.Committed = true
	if err := SyncDir(filepath.Dir(path)); err != nil {
		return r, err
	}
	r.Durable = true
	return r, nil
}

// Stage next to the destination. This keeps bytes on the same filesystem
// and avoids renameio probing the system temporary directory on every write.
// TempFile uses private permissions even when replacing an older shared file.
func replaceFile(path string, body []byte) (err error) {
	f, err := renameio.TempFile(filepath.Dir(path), path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Cleanup()) }()
	if _, err := f.Write(body); err != nil {
		return err
	}
	return f.CloseAtomicallyReplace()
}

// ReadFile reads a regular file of at most limit bytes and returns its
// SHA-256 in hex. A missing file wraps fs.ErrNotExist.
func ReadFile(ctx context.Context, path string, limit int64) (body []byte, sha string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%w: %s is not a regular file", ErrUnsafe, filepath.Base(path))
	}
	if info.Size() > limit {
		return nil, "", fmt.Errorf("%w: %s exceeds %d bytes", ErrUnsafe, filepath.Base(path), limit)
	}
	body, err = io.ReadAll(io.LimitReader(f, min(limit, math.MaxInt64-1)+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(body)) > limit {
		return nil, "", fmt.Errorf("%w: %s exceeds %d bytes", ErrUnsafe, filepath.Base(path), limit)
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), ctx.Err()
}

// OpenAppend opens (creating with mode 0600) a private append-only file. It
// refuses symbolic links and files that others can read or write.
func OpenAppend(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrUnsafe, filepath.Base(path))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.Join(fmt.Errorf("%w: %s is not private", ErrUnsafe, filepath.Base(path)), err, f.Close())
	}
	return f, nil
}

// PrepareDir creates dir and its missing parents with mode 0700 and checks
// that dir is a directory owned by the current user and not writable by
// others.
func PrepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return checkPrivate(dir)
}

// CheckPrivate verifies the permissions of an existing private directory.
func CheckPrivate(dir string) error { return checkPrivate(dir) }

// SyncDir flushes the directory entry list of dir.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(syncDir(d), d.Close())
}

// Lock acquires the exclusive cross-process lock file at path, waiting up
// to timeout (zero means five seconds). Close releases it.
func Lock(ctx context.Context, path string, timeout time.Duration) (io.Closer, error) {
	return lock(ctx, path, timeout, (*flock.Flock).TryLockContext)
}

// LockShared permits concurrent readers while excluding Lock on the same path.
func LockShared(ctx context.Context, path string, timeout time.Duration) (io.Closer, error) {
	return lock(ctx, path, timeout, (*flock.Flock).TryRLockContext)
}

func lock(ctx context.Context, path string, timeout time.Duration, try func(*flock.Flock, context.Context, time.Duration) (bool, error)) (io.Closer, error) {
	if err := checkLock(path); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l := flock.New(path, flock.SetPermissions(0o600))
	ok, err := try(l, ctx, 50*time.Millisecond)
	switch {
	case err != nil:
		return nil, fmt.Errorf("disk: lock %s: %w", filepath.Base(path), err)
	case !ok:
		return nil, fmt.Errorf("disk: lock %s: %w", filepath.Base(path), context.DeadlineExceeded)
	}
	return l, nil
}

// Lock satisfies io.Closer through Close; the compile-time check keeps the
// flock dependency honest.
var _ io.Closer = (*flock.Flock)(nil)

// TryLock attempts Lock without waiting. A nil lock and nil error means the
// file is busy. Never unlink a reusable slot file, even after closing it.
func TryLock(path string) (io.Closer, error) {
	return tryLock(path, (*flock.Flock).TryLock)
}

// TryReadLock inspects an existing owner's lock without creating a file.
// Concurrent observers never block each other.
func TryReadLock(path string) (io.Closer, error) {
	return tryLock(path, (*flock.Flock).TryRLock, flock.SetFlag(os.O_RDONLY))
}

func tryLock(path string, try func(*flock.Flock) (bool, error), opt ...flock.Option) (io.Closer, error) {
	if err := checkLock(path); err != nil {
		return nil, err
	}
	l := flock.New(path, append(opt, flock.SetPermissions(0o600))...)
	ok, err := try(l)
	if err != nil || !ok {
		return nil, err
	}
	return l, nil
}

func checkLock(path string) error {
	info, statErr := os.Lstat(path)
	switch {
	case statErr == nil && !info.Mode().IsRegular():
		return fmt.Errorf("%w: lock must be a regular file", ErrUnsafe)
	case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
		return statErr
	}
	return nil
}
