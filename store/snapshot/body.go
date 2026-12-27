package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/v2/store/disk"
)

// Size the retained string from the open regular file. Never trust a sidecar
// size for allocation. A legacy duplicate needs its digest but no second body.
func readBodyFile(ctx context.Context, path string, declared *int, retain bool) (body, digest string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	size := info.Size()
	if !info.Mode().IsRegular() || size < 0 || size > MaxOutput {
		return "", "", fmt.Errorf("%w: invalid snapshot body %s", disk.ErrUnsafe, filepath.Base(path))
	}
	if declared != nil && int64(*declared) != size {
		return "", "", ErrCorrupt
	}
	return readSizedBody(ctx, f, int(size), retain)
}

// Read exactly the stat size and probe one additional byte for growth. Read
// into a bounded buffer, hash the raw bytes and store them only once.
func readSizedBody(ctx context.Context, f *os.File, size int, retain bool) (string, string, error) {
	var body strings.Builder
	if retain {
		body.Grow(size)
	}
	h := sha256.New()
	var buf [32 << 10]byte
	for left := size; left > 0; {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		n, err := f.Read(buf[:min(left, len(buf))])
		if errors.Is(err, io.EOF) {
			return "", "", ErrCorrupt
		}
		if err != nil {
			return "", "", err
		}
		if n == 0 {
			return "", "", io.ErrNoProgress
		}
		_, _ = h.Write(buf[:n])
		if retain {
			_, _ = body.Write(buf[:n])
		}
		left -= n
	}
	n, err := f.Read(buf[:1])
	if n != 0 {
		return "", "", ErrCorrupt
	}
	if !errors.Is(err, io.EOF) {
		return "", "", errors.Join(ErrCorrupt, err)
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	var sum [sha256.Size]byte
	return body.String(), hex.EncodeToString(h.Sum(sum[:0])), nil
}
