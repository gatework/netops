package admission

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/disk"
)

// register serializes only job creation. A second process must see the first
// process's policy before it can enlarge the range of numbered slot files.
// The guard is never held during device I/O or while waiting for capacity.
func register(ctx context.Context, dir string, next Snapshot) (io.Closer, error) {
	guard, err := disk.Lock(ctx, filepath.Join(dir, "policy.lock"), 0)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	if err := checkPolicies(ctx, dir, next); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, next.JobID+".lock")
	owner, err := disk.TryLock(path)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, failure.New(failure.CodeBusy, "admission")
	}
	if err := save(ctx, dir, next); err != nil {
		_ = owner.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return owner, nil
}

// Only live owners constrain policy. Do not depend on a periodic status
// refresh, the PID, or the readability of historical receipts after a crash.
func checkPolicies(ctx context.Context, dir string, next Snapshot) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".lock")
		if !ok || !idPattern.MatchString(id) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		probe, err := disk.TryReadLock(filepath.Join(dir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // A concurrent prune removed a finished job.
		}
		if err != nil {
			return err
		}
		if probe != nil {
			_ = probe.Close()
			continue
		}
		owner, err := load(ctx, dir, id)
		if err != nil {
			return err
		}
		switch {
		case owner.MaxParallel != next.MaxParallel:
			return failure.New(failure.CodeBusy, "admission").Because("environment_limit_conflict")
		case owner.Module == next.Module && owner.ModuleParallel != next.ModuleParallel:
			return failure.New(failure.CodeBusy, "admission").Because("module_limit_conflict")
		}
	}
	return nil
}
