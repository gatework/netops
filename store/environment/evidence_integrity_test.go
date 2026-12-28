package environment_test

import (
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	env "github.com/gatework/netops/v2/store/environment"
)

type rotationFixture struct {
	db     *env.DB
	path   string
	now    time.Time
	device device.Device
	policy env.Retention
}

func newRotationFixture(t *testing.T) *rotationFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(t.Context(), path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &rotationFixture{
		db: db, path: path, now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
		device: device.Device{ID: "edge", Mgmt: netip.MustParseAddr("192.0.2.50")},
		policy: env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30},
	}
}

func (f *rotationFixture) save(t *testing.T, c env.Collection) {
	t.Helper()
	if err := f.db.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func (f *rotationFixture) current(t *testing.T) []env.DimensionState {
	t.Helper()
	got, err := env.CurrentDimensions(t.Context(), f.path, "lab", "unit", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (f *rotationFixture) rotate(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	before := f.current(t)
	preview, err := env.PreviewHistory(ctx, f.path, "lab", f.policy, f.now)
	if err != nil || preview.Candidates == 0 {
		t.Fatal(preview, err)
	}
	backup := filepath.Join(t.TempDir(), "private.sqlite")
	if err := env.Export(ctx, f.path, backup, true); err != nil {
		t.Fatal(err)
	}
	applied, err := env.PruneHistory(ctx, f.path, "lab", backup, f.policy, f.now, preview.Digest)
	if err != nil || applied.Removed != preview.Candidates {
		t.Fatal(applied, err)
	}
	if after := f.current(t); !slices.Equal(before, after) {
		t.Fatalf("rotation changed current state: before=%+v after=%+v", before, after)
	}
}

func TestRotationRequiresCompleteReplaySet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, change string }{
		{"member", `DELETE FROM private_outputs WHERE observation_id IN (SELECT observation_id FROM observations WHERE collection_id='old');
 DELETE FROM observations WHERE collection_id='old'; DELETE FROM coverage WHERE collection_id='old';
 DELETE FROM private_members WHERE collection_id='old'; DELETE FROM members WHERE collection_id='old'`},
		{"projection", "DELETE FROM private_handoffs WHERE collection_id='old'"},
		{"location", "DELETE FROM locations WHERE collection_id='old'"},
		{"output metadata", "UPDATE private_outputs SET duration_ns=duration_ns+1 WHERE observation_id IN (SELECT observation_id FROM observations WHERE collection_id='old')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, f := t.Context(), newRotationFixture(t)
			old := historyFixture(f.device, f.now.AddDate(0, 0, -90), "old", "shared", "cpu")
			key := old.Devices[0].Receipt.DeviceKey()
			switch tc.name {
			case "projection":
				old.Devices[0].Projection = []byte(`{"version":1}`)
			case "location":
				old.Locations = []env.Location{{DeviceKey: key, Kind: "port", Subject: "device", Location: "one", ObservedAt: old.Started}}
			}
			f.save(t, old)
			f.save(t, historyFixture(f.device, f.now, "new", "shared", "cpu"))
			pre, err := env.PreviewHistory(ctx, f.path, "lab", f.policy, f.now)
			if err != nil || pre.Candidates != 1 || pre.Reclaimable != 0 {
				t.Fatal(pre, err)
			}
			backup := filepath.Join(t.TempDir(), "backup.sqlite")
			if err := env.Export(ctx, f.path, backup, true); err != nil {
				t.Fatal(err)
			}
			db, err := env.OpenWriter(ctx, backup, "lab")
			if err != nil {
				t.Fatal(err)
			}
			err = db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, tc.change); return err })
			if err := errors.Join(err, db.Close()); err != nil {
				t.Fatal(err)
			}
			// Neither a valid remaining set, a matching collection digest, nor
			// the same reclaimable byte count proves that the copy is complete.
			copied, err := env.PreviewHistory(ctx, backup, "lab", f.policy, f.now)
			if err != nil || copied.Reclaimable != pre.Reclaimable || copied.Candidates != pre.Candidates || copied.Digest == pre.Digest {
				t.Fatal(pre, copied, err)
			}
			post, err := env.PruneHistory(ctx, f.path, "lab", backup, f.policy, f.now, pre.Digest)
			if !errors.Is(err, env.ErrGenerationChanged) || post.Removed != 0 {
				t.Fatal(post, err)
			}
			if _, err := env.LoadMember(ctx, f.path, "old", key); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadAndRotationRejectDriftingCoverage(t *testing.T) {
	t.Parallel()
	const future = "observed_at='2027-01-01T00:00:00.000000000Z'"
	for _, tc := range []struct{ id, change string }{
		{"new", future}, {"new", "status='failed'"}, {"new", "source='stored'"},
		{"old", future},
	} {
		t.Run(tc.id+"/"+tc.change, func(t *testing.T) {
			t.Parallel()
			ctx, f := t.Context(), newRotationFixture(t)
			f.save(t, historyFixture(f.device, f.now.AddDate(0, 0, -90), "old", "a", "cpu"))
			f.save(t, historyFixture(f.device, f.now, "new", "b", "cpu"))
			if err := f.db.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "UPDATE coverage SET "+tc.change+" WHERE collection_id=?", tc.id); err != nil {
					return err
				}
				if tc.id == "old" {
					// Ranking alone would choose different receipts for the
					// latest attempt and the newest claimed observation.
					var attempt, best string
					if err := tx.QueryRowContext(ctx, `SELECT (SELECT collection_id FROM collections ORDER BY finished_at DESC LIMIT 1),
 (SELECT collection_id FROM coverage ORDER BY observed_at DESC LIMIT 1)`).Scan(&attempt, &best); err != nil {
						return err
					}
					if attempt != "new" || best != "old" {
						return errors.New("fixture did not split the two receipt references")
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if rows, err := env.CurrentDimensions(ctx, f.path, "lab", "unit", nil, nil); err == nil || len(rows) > 0 {
				t.Fatalf("used damaged index: %+v %v", rows, err)
			}
			if _, err := env.PreviewHistory(ctx, f.path, "lab", f.policy, f.now); err == nil {
				t.Fatal("rotated despite damaged index")
			}
		})
	}
}

func TestMixedFallbackIsDimensionLocal(t *testing.T) {
	t.Parallel()
	for _, daily := range []bool{false, true} {
		name, age := "current", 90
		if daily {
			name, age = "daily", 15
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRotationFixture(t)
			at := f.now.AddDate(0, 0, -age)
			f.save(t, historyFixture(f.device, at.Add(-time.Hour), "expired", "a", "cpu"))
			f.save(t, historyFixture(f.device, at, "trusted", "b", "cpu"))
			mixed := historyFixture(f.device, at.Add(2*time.Hour), "mixed", "fresh", "cpu")
			m := &mixed.Devices[0]
			stale := historyFixture(f.device, at.Add(time.Hour), "previous", "older", "peer").Devices[0]
			proof := stale.Receipt.Dimensions[0].Commands[0]
			proof.Source = cache.SourceFallback
			m.Receipt.Dimensions[0] = cache.SummarizeCommands("cpu", append(m.Receipt.Dimensions[0].Commands, proof))
			other := historyFixture(f.device, mixed.Finished, "mixed", "ok", "memory").Devices[0]
			m.Receipt.Dimensions = append(m.Receipt.Dimensions, other.Receipt.Dimensions[0])
			m.Receipt.Failure = failure.CodeTimeout
			m.Capture.Outputs = append(m.Capture.Outputs, stale.Capture.Outputs[0], other.Capture.Outputs[0])
			f.save(t, mixed)
			got := f.current(t)
			if len(got) != 2 || got[0].AttemptID != "mixed" || got[0].Source != cache.SourceFallback || got[0].CollectionID != "trusted" || !got[0].Fallback ||
				got[1].CollectionID != "mixed" || got[1].Fallback {
				t.Fatalf("incorrect dimension election: %+v", got)
			}
			if daily {
				f.save(t, historyFixture(f.device, f.now, "latest", "live", "cpu"))
			}
			f.rotate(t)
			if _, err := env.LoadMember(t.Context(), f.path, "trusted", m.Receipt.DeviceKey()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnscopedAttemptSurvivesEmptyReceipt(t *testing.T) {
	t.Parallel()
	for _, placeholder := range []bool{false, true} {
		name := "empty"
		if placeholder {
			name = "not requested"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRotationFixture(t)
			f.save(t, historyFixture(f.device, f.now.AddDate(0, 0, -91), "expired", "x", "cpu"))
			f.save(t, historyFixture(f.device, f.now.AddDate(0, 0, -90), "good", "y", "cpu"))
			at := f.now.AddDate(0, 0, -45)
			failed := cache.Receipt{Device: f.device, Source: cache.SourceUnavailable, Failure: failure.CodeTimeout}
			if placeholder {
				failed.Dimensions = []cache.DimensionReceipt{{Dimension: "memory", Status: evidence.StatusNotRequested, Source: cache.SourceUnavailable}}
			}
			f.save(t, env.Collection{ID: "failed", Module: "unit", Started: at, Finished: at, Devices: []env.Member{{Device: f.device, Receipt: failed}}})
			empty := cache.Receipt{Device: f.device, Source: cache.SourceUnavailable}
			f.save(t, env.Collection{ID: "empty", Module: "unit", Started: f.now, Finished: f.now, Devices: []env.Member{{Device: f.device, Receipt: empty}}})
			got := f.current(t)
			if len(got) != 1 || got[0].Dimension != "cpu" || got[0].AttemptID != "failed" || got[0].MemberFailure != failure.CodeTimeout || got[0].CollectionID != "good" || !got[0].Fallback {
				t.Fatal(got)
			}
			f.rotate(t)
		})
	}
}

func TestScopedReadCannotEraseIdentityConflict(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	layout := bootstrap.Env{Home: root}
	profile := bootstrap.Environment{Name: "lab", Inventory: filepath.Join(root, "devices.yml"), CacheDir: filepath.Join(root, "legacy"), ConfigTTL: time.Hour}
	if err := os.WriteFile(profile.Inventory, []byte("devices:\n- {id: edge, mgmt: 192.0.2.50, platform: test}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configs, err := collection.OpenConfigurationsWithOptions(ctx, layout, profile, nil, collection.RequireIdentity())
	if err != nil {
		t.Fatal(err)
	}
	d := configs.Inventory().All()[0]
	path, err := env.Path(layout.DataRoot(), profile.Name)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	c := historyFixture(d, now, "conflict", "config", "configuration")
	m := &c.Devices[0]
	m.Capture.Outputs[0].Command = "running-config"
	m.Receipt.Dimensions[0].Commands[0].Command = "running-config"
	m.Capture.Outputs[0].Identity = cache.IdentityMatched
	m.Capture.Outputs[0].CollectionID = "session"
	m.Receipt.Dimensions[0].Commands[0].Identity = cache.IdentityMatched
	m.Receipt.Dimensions[0].Commands[0].CollectionID = "session"
	m.Receipt.Dimensions[0].Identity = cache.IdentityMatched
	// First prove the same offline entry point can actually hit the trusted
	// configuration before introducing a conflict in a sibling dimension.
	trusted := c
	trusted.ID = "clean"
	c.Finished = now.Add(time.Second)
	trusted.Devices = []env.Member{*m}
	trusted.Devices[0].Receipt.Identity = cache.IdentityMatched
	if err := env.Publish(ctx, layout.DataRoot(), profile.Name, trusted); err != nil {
		t.Fatal(err)
	}
	if obs, err := configs.ReadWithin(ctx, d, time.Hour); err != nil || !obs.Cached || obs.BatchID != "clean" || obs.Text != "config" {
		t.Fatal("clean configuration was not reusable", err)
	}
	cpu := historyFixture(d, now, c.ID, "cpu", "cpu").Devices[0]
	cpu.Capture.Outputs[0].Identity = cache.IdentityMismatch
	cpu.Receipt.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
	cpu.Receipt.Dimensions[0].Identity = cache.IdentityMismatch
	m.Receipt.Dimensions = append(m.Receipt.Dimensions, cpu.Receipt.Dimensions[0])
	m.Receipt.Identity = cache.ObservationIdentity(m.Receipt.Dimensions)
	m.Capture.Outputs = append(m.Capture.Outputs, cpu.Capture.Outputs[0])
	if err := env.Publish(ctx, layout.DataRoot(), profile.Name, c); err != nil {
		t.Fatal(err)
	}
	got, err := env.CurrentMembersFor(ctx, path, "unit", nil, []evidence.Dimension{"configuration"})
	if err != nil || len(got) != 1 || failure.Primary(got[0].Err) != failure.CodeDrifted || len(got[0].Capture.Outputs) != 0 {
		t.Fatal("conflicting member projected as usable", err)
	}
	if cfg, err := env.Configuration(ctx, path, d); failure.Primary(err) != failure.CodeDrifted || cfg.Text != "" {
		t.Fatal("conflicting configuration available", err)
	}
	if obs, err := configs.ReadWithin(ctx, d, time.Hour); err == nil || obs.Text != "" || obs.Cached {
		t.Fatal("strict cache reused conflicting member", err)
	}
	full, err := env.LoadMember(ctx, path, c.ID, m.Receipt.DeviceKey())
	if err != nil || !full.Receipt.IdentityConflict() || len(full.Capture.Outputs) != 2 {
		t.Fatal("fixed history unavailable", err)
	}
}
