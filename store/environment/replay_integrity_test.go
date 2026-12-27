package environment_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/environment"
)

func TestReplayChecksAttestedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, statement string }{
		{"selection", "UPDATE private_members SET device_json=json_set(device_json,'$.id','another-device')"},
		{"source", "UPDATE private_members SET receipt_json=replace(receipt_json,'collected','reused')"},
		{"batch", "UPDATE private_members SET receipt_json=json_set(receipt_json,'$.batch_stored',json('false'))"},
		{"identity", "UPDATE private_members SET receipt_json=json_set(receipt_json,'$.device.id','other')"},
		{"digest", "UPDATE private_members SET receipt_json=json_set(receipt_json,'$.dimensions[0].commands[0].sha256',lower(hex(zeroblob(32))))"},
		{"time", "UPDATE private_members SET receipt_json=json_set(receipt_json,'$.dimensions[0].commands[0].observed_at','2001-01-02T00:00:00Z')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			path, err := environment.Path(t.TempDir(), "lab")
			if err != nil {
				t.Fatal(err)
			}
			db, err := environment.OpenWriter(ctx, path, "lab")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m := handoffMember(t)
			m.Projection = nil
			c := environment.Collection{ID: "pinned", Module: "test", Devices: []environment.Member{m}}
			if err := db.Save(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := db.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, tc.statement); return err }); err != nil {
				t.Fatal(err)
			}
			if got, err := environment.LoadMember(ctx, path, c.ID, m.Receipt.DeviceKey()); failure.Primary(err) != failure.CodeStorage || !got.Capture.Empty() {
				t.Error("raw replay accepted mismatched receipt")
			}
			if got, err := environment.CurrentMembers(ctx, path, c.Module, nil); err == nil || len(got) > 0 {
				t.Error("latest replay accepted mismatched receipt")
			}
			selected, err := device.ParseSelector("id=leaf")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := environment.CollectionMembers(ctx, path, c.Module, c.ID, selected); err == nil || len(got) > 0 {
				t.Error("batch replay accepted mismatched receipt")
			}
		})
	}
}

func TestUnattestedWriteAndReplayRejected(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	m := handoffMember(t)
	m.Projection = nil
	m.Receipt.Dimensions[0].Commands = nil
	c := environment.Collection{ID: "legacy", Module: "test", Devices: []environment.Member{m}}
	if err := environment.Publish(ctx, root, "lab", c); !errors.Is(err, environment.ErrUnattestedCommand) {
		t.Fatalf("unattested write: %v", err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	key := m.Receipt.DeviceKey()
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c.Devices[0] = handoffMember(t)
	c.Devices[0].Projection = nil
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE private_members SET receipt_json=json_remove(receipt_json,'$.dimensions[0].commands')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := environment.LoadMember(ctx, path, c.ID, key); !errors.Is(err, environment.ErrUnattestedCommand) || !got.Capture.Empty() {
		t.Fatalf("unattested read: %v", err)
	}
	if _, err := environment.PinnedMember(ctx, path, environment.CollectionRef{Environment: "lab", ID: c.ID, Module: c.Module}, key); !errors.Is(err, environment.ErrUnattestedCommand) {
		t.Fatalf("legacy proof: %v", err)
	}
}

func TestSpoolProjectionCannotChangeSourceReceipts(t *testing.T) {
	t.Parallel()
	m := handoffMember(t)
	var spool environment.CaptureSpool
	defer spool.Close()
	if err := spool.Put(t.Context(), m.Capture); err != nil {
		t.Fatal(err)
	}
	for _, err := range spool.Members(t.Context(), []cache.Receipt{m.Receipt}, func(row *environment.Member) {
		row.Device.Labels["view"] = "other"
		row.Receipt.Dimensions[0].Commands[0].Command = "changed"
	}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.Receipt.Device.Labels["view"] != "dc" || m.Receipt.Dimensions[0].Commands[0].Command != "show member" {
		t.Fatal("projection mutated source receipt")
	}
}

func TestRepeatedProofsWithoutProjection(t *testing.T) {
	t.Parallel()
	m := handoffMember(t)
	m.Projection = nil
	m.Receipt.Source, m.Receipt.Stored = cache.SourceFallback, false
	d := m.Receipt.Dimensions[0]
	reused := d.Commands[0]
	reused.Source = cache.SourceReused
	fallback := reused
	fallback.Source = cache.SourceFallback
	fallback.ObservedAt = reused.ObservedAt.In(time.FixedZone("offset", 3600))
	d.Source, d.Commands = reused.Source, []cache.CommandReceipt{reused, reused}
	b := d
	b.Dimension, b.Source, b.Commands = "other", fallback.Source, []cache.CommandReceipt{fallback}
	for _, dims := range [][]cache.DimensionReceipt{{d, b}, {b, d}} {
		ctx, root := t.Context(), t.TempDir()
		m.Receipt.Dimensions = dims
		c := environment.Collection{ID: "same", Module: "test", Devices: []environment.Member{m}}
		if err := environment.Publish(ctx, root, "lab", c); err == nil {
			t.Fatal("one output attested two executions")
		}
		c.Devices[0].Capture.Outputs = append(c.Devices[0].Capture.Outputs, m.Capture.Outputs[0])
		if err := environment.Publish(ctx, root, "lab", c); err != nil {
			t.Fatal(err)
		}
		path, err := environment.Path(root, "lab")
		if err != nil {
			t.Fatal(err)
		}
		ref := environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
		got, err := environment.PinnedMember(ctx, path, ref, m.Receipt.DeviceKey())
		if err != nil || len(got.Proofs) != 2 || got.Proofs[0].Source != fallback.Source || got.Proofs[1].Source != reused.Source {
			t.Fatalf("crossed proofs %v: %v", got.Proofs, err)
		}
		if got.Receipt.Stored || !got.Receipt.BatchStored || c.Devices[0].Receipt.BatchStored {
			t.Fatal("batch commit confused with snapshot or uncommitted receipt")
		}
	}
}

func TestManagedSpoolLifetime(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "run", "wireless", "tmp")
	spool := environment.NewCaptureSpool(base)
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	m := handoffMember(t)
	if err := spool.Put(t.Context(), m.Capture); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatal(entries, err)
	}
	if err := spool.Close(); err != nil {
		t.Fatal(err)
	}
	if entries, err = os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
