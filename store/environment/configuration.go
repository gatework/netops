package environment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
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
		failed, err := lastConfigurationFailure(ctx, db, key)
		if err != nil {
			return err
		}
		if failed.Failed() {
			result.Attempt = &failed
		}
		var id string
		err = db.QueryRowContext(ctx, `SELECT o.collection_id FROM observations o JOIN private_outputs p USING(observation_id) JOIN coverage c USING(collection_id,device_key)
   WHERE o.device_key=? AND c.dimension='configuration' AND c.status='complete' AND o.status='complete' AND p.command='running-config' AND o.observed_at=c.observed_at
   ORDER BY o.observed_at DESC,o.collection_id DESC LIMIT 1`, key).Scan(&id)
		if err != nil {
			return fmt.Errorf("environment: configuration lookup: %w", err)
		}
		m, err := loadMember(ctx, db, id, key)
		if err != nil {
			return err
		}
		result, err = storedConfiguration(m, d, key)
		if err == nil {
			result.BatchID = id
		}
		if err == nil && failed.Failed() && !failed.LastAttempt.Before(result.RecordedAt) {
			failed.LastSuccess = result.RecordedAt
			result.Attempt = &failed
		}
		return err
	})
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist) {
		return result, archive.ErrNotFound
	}
	if err != nil {
		return archive.Observation{}, err
	}
	return result, nil
}

func storedConfiguration(m Member, d device.Device, key string) (archive.Observation, error) {
	if m.Receipt.Identity == cache.IdentityMatched && !strings.EqualFold(m.Device.Name, d.Name) {
		return archive.Observation{}, failure.New(failure.CodeDrifted, "configuration identity").Because("identity_mismatch")
	}
	out, ok := m.Capture.Answer("running-config")
	if !ok || out.Identity == cache.IdentityMismatch || !m.Receipt.BatchStored || m.Receipt.DeviceKey() != key || out.RecordedAt.IsZero() || strings.TrimSpace(out.Raw) == "" {
		return archive.Observation{}, errors.New("environment: invalid stored configuration")
	}
	for _, dim := range m.Receipt.Dimensions {
		if dim.Dimension != "configuration" || !dim.Status.Complete() || len(dim.Commands) != 1 {
			continue
		}
		cmd := dim.Commands[0]
		if cmd.Identity != out.Identity || cmd.CollectionID != out.CollectionID || cmd.Command != out.Command || cmd.Digest != out.Digest() || !cmd.ObservedAt.Equal(out.RecordedAt) || cmd.Failure != "" {
			continue
		}
		// Retain only the dimension this read actually used. A fallback
		// remains ineligible for reuse even after a round trip to disk.
		r := m.Receipt.Clone()
		r.Source = cache.SourceStored
		if cmd.Source == cache.SourceFallback {
			r.Source = cache.SourceFallback
		}
		dim.Source, cmd.Source = r.Source, r.Source
		dim.Commands = []cache.CommandReceipt{cmd}
		r.Dimensions = []cache.DimensionReceipt{dim}
		return archive.Observation{Text: out.Raw, Digest: cmd.Digest, RecordedAt: out.RecordedAt, Cached: true, Receipt: &r}, nil
	}
	return archive.Observation{}, errors.New("environment: configuration evidence does not match receipt")
}

// A failed backup has no body and cannot appear in the observations query.
// Keep that failure separate from the last usable configuration. Republishing
// an older body must not reset the freshness clock or hide a later failure.
func lastConfigurationFailure(ctx context.Context, db *sql.DB, key string) (cache.Status, error) {
	var id, stamp string
	err := db.QueryRowContext(ctx, `SELECT c.collection_id,coalesce(nullif(c.finished_at,''),c.started_at)
	FROM members m JOIN collections c USING(collection_id) JOIN coverage v USING(collection_id,device_key)
	WHERE m.device_key=? AND v.dimension='configuration' AND v.status='failed' AND m.failure!=''
	ORDER BY 2 DESC,c.collection_id DESC LIMIT 1`, key).Scan(&id, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return cache.Status{}, nil
	}
	if err != nil {
		return cache.Status{}, fmt.Errorf("environment: configuration failure lookup: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return cache.Status{}, integrityError("invalid_configuration_time")
	}
	m, err := loadMember(ctx, db, id, key)
	if err != nil {
		return cache.Status{}, err
	}
	for _, dim := range m.Receipt.Dimensions {
		if dim.Dimension == "configuration" && len(dim.Commands) == 1 && dim.Commands[0].Command == "running-config" && m.Receipt.Failure.Valid() {
			return cache.Status{LastAttempt: at, Failure: m.Receipt.Failure, Receipt: &m.Receipt}, nil
		}
	}
	return cache.Status{}, nil
}
