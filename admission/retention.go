package admission

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/store/disk"
)

// This is a bounded operational cache. Publication receipts and run history
// live elsewhere and have their own retention policies.
const recentJobs = 128

func prune(ctx context.Context, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var ids []string
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && idPattern.MatchString(id) {
			ids = append(ids, id)
		}
	}
	if len(ids) <= recentJobs {
		return
	}
	lock, err := disk.TryLock(filepath.Join(dir, "retention.lock"))
	if err != nil || lock == nil {
		return
	}
	defer lock.Close()
	var finished []Snapshot
	for _, id := range ids {
		if s, err := Show(ctx, dir, id); err == nil && s.State != "running" {
			finished = append(finished, s)
		}
	}
	slices.SortFunc(finished, func(a, b Snapshot) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	for _, s := range finished[min(recentJobs, len(finished)):] {
		removeFinished(dir, s.JobID)
	}
}

// A job ID is unique and never recycled. Reusable environment, module and
// publication locks must never be unlinked.
func removeFinished(dir, id string) {
	path := filepath.Join(dir, id)
	lock, err := disk.TryReadLock(path + ".lock")
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && lock == nil {
		return
	}
	if lock != nil {
		defer lock.Close()
	}
	if os.Remove(path+".json") == nil {
		_ = os.Remove(path + ".cancel")
		_ = os.Remove(path + ".lock")
	}
}
