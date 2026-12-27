package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/renameio/v2"

	"github.com/gatework/netops/v2/store/disk"
)

// LatestDir is the stable entry for a tool's collected configuration and
// runtime data. Incremental stores write there directly. Batch collectors
// publish it as a relative link to a finished batch.
func LatestDir(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, "latest")
}

// CollectionBatch keeps the immutable path used to write and replay one run.
type CollectionBatch struct{ *Store }

// NewCollectionBatch creates a private batch without changing latest.
func NewCollectionBatch(root string, at time.Time) (*CollectionBatch, error) {
	if root == "" {
		return nil, errors.New("store: collection directory required")
	}
	s, err := NewBatch(root, at)
	if err != nil {
		return nil, err
	}
	return &CollectionBatch{s}, nil
}

// Publish makes a completed batch visible through latest. If a newer batch
// has already published, its link stays in place and the return path is
// empty. Readers see either the previous or the new target.
func (b *CollectionBatch) Publish(ctx context.Context) (string, error) {
	root, name := filepath.Split(b.Root())
	s, err := Open(root)
	if err != nil {
		return "", err
	}
	lock, err := s.Lock(ctx, "latest", 0)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	latest := LatestDir(root)
	target, err := os.Readlink(latest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "", fmt.Errorf("store: read latest: %w", err)
	case !isBatchName(target):
		return "", fmt.Errorf("%w: unexpected latest target %q", ErrUnsafe, target)
	case target > name:
		return "", nil
	case target == name:
		return latest, disk.SyncDir(s.Root())
	}
	if err := renameio.Symlink(name, latest); err != nil {
		return "", fmt.Errorf("store: publish latest: %w", err)
	}
	return latest, disk.SyncDir(s.Root())
}

func isBatchName(name string) bool {
	base := name
	if len(name) == len(batchTimeFormat)+3 && name[len(batchTimeFormat)] == '_' {
		base = name[:len(batchTimeFormat)]
		if strings.Trim(name[len(batchTimeFormat)+1:], "0123456789") != "" {
			return false
		}
	}
	_, err := time.Parse(batchTimeFormat, base)
	return err == nil
}

// PublishBatchLink publishes a named view into a mixed collection store (for
// example, the last configuration backup next to the runtime snapshots).
func PublishBatchLink(ctx context.Context, root, view, batchDir string) error {
	return PublishBatchLinkIf(ctx, root, view, batchDir, nil)
}

// PublishBatchLinkIf resolves an authoritative ordering under the view lock.
// Passing nil preserves the standalone directory name ordering.
func PublishBatchLinkIf(ctx context.Context, root, view, batchDir string, current func() (bool, error)) error {
	if !isBatchName(filepath.Base(batchDir)) || !filepath.IsLocal(view) || filepath.Base(view) != view || view == "." {
		return ErrUnsafe
	}
	s, err := Open(root)
	if err != nil {
		return err
	}
	l, err := s.Lock(ctx, view, 0)
	if err != nil {
		return err
	}
	defer l.Close()
	link := filepath.Join(s.Root(), view)
	old, err := os.Readlink(link)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		if !isBatchName(filepath.Base(old)) {
			return ErrUnsafe
		}
		if current == nil && filepath.Base(old) > filepath.Base(batchDir) {
			return nil
		}
	}
	if current != nil {
		ok, err := current()
		if err != nil || !ok {
			return err
		}
	}
	rel, err := filepath.Rel(s.Root(), batchDir)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := renameio.Symlink(rel, link); err != nil {
		return err
	}
	return disk.SyncDir(s.Root())
}

// LatestBatch returns the newest batch accepted by a read-only predicate.
// Mutable views, lock files and incomplete batches are excluded.
func LatestBatch(root string, accept func(dir string) (bool, error)) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, e := range slices.Backward(entries) {
		if !e.IsDir() || !isBatchName(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		ok, err := accept(dir)
		if err != nil {
			return "", err
		}
		if ok {
			return dir, nil
		}
	}
	return "", fs.ErrNotExist
}
