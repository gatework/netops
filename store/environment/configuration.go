package environment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store/archive"
)

// Configuration returns a verified running configuration for this exact inventory
// identity. Only the canonical text produced by a completed configuration backup
// qualifies. Raw runtime commands cannot substitute for a guarded config read.
// Equal observation times select the greatest collection ID.
func Configuration(ctx context.Context, path string, d device.Device) (archive.Observation, error) {
	key := cache.DeviceKey(d, d.Labels["view"])
	var result archive.Observation
	err := Read(ctx, path, func(db *sql.DB) error {
		var id string
		err := db.QueryRowContext(ctx, `SELECT o.collection_id FROM observations o JOIN private_outputs p USING(observation_id) JOIN coverage c USING(collection_id,device_key)
   WHERE o.device_key=? AND c.dimension='configuration' AND c.status='complete' AND o.status='complete' AND p.command='running-config' AND o.observed_at=c.observed_at
   ORDER BY o.observed_at DESC,o.collection_id DESC LIMIT 1`, key).Scan(&id)
		if err != nil {
			return fmt.Errorf("environment: configuration lookup: %w", err)
		}
		m, err := loadMember(ctx, db, id, key)
		if err != nil {
			return err
		}
		out, ok := m.Capture.Answer("running-config")
		if !ok || !m.Receipt.BatchStored || m.Receipt.DeviceKey() != key || out.RecordedAt.IsZero() || strings.TrimSpace(out.Raw) == "" {
			return errors.New("environment: invalid stored configuration")
		}
		for _, dim := range m.Receipt.Dimensions {
			if dim.Dimension != "configuration" || !dim.Status.Complete() || len(dim.Commands) != 1 {
				continue
			}
			cmd := dim.Commands[0]
			if cmd.Command == out.Command && cmd.Digest == out.Digest() && cmd.ObservedAt.Equal(out.RecordedAt) && cmd.Failure == "" {
				r := m.Receipt.Clone()
				r.Source = cache.SourceStored
				for i := range r.Dimensions {
					r.Dimensions[i].Source = cache.SourceStored
					for j := range r.Dimensions[i].Commands {
						r.Dimensions[i].Commands[j].Source = cache.SourceStored
					}
				}
				result = archive.Observation{Text: out.Raw, Digest: cmd.Digest, RecordedAt: out.RecordedAt, Cached: true, Receipt: &r}
				return nil
			}
		}
		return errors.New("environment: configuration evidence does not match receipt")
	})
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist) {
		return archive.Observation{}, archive.ErrNotFound
	}
	if err != nil {
		return archive.Observation{}, err
	}
	return result, nil
}
