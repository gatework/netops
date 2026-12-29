package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

func configFixture(d device.Device, at time.Time, id, raw string) env.Collection {
	c := historyFixture(d, at, id, raw, "configuration")
	m := &c.Devices[0]
	m.Receipt.Identity = cache.IdentityMatched
	m.Receipt.Dimensions[0].Identity = cache.IdentityMatched
	o := &m.Capture.Outputs[0]
	proof := &m.Receipt.Dimensions[0].Commands[0]
	o.Command, o.CollectionID, o.Identity = "running-config", id, cache.IdentityMatched
	proof.Command, proof.CollectionID, proof.Identity = o.Command, o.CollectionID, o.Identity
	return c
}

func TestConfigurationRequiresIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.8")}
	for i, id := range []string{"trusted", "legacy", "missing-session"} {
		c := configFixture(d, time.Unix(int64(i+1), 0), id, id)
		m := &c.Devices[0]
		o, proof := &m.Capture.Outputs[0], &m.Receipt.Dimensions[0].Commands[0]
		if id == "legacy" {
			m.Receipt.Identity, m.Receipt.Dimensions[0].Identity, o.Identity, proof.Identity = "", "", "", ""
		}
		if id != "trusted" {
			o.CollectionID, proof.CollectionID = "", ""
		}
		err = db.Save(ctx, c)
		if id == "missing-session" {
			if err == nil {
				t.Fatal("matched identity without a physical session was accepted")
			}
		} else if err != nil {
			t.Fatal(id, err)
		}
	}
	versions, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
	if err != nil || len(versions) != 1 || versions[0].Collection != "trusted" {
		t.Fatal(err, versions)
	}
	if err = env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationRotation(t *testing.T) {
	t.Parallel()
	ctx := config.WithVersionDialect(t.Context(), func(string) config.Dialect {
		return config.Dialect{Name: "test", Volatile: []*regexp.Regexp{regexp.MustCompile("^stamp ")}}
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.sqlite")
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.5")}
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Now().UTC().Add(-time.Hour)
	for _, i := range []int{0, 1, 2, 3, 4, 6, 5} {
		c := configFixture(d, start.Add(time.Duration(i)*time.Minute), fmt.Sprint(i), fmt.Sprintf("stamp %d\nname %c\n", i, "AABCCDB"[i]))
		if err = db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err = db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	read := func(count int) []env.ConfigurationVersion {
		t.Helper()
		got, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, count)
		if err != nil || len(got) != count {
			t.Fatalf("read %d: %v %#v", count, err, got)
		}
		return got
	}
	got := read(5)
	if got[0].Collection != "6" || got[1].Collection != "5" || got[2].Collection != "4" || got[4].Collection != "1" || got[4].First != start || got[0].Version == got[3].Version || got[0].Normalized != got[3].Normalized || got[0].Raw == got[3].Raw {
		t.Fatal(got)
	}
	c := configFixture(d, time.Now(), "reuse", "reused")
	c.Devices[0].Receipt.Source = cache.SourceReused
	c.Devices[0].Receipt.Dimensions[0].Source = cache.SourceReused
	c.Devices[0].Receipt.Dimensions[0].Commands[0].Source = cache.SourceReused
	if err = db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	bad := configFixture(d, time.Now(), "bad", "incomplete")
	bad.Devices[0].Index = func(context.Context, *sql.Tx, string) error { return errors.New("rollback") }
	if err = db.Save(ctx, bad); err == nil {
		t.Fatal("committed partial batch")
	}
	if r := read(3); r[0].Collection != "6" {
		t.Fatal(r)
	}
	if err = db.SetHolds(ctx, []env.Hold{{CollectionID: "1", Kind: "report", Owner: "R1"}}, true); err != nil {
		t.Fatal(err)
	}
	policy := env.Retention{Modules: []string{"unit"}, ConfigVersions: 3, FullDays: 7, DailyDays: 30}
	now := time.Now()
	pre, err := env.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil || pre.Candidates != 3 || pre.Capacity.Reasons["hold"] != 1 || pre.Capacity.Versions != 3 {
		t.Fatal(err, pre, pre.Capacity)
	}
	backup := filepath.Join(dir, "backup.sqlite")
	if err = env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	post, err := env.PruneHistory(ctx, path, "lab", backup, policy, now, pre.Digest)
	if err != nil || post.Removed != 3 {
		t.Fatal(err, post)
	}
	if r := read(3); r[2].Version != got[2].Version || r[2].First != got[2].First {
		t.Fatal(r)
	}
	// The sample at minute three has been retired. A late confirmation
	// between it and the retained one must not move the change boundary.
	if err = db.Save(ctx, configFixture(d, start.Add(210*time.Second), "late", "stamp late\nname C\n")); err != nil {
		t.Fatal(err)
	}
	if r := read(3); r[2].Version != got[2].Version || r[2].First != got[2].First {
		t.Fatal("lost first confirmation", r)
	}
	if err = env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err = env.LoadMember(ctx, path, "1", cache.DeviceKey(d, "")); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationBackfillAndLateSplit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{ID: "test", Mgmt: netip.MustParseAddr("192.0.2.5")}
	for _, i := range []int{1, 3, 4, 2} {
		if err = db.Save(ctx, configFixture(d, time.Unix(int64(i), 0), fmt.Sprint(i), string("xABAA"[i]))); err != nil {
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		got, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
		if err != nil || len(got) != 3 || got[0].Collection != "4" || got[0].First.Unix() != 3 || got[1].Collection != "2" || got[2].Collection != "1" {
			t.Fatal(err, got)
		}
	}
	check()
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "DROP TABLE private_config_pending_v3; DROP TABLE private_config_samples_v3")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if other, e := env.OpenWriter(ctx, path, "lab"); e == nil {
		other.Close()
		t.Fatal("migrated legacy configuration without backup workflow")
	}
	migrateConfig(t, path)
	check()
}

func BenchmarkConfigHistory(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			ctx := b.Context()
			path := filepath.Join(b.TempDir(), "lab.sqlite")
			db, err := env.OpenWriter(ctx, path, "lab")
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			start := time.Now().UTC().Add(-time.Hour)
			b.ReportAllocs()
			var total time.Duration
			for i := 0; b.Loop(); i++ {
				stamp := start.Add(time.Duration(i) * time.Second)
				c := env.Collection{Module: "unit", ID: fmt.Sprintf("round-%06d", i), Started: stamp, Finished: stamp}
				for j := range n {
					d := device.Device{ID: fmt.Sprintf("dev-%d", j), Mgmt: netip.AddrFrom4([4]byte{192, 0, byte(j / 256), byte(j % 256)})}
					t := configFixture(d, stamp, c.ID, fmt.Sprintf("name %d version %d\n%s", j, i/2, strings.Repeat("x", 1024)))
					c.Devices = append(c.Devices, t.Devices[0])
				}
				started := time.Now()
				if err = db.Save(ctx, c); err != nil {
					b.Fatal(err)
				}
				total += time.Since(started)
			}
			b.StopTimer()
			b.ReportMetric(float64(total.Microseconds())/float64(b.N), "save-us")
			readStart := time.Now()
			if _, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(time.Since(readStart).Microseconds()), "versions-us")
			before := time.Now()
			r, err := env.PreviewHistory(ctx, path, "lab", env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30, ConfigVersions: 3}, time.Now())
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(time.Since(before).Microseconds()), "preview-us")
			b.ReportMetric(float64(r.Capacity.DatabaseBytes), "db-B")
			b.ReportMetric(float64(r.Capacity.WALBytes), "wal-B")
			b.ReportMetric(float64(r.Reclaimable), "reclaimable-B")
			b.ReportMetric(float64(r.Capacity.DeduplicatedBytes), "dedup-B")
		})
	}
}

func TestConfigurationBackfillOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := env.Collection{Module: "unit"}
	for i := range 2 {
		stamp := time.Unix(int64(i+1), 0)
		c.ID, c.Started, c.Finished, c.Devices = []string{"z", "a"}[i], stamp, stamp, nil
		for j := range 70 {
			d := device.Device{ID: fmt.Sprintf("leaf-%d", j), Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(j + 1)})}
			c.Devices = append(c.Devices, configFixture(d, stamp, c.ID, "same").Devices[0])
		}
		if err = db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	before, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
	if err != nil || len(before) != 70 {
		t.Fatal(err, len(before))
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "DROP TABLE private_config_pending_v3; ALTER TABLE private_config_samples_v3 RENAME TO private_config_samples_v1; DROP TABLE private_config_cutoff_v2")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	migrateConfig(t, path)
	after, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
	if err != nil || !slices.Equal(before, after) {
		t.Fatal("version change after paginated backfill", err, len(after))
	}
}

func TestConfigurationIntegrityAndCompaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	path, backup := filepath.Join(dir, "lab.sqlite"), filepath.Join(dir, "compact.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.1")}
	if err = db.Save(ctx, configFixture(d, time.Unix(1, 0), "a", "unchanged")); err != nil {
		t.Fatal(err)
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TRIGGER no_space BEFORE INSERT ON private_config_samples_v3 BEGIN SELECT raise(abort,'disk full'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Save(ctx, configFixture(d, time.Unix(2, 0), "b", "lost")); err == nil {
		t.Fatal("expected failed write")
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, "DROP TRIGGER no_space"); return err }); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = env.CompactHistory(ctx, path, "lab", backup); err != nil {
		t.Fatal(err)
	}
	if _, err = env.CompactHistory(ctx, path, "lab", backup); err == nil {
		t.Fatal("overwrote existing backup")
	}
	for _, dbpath := range []string{path, backup} {
		got, err := env.ConfigurationVersions(ctx, dbpath, "lab", device.Selector{}, 3)
		if err != nil || len(got) != 1 || got[0].Collection != "a" {
			t.Fatal(got, err)
		}
	}
	db, err = env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM private_config_samples_v3")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = env.VerifyHistory(ctx, path, "lab"); err == nil {
		t.Fatal("missing index entry accepted")
	}
}

func TestConfigurationSharedBatchAndLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Now().UTC().Add(-time.Hour)
	a := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	b := device.Device{ID: "b", Mgmt: netip.MustParseAddr("192.0.2.2")}
	both := configFixture(a, start, "shared", "first-a")
	both.Devices = append(both.Devices, configFixture(b, start, "shared", "first-b").Devices[0])
	if err = db.Save(ctx, both); err != nil {
		t.Fatal(err)
	}
	save := func(d device.Device) {
		t.Helper()
		for i := 1; i <= 3; i++ {
			id := fmt.Sprintf("%s-%d", d.ID, i)
			if err := db.Save(ctx, configFixture(d, start.Add(time.Duration(i)*time.Minute), id, id)); err != nil {
				t.Fatal(err)
			}
		}
	}
	save(a)
	p := env.Retention{Modules: []string{"unit"}, ConfigVersions: 3, FullDays: 7, DailyDays: 30}
	now := time.Now()
	preview, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || preview.Candidates != 0 || preview.Capacity.Versions != 4 || preview.Capacity.Reasons["shared_batch"] != 1 {
		t.Fatal(err, preview, preview.Capacity)
	}
	save(b)
	preview, err = env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || preview.Candidates != 1 || preview.Capacity.Versions != 6 {
		t.Fatal(err, preview)
	}
	backup := filepath.Join(filepath.Dir(path), "before.sqlite")
	if err = env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	p.ConfigVersions = 2
	if _, err = env.PruneHistory(ctx, path, "lab", backup, p, now, preview.Digest); !errors.Is(err, env.ErrGenerationChanged) {
		t.Fatal("used preview after policy change", err)
	}
	if _, err = env.LoadMember(ctx, path, "shared", cache.DeviceKey(b, "")); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationEligibilityAndRotation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		finished, observed int
	}{
		{"unfinished", 0, 4}, {"after_finish", 4, 6}, {"future", 200, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "lab.sqlite")
			db, err := env.OpenWriter(ctx, path, "lab")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.22")}
			start := time.Now().UTC().Add(-time.Hour)
			stamp := func(i int) time.Time { return start.Add(time.Duration(i) * time.Minute) }
			for i, s := range []string{"A", "B", "C", "X", "C"} {
				c := configFixture(d, stamp(i+1), fmt.Sprint(i+1), s)
				if s == "X" {
					c = configFixture(d, stamp(tc.observed), "4", s)
					c.Started = stamp(4)
					c.Finished = stamp(tc.finished)
					if tc.finished == 0 {
						c.Finished = time.Time{}
					}
				}
				if err := db.Save(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			check := func() {
				t.Helper()
				v, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 10)
				if err != nil || len(v) != 3 || v[0].Collection != "5" || !v[0].First.Equal(stamp(3)) || v[1].Collection != "2" || v[2].Collection != "1" {
					t.Fatal(v, err)
				}
				if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
					t.Fatal(err)
				}
			}
			check()
			p := env.Retention{ConfigVersions: 3, FullDays: 7, DailyDays: 30, Modules: []string{"unit"}}
			now := time.Now()
			plan, err := env.PreviewHistory(ctx, path, "lab", p, now)
			if err != nil || plan.Candidates != 1 {
				t.Fatal(plan, err)
			}
			backup := filepath.Join(t.TempDir(), "before.sqlite")
			if err := env.Export(ctx, path, backup, true); err != nil {
				t.Fatal(err)
			}
			if _, err := env.PruneHistory(ctx, path, "lab", backup, p, now, plan.Digest); err != nil {
				t.Fatal(err)
			}
			check()
			if _, err := env.LoadMember(ctx, path, "4", cache.DeviceKey(d, "")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConfigurationLateConfirmationIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.50")}
	save := func(i int, value string) []env.ConfigurationVersion {
		t.Helper()
		if e := db.Save(ctx, configFixture(d, time.Unix(int64(i), 0), fmt.Sprint(i), value)); e != nil {
			t.Fatal(e)
		}
		v, e := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 10)
		if e != nil || len(v) == 0 {
			t.Fatal(e)
		}
		return v
	}
	first := save(8, "A")[0]
	if got := save(1, "A"); len(got) != 1 || got[0].Version != first.Version || got[0].First.Unix() != 1 {
		t.Fatal(got)
	}
	if got := save(2, "B"); len(got) != 3 || got[0].Version == got[2].Version || got[0].First.Unix() != 8 {
		t.Fatal(got)
	}
	save(3, "A")
	if got := save(4, "C"); len(got) != 5 || got[0].Version == got[4].Version || got[2].Version == got[0].Version {
		t.Fatalf("second split %v", got)
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
}

func migrateConfig(t *testing.T, path string) {
	t.Helper()
	ctx := t.Context()
	plan, err := env.PreviewConfigurationIndex(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = env.ApplyConfigurationIndex(ctx, path, "lab", filepath.Join(t.TempDir(), "backup.sqlite"), plan.Digest); err != nil {
		t.Fatal(err)
	}
}
