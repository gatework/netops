package admission

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gatework/netops/v2/store/disk"
)

// Retry state belongs to one environment and exclusive publication domain.
// Only failed device identity hashes and times survive the job. Do not use
// the time of a skipped request to renew an existing retry interval.
type retryKey struct{}
type retryState struct {
	mu        sync.Mutex
	path      string
	after     time.Duration
	automatic bool
	changed   bool
	failed    map[string]time.Time
}

// Refresh binds an authorized collection to its publisher's retry history.
// Call after Begin and flush before releasing the exclusive publication lock.
func Refresh(ctx context.Context, after time.Duration, automatic bool) (context.Context, func(), error) {
	j := currentJob(ctx)
	if j == nil || after <= 0 {
		return ctx, func() {}, nil
	}
	publication := j.snapshot().Publication
	if publication == "" {
		return ctx, func() {}, nil
	}
	r := &retryState{after: after, automatic: automatic, path: filepath.Join(j.dir, "retry-"+publication+".state"), failed: map[string]time.Time{}}
	data, _, err := disk.ReadFile(ctx, r.path, 16<<20)
	if err == nil {
		if json.Unmarshal(data, &r.failed) != nil || r.failed == nil {
			return ctx, nil, errors.New("admission: invalid retry history")
		}
		now := time.Now()
		for k, stamp := range r.failed {
			if stamp.After(now) || now.Sub(stamp) >= after {
				delete(r.failed, k)
				r.changed = true
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ctx, nil, err
	}
	return context.WithValue(ctx, retryKey{}, r), sync.OnceFunc(r.flush), nil
}

// RetryFailure returns the last real failure. A manual refresh bypasses the
// interval, but its outcome still supersedes the previous connection attempt.
func RetryFailure(ctx context.Context, key string) (time.Time, time.Duration) {
	r, _ := ctx.Value(retryKey{}).(*retryState)
	if r == nil || !r.automatic {
		return time.Time{}, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed[key], r.after
}

// RecordConnection is called for actual attempts only. Cancellation by the
// operator does not mean a device is down.
func RecordConnection(ctx context.Context, key string, err error) {
	r, _ := ctx.Value(retryKey{}).(*retryState)
	if r == nil || errors.Is(err, context.Canceled) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.failed[key] = time.Now().UTC()
		r.changed = true
	} else if _, ok := r.failed[key]; ok {
		delete(r.failed, key)
		r.changed = true
	}
}

// Like the job heartbeat this is a best-effort operational cache. The
// authoritative collection receipts and their publication are independent.
func (r *retryState) flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.changed {
		return
	}
	if len(r.failed) == 0 {
		_ = os.Remove(r.path)
		return
	}
	if raw, err := json.Marshal(r.failed); err == nil {
		_, _ = disk.WriteFile(context.Background(), r.path, raw)
	}
}
