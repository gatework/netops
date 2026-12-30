package environment

import (
	"context"
	"database/sql"
	"encoding/json"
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

// A batch holds only per-device references. Bodies are fetched on demand by
// the caller's bounded workers, verified and released with the individual read.
type configurationRef struct{ success, failed, stamp string }
type configurationView struct {
	db   *sql.DB
	refs map[string]configurationRef
}
type configurationKey struct {
	path, environment string
	private           bool
}

func viewKey(ctx context.Context, path string) configurationKey {
	name, private := ctx.Value(privateEnvironmentKey{}).(string)
	return configurationKey{path, name, private}
}

// WithConfigurationView runs fn once with a request-scoped, read-only SQLite
// view for Configuration. Targets are lookup hints, never an authorization
// boundary. Additional archived peers use the same view. Do not retain the
// derived context. Discard all results on ErrGenerationChanged.
func WithConfigurationView(ctx context.Context, path string, targets []device.Device, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := viewKey(ctx, path)
	if _, ok := ctx.Value(key).(configurationView); ok {
		return fn(ctx)
	}
	opened := false
	err := Read(ctx, path, func(db *sql.DB) error {
		opened = true
		keys := make([]string, len(targets))
		for i, d := range targets {
			keys[i] = cache.DeviceKey(d, d.Labels["view"])
		}
		refs, err := configurationRefs(ctx, db, keys)
		if err != nil {
			return err
		}
		return fn(context.WithValue(ctx, key, configurationView{db, refs}))
	})
	if !opened && errors.Is(err, fs.ErrNotExist) {
		// An absent database remains absent for this invocation. File
		// archives may still be available, without creating a SQLite file.
		return fn(context.WithValue(ctx, key, configurationView{}))
	}
	return err
}

func configurationRefs(ctx context.Context, db *sql.DB, keys []string) (map[string]configurationRef, error) {
	if len(keys) == 0 {
		return map[string]configurationRef{}, nil
	}
	names, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	// Both lookups use the device-key indexes. Keep failures independent
	// of the latest verified body so an unsuccessful refresh stays visible.
	rows, err := db.QueryContext(ctx, `WITH selected(k) AS (SELECT value FROM json_each(?)),
    refs AS (SELECT k,
     (SELECT o.collection_id FROM observations o JOIN private_outputs p USING(observation_id) JOIN coverage c USING(collection_id,device_key)
      WHERE o.device_key=k AND c.dimension='configuration' AND c.status='complete' AND o.status='complete' AND p.command='running-config' AND o.observed_at=c.observed_at
      ORDER BY o.observed_at DESC,o.collection_id DESC LIMIT 1) AS success,
     (SELECT c.collection_id FROM members m JOIN collections c USING(collection_id) JOIN coverage v USING(collection_id,device_key)
      WHERE m.device_key=k AND v.dimension='configuration' AND v.status='failed' AND m.failure!=''
      ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC LIMIT 1) AS failed
     FROM selected)
    SELECT k,coalesce(success,''),coalesce(c.collection_id,''),coalesce(nullif(c.finished_at,''),c.started_at,'')
    FROM refs LEFT JOIN collections c ON c.collection_id=refs.failed`, string(names))
	if err != nil {
		return nil, fmt.Errorf("environment: configuration lookup: %w", err)
	}
	defer rows.Close()
	refs := make(map[string]configurationRef, len(keys))
	for rows.Next() {
		var key string
		var ref configurationRef
		if err := rows.Scan(&key, &ref.success, &ref.failed, &ref.stamp); err != nil {
			return nil, err
		}
		refs[key] = ref
	}
	return refs, rows.Err()
}

// Configuration returns a verified running configuration for this exact inventory
// identity. Only the canonical text produced by a completed configuration backup
// qualifies. Raw runtime commands cannot substitute for a guarded config read.
// Equal observation times select the greatest collection ID.
func Configuration(ctx context.Context, path string, d device.Device) (archive.Observation, error) {
	if err := ctx.Err(); err != nil {
		return archive.Observation{}, err
	}
	view, ok := ctx.Value(viewKey(ctx, path)).(configurationView)
	if !ok {
		var result archive.Observation
		err := WithConfigurationView(ctx, path, []device.Device{d}, func(ctx context.Context) error {
			var err error
			result, err = Configuration(ctx, path, d)
			return err
		})
		if err != nil && !errors.Is(err, archive.ErrNotFound) {
			return archive.Observation{}, err
		}
		return result, err
	}
	if view.db == nil {
		return archive.Observation{}, archive.ErrNotFound
	}
	key := cache.DeviceKey(d, d.Labels["view"])
	ref, ok := view.refs[key]
	if !ok {
		refs, err := configurationRefs(ctx, view.db, []string{key})
		if err != nil {
			return archive.Observation{}, err
		}
		ref = refs[key]
	}
	failed, err := lastConfigurationFailure(ctx, view.db, key, ref)
	if err != nil {
		return archive.Observation{}, err
	}
	if ref.success == "" {
		var result archive.Observation
		if failed.Failed() {
			result.Attempt = &failed
		}
		return result, archive.ErrNotFound
	}
	m, err := loadMemberFor(ctx, view.db, ref.success, key, &memberSelection{commands: []string{"running-config"}})
	if err != nil {
		return archive.Observation{}, err
	}
	result, err := storedConfiguration(m.Member, d, key)
	if err != nil {
		return archive.Observation{}, err
	}
	result.BatchID = ref.success
	if failed.Failed() {
		// A legacy or future body still supports offline inspection, but
		// cannot supersede a failed refresh or establish its last success.
		if !result.HasVerifiedObservation(time.Now()) {
			result.Attempt = &failed
		} else if !failed.LastAttempt.Before(result.RecordedAt) {
			failed.LastSuccess = result.RecordedAt
			result.Attempt = &failed
		}
	}
	return result, nil
}

func storedConfiguration(m Member, d device.Device, key string) (archive.Observation, error) {
	if m.Receipt.IdentityConflict() || m.Receipt.Identity == cache.IdentityMatched && !strings.EqualFold(m.Device.Name, d.Name) {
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
		if cmd.Source == cache.SourceFallback || cmd.Source == cache.SourceReused {
			r.Source = cmd.Source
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
func lastConfigurationFailure(ctx context.Context, db *sql.DB, key string, ref configurationRef) (cache.Status, error) {
	if ref.failed == "" {
		return cache.Status{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, ref.stamp)
	if err != nil {
		return cache.Status{}, integrityError("invalid_configuration_time")
	}
	// A failed attempt contributes metadata only. Keep its identity failure
	// visible alongside the separately verified earlier configuration, even
	// when the failed member would be ineligible for a scoped body read.
	receipt, err := ReadReceipt(ctx, db, ref.failed, key)
	if err != nil {
		return cache.Status{}, err
	}
	conflict := receipt.IdentityConflict()
	scopeReceipt(&receipt, nil, []string{"running-config"})
	for _, dim := range receipt.Dimensions {
		if dim.Dimension == "configuration" && len(dim.Commands) == 1 && receipt.Failure.Valid() {
			if conflict {
				receipt.Identity, receipt.Failure = cache.IdentityMismatch, failure.CodeDrifted
			}
			receipt.Dimensions = []cache.DimensionReceipt{dim}
			receipt.Snapshot = nil
			return cache.Status{LastAttempt: at, Failure: receipt.Failure, Receipt: &receipt}, nil
		}
	}
	return cache.Status{}, nil
}
