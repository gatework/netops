package patrol

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/disk"
)

// SkippedSlot is independent of both published evidence and retry clocks.
type SkippedSlot struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// IsDispatchSkip distinguishes pre-dispatch refusals from collection attempts.
func IsDispatchSkip(reason string) bool {
	switch reason {
	case "backoff", "publication_timeout", "publication_cancelled", "policy_changed", "history_error":
		return true
	}
	return false
}

func skipPath(dir, job string) (string, error) {
	if !filepath.IsLocal(job) || filepath.Base(job) != job {
		return "", disk.ErrUnsafe
	}
	path := filepath.Join(dir, job+".skip-v1.json")
	return path, bootstrap.CheckManagedPath(dir, path)
}

// RecordSkip keeps one slot per job. The project scheduler serializes dispatch.
func RecordSkip(ctx context.Context, dir, env, job string, scope evidence.Digest, s SkippedSlot) error {
	path, err := skipPath(dir, job)
	if err != nil || s.At.IsZero() || !IsDispatchSkip(s.Reason) || env == "" || scope == "" {
		return disk.ErrUnsafe
	}
	a := []Round{{Environment: env, Job: job, Scope: string(scope), At: s.At, State: s.Reason}}
	data, err := json.Marshal(journal{1, a, checksum(a)})
	if err != nil {
		return err
	}
	_, err = disk.WriteFile(ctx, path, data)
	return err
}

// LastSkip only returns a slot matching the supplied environment and scope.
func LastSkip(ctx context.Context, dir, env, job string, scope evidence.Digest) (SkippedSlot, error) {
	path, err := skipPath(dir, job)
	if err != nil {
		return SkippedSlot{}, err
	}
	b, _, err := disk.ReadFile(ctx, path, 8192)
	if errors.Is(err, fs.ErrNotExist) {
		return SkippedSlot{}, nil
	}
	if err != nil {
		return SkippedSlot{}, err
	}
	var log journal
	if json.Unmarshal(b, &log) != nil || log.Version != 1 || len(log.Entries) != 1 || log.Digest != checksum(log.Entries) {
		return SkippedSlot{}, disk.ErrUnsafe
	}
	r := log.Entries[0]
	if r.Job != job || r.Environment != env || r.At.IsZero() || !IsDispatchSkip(r.State) {
		return SkippedSlot{}, disk.ErrUnsafe
	}
	if r.Scope != string(scope) {
		return SkippedSlot{}, nil
	}
	return SkippedSlot{r.At, r.State}, nil
}
