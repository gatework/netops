package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

func TestArchiveViewLateReceipts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.2")}
	for _, c := range []env.Collection{historyFixture(d, now.AddDate(0, 0, -90), "old", "old", "cpu"), historyFixture(d, now, "current", "current", "cpu")} {
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	p := env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
	backup := filepath.Join(root, "before.sqlite")
	before, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || before.Candidates != 1 {
		t.Fatal(before, err)
	}
	if err := env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE receipts(collection_id TEXT REFERENCES collections ON DELETE CASCADE, data TEXT, ok INTEGER);
CREATE VIEW receipt_check AS SELECT collection_id,data AS record,ok AS valid FROM receipts;
INSERT INTO receipts VALUES('old','late',1)`); err != nil {
			return err
		}
		if err := env.RegisterPrivateIndexes(ctx, tx, "receipts"); err != nil {
			return err
		}
		for _, bad := range []string{"missing", "bad-view'"} {
			if env.RegisterHistoryView(ctx, tx, bad) == nil {
				return errors.New("invalid registration accepted")
			}
		}
		return env.RegisterHistoryView(ctx, tx, "receipt_check")
	})
	if err != nil {
		t.Fatal(err)
	}
	after, err := env.PreviewHistory(ctx, path, "lab", p, now)
	if err != nil || after.Digest == before.Digest {
		t.Fatal(after, err)
	}
	for _, preview := range []env.HistorySummary{before, after} {
		if _, err := env.PruneHistory(ctx, path, "lab", backup, p, now, preview.Digest); !errors.Is(err, env.ErrGenerationChanged) {
			t.Fatalf("accepted old backup: %v", err)
		}
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"UPDATE receipts SET ok=0", "UPDATE receipts SET ok=1; DROP VIEW receipt_check"} {
		if err := db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, stmt); return err }); err != nil {
			t.Fatal(err)
		}
		if err := env.VerifyHistory(ctx, path, "lab"); err == nil {
			t.Fatal("invalid or missing view accepted")
		}
	}
}

func TestStreamPreparesBeforeWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.3")}
	c := historyFixture(d, time.Now().UTC(), "stream", "raw", "cpu")
	members := c.Devices
	c.Devices = nil
	err = db.SaveStream(ctx, c, func(yield func(env.Member, error) bool) {
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := db.Write(wait, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(wait, "SELECT count(*) FROM collections").Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				return errors.New("premature publication")
			}
			return nil
		}); err != nil {
			yield(env.Member{}, err)
			return
		}
		yield(members[0], nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Devices = members
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Devices = nil
	c.ID = "canceled"
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	err = db.SaveStream(canceled, c, func(yield func(env.Member, error) bool) { yield(members[0], nil); cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if entries, err := filepath.Glob(filepath.Join(filepath.Dir(path), "gatework-capture-*")); err != nil || len(entries) > 0 {
		t.Fatal(entries, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
