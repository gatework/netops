package archive

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

// Writers lock the device first, then take a shared root lock during
// publication. Prune holds only the exclusive root lock. A network fetch
// never holds the root lock and must reload the index before committing.
const archiveLock = "archive-publication"

// Retention keeps the newest Keep versions of each device plus the newest
// version of each of the last Daily days. The latest version is always kept.
type Retention struct {
	Keep  int
	Daily int
}

// Prune validates all references before applying retention or deleting any
// unreferenced object. It returns the number of versions dropped.
func (a *Archive) Prune(ctx context.Context, r Retention, now time.Time) (int, error) {
	if r.Keep < 0 || r.Daily < 0 || int64(r.Daily) > math.MaxInt64/int64(24*time.Hour) {
		return 0, errors.New("archive: invalid retention")
	}
	lock, err := a.st.Lock(ctx, archiveLock, lockWait)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	shards, err := archiveEntries(filepath.Join(a.st.Root(), "objects"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	for _, shard := range shards {
		if len(shard.Name()) == 2 && !shard.IsDir() {
			return 0, store.ErrUnsafe
		}
	}
	ids, err := a.devices(ctx, true)
	if err != nil {
		return 0, err
	}
	live := map[evidence.Digest]bool{}
	dropped := 0
	for _, id := range ids {
		n, err := a.pruneDevice(ctx, id, r, now, live)
		if err != nil {
			return dropped, err
		}
		dropped += n
	}
	return dropped, a.sweep(ctx, live, shards)
}

// A first failed refresh has a receipt but no successful version.
func (idx index) valid() bool {
	if idx.Schema != Schema || idx.Device == "" {
		return false
	}
	if st := idx.Attempt; st != nil && (st.LastAttempt.IsZero() || st.Receipt == nil || st.Receipt.DeviceKey() != idx.Device || st.Receipt.Device.Validate() != nil) {
		return false
	}
	if p := idx.Proof; p != nil {
		if len(idx.Versions) == 0 || p.Command != "running-config" || p.Source != cache.SourceCollected || p.Failure != "" ||
			!p.ObservedAt.Equal(idx.Checked) || p.Digest != idx.Versions[len(idx.Versions)-1].Digest ||
			p.CollectionID == "" || !p.Identity.Valid() || p.Identity == evidence.IdentityMismatch {
			return false
		}
	}
	if len(idx.Versions) == 0 {
		return idx.Checked.IsZero() && idx.Attempt != nil && idx.Attempt.Failed()
	}
	var prev config.Version
	for _, v := range idx.Versions {
		if v.Seq <= prev.Seq || v.Seq == math.MaxInt || v.At.IsZero() || v.At.Before(prev.At) || v.At.After(idx.Checked) || !v.Digest.Valid() || !v.Normalized.Valid() || v.Bytes < 0 || v.Bytes > MaxConfig {
			return false
		}
		prev = v
	}
	return true
}

func archiveEntries(dir string) ([]os.DirEntry, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, store.ErrUnsafe
	}
	return os.ReadDir(dir)
}

func regular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return store.ErrUnsafe
	}
	return nil
}

func (a *Archive) devices(ctx context.Context, verify bool) ([]string, error) {
	entries, err := archiveEntries(filepath.Join(a.st.Root(), "devices"))
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	checked := map[evidence.Digest]int{}
	for _, entry := range entries {
		if !entry.IsDir() {
			return nil, store.ErrUnsafe
		}
		var idx index
		rel := "devices/" + entry.Name() + "/index.json"
		if err := regular(filepath.Join(a.st.Root(), rel)); err != nil {
			return nil, err
		}
		if err := a.st.ReadJSON(ctx, rel, 0, &idx); err != nil {
			return nil, err
		}
		if !idx.valid() || rel != indexPath(idx.Device) {
			return nil, fmt.Errorf("archive: invalid index %s", rel)
		}
		if len(idx.Versions) == 0 {
			continue
		}
		if verify {
			if err := a.verifyObjects(ctx, idx, checked); err != nil {
				return nil, err
			}
		}
		ids = append(ids, idx.Device)
	}
	slices.Sort(ids)
	return ids, ctx.Err()
}

func (a *Archive) verifyObjects(ctx context.Context, idx index, checked map[evidence.Digest]int) error {
	for _, v := range idx.Versions {
		if size, ok := checked[v.Digest]; ok {
			if size != v.Bytes {
				return errors.New("archive: conflicting object lengths")
			}
			continue
		}
		if err := regular(filepath.Join(a.st.Root(), objectPath(v.Digest))); err != nil {
			return err
		}
		body, err := a.readObject(ctx, v.Digest)
		if err != nil {
			return err
		}
		if len(body) != v.Bytes {
			return errors.New("archive: object length mismatch")
		}
		checked[v.Digest] = len(body)
	}
	return nil
}

func (a *Archive) pruneDevice(ctx context.Context, id string, r Retention, now time.Time, live map[evidence.Digest]bool) (int, error) {
	idx, err := a.index(ctx, id)
	if err != nil {
		return 0, err
	}
	keep := map[int]bool{}
	n := len(idx.Versions)
	for i := max(0, n-max(r.Keep, 1)); i < n; i++ {
		keep[i] = true
	}
	days := map[string]bool{}
	for i := n - 1; i >= 0; i-- {
		v := idx.Versions[i]
		day := v.At.Format(time.DateOnly)
		if r.Daily > 0 && now.Sub(v.At) <= time.Duration(r.Daily)*24*time.Hour && !days[day] {
			days[day] = true
			keep[i] = true
		}
	}
	kept := make([]config.Version, 0, len(keep))
	for i, v := range idx.Versions {
		if keep[i] {
			kept = append(kept, v)
			live[v.Digest] = true
		}
	}
	dropped := n - len(kept)
	if dropped > 0 {
		idx.Versions = kept
		if err := a.writeIndex(ctx, idx); err != nil {
			return 0, err
		}
	}
	return dropped, nil
}

func (a *Archive) sweep(ctx context.Context, live map[evidence.Digest]bool, shards []os.DirEntry) error {
	if len(shards) == 0 {
		return ctx.Err()
	}
	root := filepath.Join(a.st.Root(), "objects")
	objectsRoot, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer objectsRoot.Close()
	for _, shard := range shards {
		if !shard.IsDir() || len(shard.Name()) != 2 {
			continue
		}
		objects, err := os.ReadDir(filepath.Join(root, shard.Name()))
		if err != nil {
			return err
		}
		for _, obj := range objects {
			if err := ctx.Err(); err != nil {
				return err
			}
			d := evidence.Digest(obj.Name())
			if !obj.Type().IsRegular() || !d.Valid() || string(d[:2]) != shard.Name() || live[d] {
				continue
			}
			if err := objectsRoot.Remove(filepath.Join(shard.Name(), obj.Name())); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
