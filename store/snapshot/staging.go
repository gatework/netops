package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/gatework/netops/v2/capture"
)

// Bound extra file descriptors across all concurrent devices in this process.
// When all helpers are busy the current writer continues synchronously.
var stagingHelpers = semaphore.NewWeighted(8)

// writeFreshOutputs is used only in the new, empty 0700 directory created by
// writeGeneration. The directory is not a device address, backup or published
// path. Join all writes before writeGeneration syncs it once and renames it.
func writeFreshOutputs(ctx context.Context, dir string, c capture.Capture, scope exportScope) error {
	group, work := errgroup.WithContext(ctx)
	var direct error
	for i, o := range c.Outputs {
		if work.Err() != nil {
			break
		}
		write := func() error {
			base := filepath.Join(dir, outputName(i+1, o.Command))
			body, err := encodeSidecar(base, c, o, scope)
			if err != nil {
				return err
			}
			if err := writeFreshFile(work, base+".txt", o.Raw); err != nil {
				return err
			}
			return writeFreshFile(work, base+".json", string(body))
		}
		if len(c.Outputs) > 1 && stagingHelpers.TryAcquire(1) {
			group.Go(func() error {
				defer stagingHelpers.Release(1)
				return write()
			})
		} else if direct = write(); direct != nil {
			break
		}
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return errors.Join(direct, ctx.Err())
}

// Never truncate or follow an existing entry, including a hard link. Data
// still has a synchronization barrier per file. Only parent-directory sync
// is shared across unpublished outputs. Failed generations are discarded.
func writeFreshFile(ctx context.Context, path, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("snapshot: create staged file: %w", err)
	}
	if _, err = f.WriteString(body); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("snapshot: write staged file: %w", err)
	}
	return nil
}
