package operator

import (
	"context"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/evidence"
)

// WithCollectionProgress attaches request-local observers for native device
// batches and committed evidence references. No device output is exposed.
func (Operation) WithCollectionProgress(ctx context.Context, batchProgress func(completed, total int), published func(module, field, id string)) context.Context {
	return evidence.ObservePublications(batch.Observe(ctx, batchProgress), published)
}
