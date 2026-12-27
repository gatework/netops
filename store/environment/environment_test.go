package environment_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/environment"
)

func TestEvidenceAndPublication(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "campus")
	if err != nil {
		t.Fatal(err)
	}
	if err := environment.Read(ctx, path, func(*sql.DB) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "campus")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "switch", Mgmt: netip.MustParseAddr("192.0.2.1"), Site: "campus"}
	at := time.Now().UTC()
	private := "private\r\nexact\x00evidence"
	raw := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "show config", Raw: private, RecordedAt: at}}}
	proof := cache.CommandReceipt{Command: raw.Outputs[0].Command, Source: cache.SourceCollected, Digest: raw.Outputs[0].Digest(), ObservedAt: at}
	receipt := cache.Receipt{Device: d, Source: proof.Source, Dimensions: []cache.DimensionReceipt{{Dimension: "configuration", Status: evidence.StatusComplete, Source: proof.Source, ObservedAt: at, Commands: []cache.CommandReceipt{proof}}}}
	c := environment.Collection{ID: "a", Module: "wireless", Started: at, Finished: at, Devices: []environment.Member{{Device: d, Capture: raw, Receipt: receipt}}}
	var committed []string
	ctx = evidence.ObservePublications(ctx, func(module, field, id string) {
		committed = append(committed, module+"/"+field+"/"+id)
	})
	for _, id := range []string{"a", "a", "b"} {
		c.ID = id
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	c.Devices[0].Capture.Outputs[0].Raw = "changed"
	if err := db.Save(ctx, c); err == nil {
		t.Fatal("overwrote immutable evidence")
	}
	if !reflect.DeepEqual(committed, []string{"wireless/collection_id/a", "wireless/collection_id/a", "wireless/collection_id/b"}) {
		t.Fatalf("committed collection notifications = %v", committed)
	}
	assertCounts := func(path string, wantBodies int) {
		t.Helper()
		err := environment.Read(ctx, path, func(db *sql.DB) error {
			var n, b int
			if e := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM v1_observations),(SELECT count(*) FROM bodies)").Scan(&n, &b); e != nil {
				return e
			}
			if n != 2 || b != wantBodies {
				t.Fatalf("observations=%d bodies=%d", n, b)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertCounts(path, 1)
	checkReceipt := func(file, id, kind string, private bool) {
		t.Helper()
		receipt, err := environment.WriteExport(ctx, path, file, id, private)
		if err != nil {
			t.Fatal(err)
		}
		contents, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		source := id
		if source == "" {
			source = "campus"
		}
		want := environment.ExportReceipt{Kind: kind, Environment: "campus", Source: source, File: file, Bytes: int64(len(contents)), SHA256: fmt.Sprintf("%x", sha256.Sum256(contents))}
		if receipt != want {
			t.Fatalf("receipt %+v, want %+v", receipt, want)
		}
		empty, err := environment.WriteExport(ctx, path, file, id, private)
		if !errors.Is(err, os.ErrExist) || empty != (environment.ExportReceipt{}) {
			t.Fatalf("repeated publication: %+v %v", empty, err)
		}
	}
	for _, privateCopy := range []bool{false, true} {
		dst := filepath.Join(root, "export-public.sqlite")
		expected := 0
		if privateCopy {
			dst = filepath.Join(root, "export-private.sqlite")
			expected = 1
		}
		kind := "public_sqlite"
		if privateCopy {
			kind = "private_backup"
		}
		checkReceipt(dst, "", kind, privateCopy)
		// Header bytes 18 and 19 must both advertise rollback journals. An
		// ordinary SQLite read-only open cannot create a WAL or SHM sidecar.
		data, err := os.ReadFile(dst)
		if err != nil || len(data) < 20 || data[18] != 1 || data[19] != 1 {
			t.Fatalf("export requires a WAL sidecar: %v", err)
		}
		assertCounts(dst, expected)
		if !privateCopy {
			b, err := os.ReadFile(dst)
			if err != nil || bytes.Contains(b, []byte(private)) || bytes.Contains(b, []byte("show config")) {
				t.Fatal("export contains private output", err)
			}
		}
	}
	id := environment.ObservationID("a", cache.DeviceKey(d, ""), 0)
	txt := filepath.Join(root, "capture.txt")
	checkReceipt(txt, id, "observation_text", false)
	b, err := os.ReadFile(txt)
	if err != nil || string(b) != private {
		t.Fatalf("wrong bytes: %v", err)
	}
	if err := environment.ExportText(ctx, path, id, txt); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
}

func TestCollectionCancellation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "lab.sqlite")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := environment.OpenWriter(ctx, path, "lab"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created canceled database")
	}
}

func TestAdoptCommittedWAL(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	legacy := filepath.Join(dir, "swtele.db")
	source, err := os.OpenFile(legacy, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = source.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := sql.Open("sqlite", legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	if _, err = original.ExecContext(ctx, "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE hist_batch(batch TEXT); PRAGMA wal_checkpoint(TRUNCATE); INSERT INTO hist_batch VALUES ('private-batch')"); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "campus.sqlite")
	if err = environment.BackupDatabase(ctx, legacy, staged); err != nil {
		t.Fatal(err)
	}
	adopted, err := environment.Adopt(ctx, staged, "campus")
	if err != nil {
		t.Fatal(err)
	}
	defer adopted.Close()
	err = adopted.Write(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "CREATE VIEW v1_archive_count AS SELECT COUNT(*) AS batches FROM hist_batch"); e != nil {
			return e
		}
		return environment.RegisterProjection(ctx, tx, "v1_archive_count", "batches INTEGER")
	})
	if err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(dir, "public.sqlite")
	if err = environment.Export(ctx, staged, pub, false); err != nil {
		t.Fatal(err)
	}
	err = environment.Read(ctx, pub, func(db *sql.DB) error {
		var batches, private int
		if e := db.QueryRowContext(ctx, "SELECT (SELECT batches FROM v1_archive_count),(SELECT count(*) FROM sqlite_schema WHERE name='hist_batch')").Scan(&batches, &private); e != nil {
			return e
		}
		if batches != 1 || private != 0 {
			t.Fatalf("public counts %d, private tables %d", batches, private)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAttestedReplayKeepsRepeatedCommands(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "campus.sqlite")
	db, err := environment.OpenWriter(ctx, path, "campus")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := device.Device{ID: "switch", Mgmt: netip.MustParseAddr("192.0.2.1"), Site: "hq", Labels: map[string]string{"api_key": "private", "tier": "core"}}
	r := cache.Receipt{Device: d, Stored: true, Source: cache.SourceCollected}
	start := time.Now().UTC()
	raw := capture.Capture{Host: d.Mgmt, DeviceKey: r.DeviceKey(), Outputs: []capture.Output{
		{Command: "verify", Raw: "first\r\n", RecordedAt: start, RecordedPrompts: &capture.Prompts{Before: "sw>", After: "sw#"}},
		{Command: "verify", Raw: "second", RecordedAt: start.Add(time.Second)},
	}}
	dim := cache.DimensionReceipt{Dimension: "configuration", Source: cache.SourceCollected, Status: evidence.StatusComplete}
	for _, o := range raw.Outputs {
		dim.Commands = append(dim.Commands, cache.CommandReceipt{Source: cache.SourceCollected, Command: o.Command, Digest: o.Digest(), ObservedAt: o.RecordedAt})
	}
	r.Dimensions = []cache.DimensionReceipt{dim}
	var spool environment.CaptureSpool
	defer spool.Close()
	if err = spool.Put(ctx, raw); err != nil {
		t.Fatal(err)
	}
	c := environment.NewCollection("swtele", start)
	if err = db.SaveStream(ctx, c, spool.Members(ctx, []cache.Receipt{r}, nil)); err != nil {
		t.Fatal(err)
	}
	m, err := environment.LoadMember(ctx, path, c.ID, r.DeviceKey())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(raw, m.Capture) {
		t.Fatalf("altered raw command series: %+v", m.Capture)
	}
	older := environment.NewCollection("swtele", start.Add(-time.Hour))
	d.Site = "retired"
	older.Devices = []environment.Member{{Device: d, Receipt: cache.Receipt{Device: d}}}
	if err = db.Save(ctx, older); err != nil {
		t.Fatal(err)
	}
	err = environment.Read(ctx, path, func(db *sql.DB) error {
		var site, labels string
		if e := db.QueryRowContext(ctx, "SELECT site,labels FROM v1_devices").Scan(&site, &labels); e != nil {
			return e
		}
		if site != "hq" || labels != `{"tier":"core"}` {
			t.Fatalf("incorrect public metadata %s %s", site, labels)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	members, err := environment.CurrentMembers(ctx, path, "swtele", []device.Device{d})
	if err != nil || len(members) != 1 || members[0].Device.Site != "hq" {
		t.Fatalf("latest replay: %+v, %v", members, err)
	}
	scope, err := device.ParseSelector("site=retired")
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := environment.CollectionMembers(ctx, path, "swtele", older.ID, scope)
	if err != nil || len(pinned) != 1 || pinned[0].Device.Site != "retired" {
		t.Fatalf("pinned identity changed: %+v %v", pinned, err)
	}
	if _, err := environment.CollectionMembers(ctx, path, "fabric", older.ID, scope); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign collection: %v", err)
	}

}

func TestReadersSeeOnlyCommittedCollections(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	count := func(want int) error {
		return environment.Read(ctx, path, func(db *sql.DB) error {
			var n int
			if err := db.QueryRowContext(ctx, "SELECT count(*) FROM v1_plans").Scan(&n); err != nil {
				return err
			}
			if n != want {
				t.Fatalf("published %d plans, expected %d", n, want)
			}
			return nil
		})
	}
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO plans VALUES('p','fabric','planned','')"); err != nil {
			return err
		}
		return count(0)
	}); err != nil {
		t.Fatal(err)
	}
	if err = count(1); err != nil {
		t.Fatal(err)
	}
}
