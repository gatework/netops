package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/environment"
)

func TestLatestUsesUTCNanosecondsAndCollectionID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "sw", Mgmt: netip.MustParseAddr("192.0.2.1")}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	save := func(id string, at time.Time) {
		t.Helper()
		o := capture.Output{Command: "running-config", Raw: id, RecordedAt: at}
		m := environment.Member{Device: d, Capture: capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}},
			Receipt: cache.Receipt{Device: d, Source: cache.SourceCollected, Stored: true, Dimensions: []cache.DimensionReceipt{{
				Dimension: "configuration", Status: evidence.StatusComplete, ObservedAt: at,
				Commands: []cache.CommandReceipt{{Command: o.Command, Source: cache.SourceCollected, Digest: o.Digest(), ObservedAt: at}},
			}}}}
		if err := db.Save(ctx, environment.Collection{ID: id, Module: "backup", Started: at, Finished: at, Devices: []environment.Member{m}}); err != nil {
			t.Fatal(err)
		}
	}
	checkSelected := func(pin, want string) {
		t.Helper()
		if err := environment.Read(ctx, path, func(db *sql.DB) error {
			run, err := environment.SelectRun(ctx, db, "backup", pin, device.Selector{})
			if run.ID != want {
				t.Errorf("pin %q: run %q, want %q", pin, run.ID, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string) {
		checkSelected("", id)
		t.Helper()
		cfg, err := environment.Configuration(ctx, path, d)
		if err != nil || cfg.Text != id {
			t.Fatalf("configuration %q, want %q, err %v", cfg.Text, id, err)
		}
		got, err := environment.CurrentMembers(ctx, path, "backup", nil)
		if err != nil || len(got) != 1 || len(got[0].Capture.Outputs) != 1 || got[0].Capture.Outputs[0].Raw != id {
			t.Fatalf("current = %+v, want %q, err %v", got, id, err)
		}
	}
	save("z", start)
	save("b", start.UTC().Add(time.Nanosecond))
	check("b")
	save("a", start.Add(time.Nanosecond))
	check("b")
	failed := environment.Member{Device: d, Receipt: cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}}
	if err := db.Save(ctx, environment.Collection{ID: "0", Module: "backup", Started: start.Add(2 * time.Nanosecond), Devices: []environment.Member{failed}}); err != nil {
		t.Fatal(err)
	}
	checkSelected("", "0")
	checkSelected("z", "z")
	checkSelected("none", "")
	rows, err := environment.CurrentMembersFor(ctx, path, "backup", []device.Device{d}, []evidence.Dimension{"configuration"})
	if err != nil || len(rows) != 1 || rows[0].Err != nil || rows[0].CollectionID != "0" || rows[0].Receipt.Failure != failure.CodeIncomplete || len(rows[0].Capture.Outputs) > 0 {
		t.Fatalf("scoped replay returned stale success: %+v, %v", rows, err)
	}
	if got, err := environment.CurrentMembers(ctx, path, "backup", nil); err != nil || len(got) != 1 || got[0].Receipt.Failure != failure.CodeIncomplete {
		t.Fatalf("failure hidden by stale success: %+v, %v", got, err)
	}
}

func TestLegacyEnvironmentRejectedWithoutMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := environment.OpenDomainWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, "PRAGMA user_version=1")
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if err := environment.Read(ctx, path, func(*sql.DB) error { return nil }); err == nil {
		t.Fatal("opened old timestamps for reading")
	}
	if writer, err := environment.OpenWriter(ctx, path, "lab"); err == nil {
		_ = writer.Close()
		t.Fatal("opened old timestamps for writing")
	}
}

func TestConfigurationViewRejectsConcurrentPublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "sw", Mgmt: netip.MustParseAddr("192.0.2.1")}
	save := func(id string, at time.Time) error {
		c := historyFixture(d, at, id, id, "configuration")
		c.Devices[0].Capture.Outputs[0].Command = "running-config"
		c.Devices[0].Receipt.Dimensions[0].Commands[0].Command = "running-config"
		return db.Save(ctx, c)
	}
	at := time.Now().UTC()
	if err = save("first", at); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = environment.WithConfigurationView(ctx, path, []device.Device{d}, func(view context.Context) error {
		calls++
		obs, err := environment.Configuration(view, path, d)
		if err != nil || obs.BatchID != "first" {
			t.Fatalf("initial view: %v", err)
		}
		if err := save("second", at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if !errors.Is(err, environment.ErrGenerationChanged) || calls != 1 {
		t.Fatalf("commit was not detected: %v (calls %d)", err, calls)
	}
	obs, err := environment.Configuration(ctx, path, d)
	if err != nil || obs.BatchID != "second" {
		t.Fatalf("new generation not visible: %v", err)
	}
}
