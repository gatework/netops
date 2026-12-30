package cli

import (
	"context"
	"encoding/json"
	"os"

	"github.com/gatework/netops/v2/evidence"
)

// publicationPipe is an optional private channel to the scheduler. Never
// scrape user-facing output, or infer a receipt from the latest database row.
func publicationPipe(ctx context.Context, app string) (context.Context, func()) {
	if os.Getenv("GATEWORK_PATROL_PIPE") != "3" {
		return ctx, func() {}
	}
	pipe := os.NewFile(3, "publication")
	if pipe == nil {
		return ctx, func() {}
	}
	info, err := pipe.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		_ = pipe.Close()
		return ctx, func() {}
	}
	ctx, collection := evidence.TrackCollection(ctx, app)
	ctx, ledger := evidence.TrackPublication(ctx, app, "ledger_batch")
	ctx, snapshot := evidence.TrackPublication(ctx, app, "snapshot_id")
	return ctx, func() {
		defer pipe.Close()
		ids := map[string]string{"collection_id": collection(), "ledger_batch": ledger(), "snapshot_id": snapshot()}
		for _, id := range ids {
			if len(id) > 160 {
				return
			}
		}
		_ = json.NewEncoder(pipe).Encode(ids)
	}
}
