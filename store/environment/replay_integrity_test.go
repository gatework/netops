package environment_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/store/environment"
)

func TestReplayChecksAttestedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, statement string }{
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
			if got, err := environment.CollectionMembers(ctx, path, c.Module, c.ID, device.Selector{}); err == nil || len(got) > 0 {
				t.Error("batch replay accepted mismatched receipt")
			}
		})
	}
}

func TestLegacyReplayRemainsUnattested(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	m := handoffMember(t)
	m.Projection = nil
	m.Receipt.Dimensions[0].Commands = nil
	c := environment.Collection{ID: "legacy", Module: "test", Devices: []environment.Member{m}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	key := m.Receipt.DeviceKey()
	if got, err := environment.LoadMember(ctx, path, c.ID, key); err != nil || got.Capture.Empty() {
		t.Fatalf("legacy metadata lost: %v", err)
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
