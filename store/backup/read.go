package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

const manifestLimit = 64 << 20

// ReadTarget reads the canonical file written by Save for one device and
// verifies the bytes against an independently recorded configuration digest.
func ReadTarget(ctx context.Context, dir string, d device.Device, digest evidence.Digest) (string, error) {
	body, _, err := read(ctx, dir, Target(d).File, configLimit)
	if err != nil {
		return "", err
	}
	if evidence.DigestOf(body) != digest {
		return "", ErrIntegrity
	}
	return string(body), nil
}

// read opens a regular file within root. Checking the opened inode against the
// directory entry also rejects replacements during open.
func read(ctx context.Context, root, name string, limit int64) ([]byte, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	info, err := os.Lstat(filepath.Join(root, name))
	if err != nil {
		return nil, time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, time.Time{}, fmt.Errorf("%w: backup: expected a regular file", fs.ErrInvalid)
	}
	f, err := os.OpenInRoot(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, time.Time{}, fmt.Errorf("%w: backup: entry changed during open", fs.ErrInvalid)
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	if !os.SameFile(info, st) || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, time.Time{}, fmt.Errorf("%w: backup: file changed or exceeds size limit", fs.ErrInvalid)
	}
	// Read one extra byte to detect growth after Stat while accepting MaxInt64.
	reader := io.LimitReader(f, min(limit, math.MaxInt64-1)+1)
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, time.Time{}, err
	}
	if int64(len(body)) > limit {
		return nil, time.Time{}, fmt.Errorf("%w: backup: file exceeds size limit", fs.ErrInvalid)
	}
	return body, st.ModTime(), ctx.Err()
}
