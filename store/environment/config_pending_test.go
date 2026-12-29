package environment_test

import (
	"database/sql"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

func TestConfigurationLateAfterGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.9")}
	for i, id := range []string{"A1", "B2", "A3", "C4", "D5"} {
		if err = db.Save(ctx, configFixture(d, time.Unix(int64(2*i+2), 0), id, id[:1])); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.SetHolds(ctx, []env.Hold{{CollectionID: "A1", Kind: "report", Owner: "R1"}}, true); err != nil {
		t.Fatal(err)
	}
	p := env.Retention{Modules: []string{"unit"}, ConfigVersions: 3, FullDays: 7, DailyDays: 30}
	now := time.Now()
	pre, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || pre.Candidates != 1 {
		t.Fatal(err, pre)
	}
	backup := filepath.Join(dir, "backup.sqlite")
	if err = env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	if _, err = env.PruneHistory(ctx, path, "lab", backup, p, now, pre.Digest); err != nil {
		t.Fatal(err)
	}
	versions := func() []env.ConfigurationVersion {
		t.Helper()
		v, e := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 10)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	before := versions()
	if len(before) != 4 || before[2].Collection != "A3" || before[3].Collection != "A1" {
		t.Fatal(before)
	}
	late := configFixture(d, time.Unix(5, 0), "A-late", "A")
	late.Module = "baseline"
	if err = db.Save(ctx, late); err != nil {
		t.Fatal(err)
	}
	if err = env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	if after := versions(); !slices.Equal(before, after) {
		t.Fatalf("ambiguous confirmation changed published timeline: %d -> %d", len(before), len(after))
	}

	// Duplicate publication is idempotent. The next ambiguous observation at
	// the same stamp must still compare the two confirmed endpoints.
	if err = db.Save(ctx, late); err != nil {
		t.Fatal(err)
	}
	if err = db.Save(ctx, configFixture(d, time.Unix(5, 0), "A-late2", "A")); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	checkPendingPage(t, path, before)
	checkPendingProtection(t, path, p, now)
}

func checkPendingPage(t *testing.T, path string, versions []env.ConfigurationVersion) {
	t.Helper()
	ctx := t.Context()
	for page, id := range []string{"A-late", "A-late2"} {
		got, err := env.PendingConfigurations(ctx, path, "lab", 1, page)
		if err != nil || len(got.Rows) != 1 || got.Total != 2 || got.HasMore != (page == 0) || got.Bytes != 4 || got.Protected != 4 {
			t.Fatal(err, got)
		}
		row := got.Rows[0]
		if row.Collection != id || row.LeftCollection != "A1" || row.RightCollection != "A3" || row.LeftVersion != versions[3].Version || row.RightVersion != versions[2].Version || row.Reason != "retired_gap" {
			t.Fatal(row)
		}
	}
	if err := env.Read(ctx, path, func(db *sql.DB) error {
		var total, confirmed, pending, held int
		returnErr := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM members),(SELECT count(*) FROM private_config_samples_v3),
      (SELECT count(*) FROM private_config_pending_v3),(SELECT count(*) FROM private_collection_holds WHERE kind='configuration_pending')`).Scan(&total, &confirmed, &pending, &held)
		if returnErr == nil && (total != 6 || confirmed != 4 || pending != 2 || held != 6) {
			t.Fatal(total, confirmed, pending, held)
		}
		return returnErr
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
}

func checkPendingProtection(t *testing.T, path string, p env.Retention, now time.Time) {
	t.Helper()
	ctx := t.Context()
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	holds, _, err := env.ListHolds(ctx, path, "lab", env.Hold{Kind: "configuration_pending"}, 10, 0)
	if err != nil || len(holds) != 6 {
		t.Fatal(err, holds)
	}
	if err = db.SetHolds(ctx, holds, false); err == nil {
		t.Fatal("released internal holds")
	}
	a, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || a.Candidates != 0 || a.Capacity.Versions != 3 || a.Held != 4 {
		t.Fatal(err, a)
	}
	if err = db.SetHolds(ctx, []env.Hold{{CollectionID: "A1", Kind: "report", Owner: "R1"}}, false); err != nil {
		t.Fatal(err)
	}
	b, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || a.Digest == b.Digest || a.Held != b.Held || b.Candidates != 0 {
		t.Fatal("hold owner missing from empty plan", err, b)
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "DELETE FROM private_collection_holds WHERE collection_id='A3'")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err = env.VerifyHistory(ctx, path, "lab"); err == nil {
		t.Fatal("missing endpoint holds accepted")
	}
	if _, err = env.PreviewHistory(ctx, path, "lab", p, now); err == nil {
		t.Fatal("corrupt pending plan accepted")
	}
}
