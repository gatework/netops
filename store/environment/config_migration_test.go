package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

// Leave a retired first confirmation behind. A replay-only migration would
// silently invent a new first_at and identifier from the survivor.
func TestConfigurationV2Migration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.sqlite")
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.8")}
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"A1", "A2", "B3", "C4"} {
		if err = db.Save(ctx, configFixture(d, time.Unix(int64(i+1), 0), id, id[:1])); err != nil {
			t.Fatal(err)
		}
	}
	p := env.Retention{Modules: []string{"unit"}, ConfigVersions: 3, FullDays: 7, DailyDays: 30}
	now := time.Now()
	plan, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || plan.Candidates != 1 {
		t.Fatal(err, plan)
	}
	backup := filepath.Join(dir, "before-prune.sqlite")
	if err = env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	if _, err = env.PruneHistory(ctx, path, "lab", backup, p, now, plan.Digest); err != nil {
		t.Fatal(err)
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DROP TABLE private_config_pending_v3; ALTER TABLE private_config_samples_v3 RENAME TO private_config_samples_v2")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
	if err != nil || len(before) != 3 || before[2].Collection != "A2" || before[2].First.Unix() != 1 {
		t.Fatal(err, before)
	}
	if _, err = env.PreviewHistory(ctx, path, "lab", p, now); err != nil {
		t.Fatal(err)
	}
	if other, e := env.OpenWriter(ctx, path, "lab"); !errors.Is(e, env.ErrConfigIndexMissing) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("legacy writer opened %v", e)
	}
	if err = env.MigrateConfigurationIndex(ctx, path, "lab"); !errors.Is(err, env.ErrConfigIndexMissing) {
		t.Fatal("implicit upgrade", err)
	}
	checkConfigurationMigration(t, path, before)
}

func checkConfigurationMigration(t *testing.T, path string, before []env.ConfigurationVersion) {
	t.Helper()
	ctx := t.Context()
	dry, err := env.PreviewConfigurationIndex(ctx, path, "lab")
	if err != nil || dry.Version != 2 || dry.Target != 3 || !dry.Digest.Valid() {
		t.Fatal(err, dry)
	}
	backup := filepath.Join(t.TempDir(), "verified.sqlite")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = env.ApplyConfigurationIndex(cancelled, path, "lab", backup, dry.Digest); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.ExecContext(ctx, "INSERT INTO private_collection_holds VALUES('B3','report','R1')"); err != nil {
		t.Fatal(err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = env.ApplyConfigurationIndex(ctx, path, "lab", backup, dry.Digest); !errors.Is(err, env.ErrGenerationChanged) {
		t.Fatal("stale digest", err)
	}
	if _, err = os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale digest created backup", err)
	}
	dry, err = env.PreviewConfigurationIndex(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = env.ApplyConfigurationIndex(ctx, path, "lab", backup, dry.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err = env.ApplyConfigurationIndex(ctx, path, "lab", backup+".retry", dry.Digest); !errors.Is(err, env.ErrGenerationChanged) {
		t.Fatal("replayed upgrade", err)
	}
	for file, version := range map[string]int{path: 3, backup: 2} {
		post, e := env.PreviewConfigurationIndex(ctx, file, "lab")
		if e != nil || post.Version != version {
			t.Fatal(e, post)
		}
		after, e := env.ConfigurationVersions(ctx, file, "lab", device.Selector{}, 3)
		if e != nil || !slices.Equal(before, after) {
			t.Fatalf("version drift v%d: %v %v", version, e, after)
		}
	}
	migrateConfig(t, path)
}

func TestConfigurationMixedIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE private_config_samples_v2(id TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = env.PreviewConfigurationIndex(ctx, path, "lab"); err == nil {
		t.Fatal("mixed index accepted")
	}
	if other, e := env.OpenWriter(ctx, path, "lab"); e == nil {
		other.Close()
		t.Fatal("mixed writer opened")
	}
}

// Run with an explicitly supplied, trusted pre-upgrade binary on a disposable
// project. Even its explicit migration must fail before it can install v2.
func TestConfigurationPreviousWriter(t *testing.T) {
	bin := os.Getenv("GATEWORK_PREVIOUS_NETOPS")
	if bin == "" {
		t.Skip("supply the previous candidate netops executable")
	}
	ctx := t.Context()
	home := t.TempDir()
	root := filepath.Join(home, "project")
	run := func(success bool, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "GATEWORK_HOME=" + root, "TERM=dumb"}
		data, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("old invocation %v: %v %s", args, err, data)
		}
		if !success {
			t.Logf("old writer rejected %s: %s", args[1], data)
		}
	}
	run(true, "settings", "init", "--environment", "lab")
	path := filepath.Join(root, "environments", "lab", "data", "environment.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.8")}
	if err = db.Save(ctx, configFixture(d, time.Unix(1, 0), "A", "config")); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	run(true, "history", "holds", "--environment", "lab")
	run(false, "history", "hold", "--environment", "lab", "--collection-id", "A", "--kind", "report", "--owner", "test")
	run(false, "history", "index", "--environment", "lab", "--backup", filepath.Join(home, "old.sqlite"))
	run(false, "history", "prune", "--environment", "lab", "--dry-run")
	if err = env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	if holds, _, e := env.ListHolds(ctx, path, "lab", env.Hold{}, 100, 0); e != nil || len(holds) != 0 {
		t.Fatal(e, holds)
	}
}
