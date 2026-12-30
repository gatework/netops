package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/environment"
)

func TestPrivateReplayScopeAndIntegrity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	c := environment.Collection{ID: "one", Module: "unit", Devices: []environment.Member{m}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	db, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(root, "public.sqlite")
	if err := environment.Export(ctx, db, public, false); err != nil {
		t.Fatal(err)
	}
	ref := environment.CollectionRef{Environment: "lab", Module: "unit", ID: c.ID}
	check := func(path string, r environment.CollectionRef) {
		t.Helper()
		if _, err := environment.PinnedMember(ctx, path, r, key); !errors.Is(err, environment.ErrReplayUnavailable) {
			t.Fatal(err)
		}
		if _, err := environment.ListMembers(ctx, path, r, 0, 1); !errors.Is(err, environment.ErrReplayUnavailable) {
			t.Fatal(err)
		}
		if _, err := environment.ListBatches(ctx, path, r, 1); !errors.Is(err, environment.ErrReplayUnavailable) {
			t.Fatal(err)
		}
	}
	devices := func() error {
		return environment.Read(ctx, db, func(conn *sql.DB) error {
			batch, err := environment.OpenPinnedBatch(ctx, conn, ref)
			if err != nil {
				return err
			}
			defer batch.Close()
			got, err := batch.Devices(ctx)
			if err != nil {
				return err
			}
			if len(got) != 1 || cache.DeviceKey(got[0], got[0].Labels["view"]) != key {
				t.Error("unexpected batch membership")
			}
			_, err = batch.Member(ctx, key)
			return err
		})
	}
	if err := devices(); err != nil {
		t.Fatal(err)
	}
	check(public, ref)
	other := ref
	other.Module = "foreign"
	check(db, other)
	other = ref
	other.Environment = "foreign"
	check(db, other)
	if _, err := environment.PinnedMember(ctx, db, ref, key); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.PinnedMember(ctx, db, ref, "unknown"); !errors.Is(err, environment.ErrReplayUnavailable) {
		t.Fatal(err)
	}
	writer, err := environment.OpenWriter(ctx, db, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	for _, statement := range []string{
		"UPDATE observations SET status='failed'",
		"UPDATE observations SET status='complete'; UPDATE private_members SET receipt_json=json_set(receipt_json,'$.device.id','wrong')",
	} {
		err := writer.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, statement); return err })
		if err != nil {
			t.Fatal(err)
		}
		if got, err := environment.PinnedMember(ctx, db, ref, key); err == nil || len(got.Capture.Outputs) != 0 {
			t.Fatal("corrupt replay accepted")
		}
	}
	if got, err := environment.ListMembers(ctx, db, ref, 0, 1); err == nil || len(got) != 0 {
		t.Error("corrupt receipt accepted in the member directory")
	}
	if err := devices(); err == nil {
		t.Error("corrupt receipt accepted by pinned reader")
	}
	head := ref
	head.ID = ""
	if got, err := environment.ListBatches(ctx, db, head, 1); err == nil || len(got) != 0 {
		t.Error("corrupt receipt accepted in the batch directory")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := environment.ListBatches(canceled, db, ref, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDirectoryPreservesIdentityFailures(t *testing.T) {
	t.Parallel()
	ctx, f := t.Context(), newRotationFixture(t)
	c := historyFixture(f.device, f.now, "conflict", "bytes", "cpu")
	c.Devices[0].Capture.Outputs[0].Identity = cache.IdentityMismatch
	c.Devices[0].Receipt.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
	other := f.device
	other.ID = "second"
	c.Devices = append(c.Devices, historyFixture(other, f.now, "conflict", "bytes", "cpu").Devices[0])
	f.save(t, c)
	ref := environment.CollectionRef{Module: c.Module, Environment: "lab"}
	batches, err := environment.ListBatches(ctx, f.path, ref, 1)
	if err != nil || len(batches) != 1 || batches[0].Members != 2 || batches[0].Failed != 1 {
		t.Errorf("all devices: %+v err=%v", batches, err)
	}
	for _, id := range []string{f.device.ID, other.ID} {
		filter := func(d device.Device) bool { return d.ID == id }
		got, err := environment.ListScopedBatches(ctx, f.path, ref, 1, filter)
		if err != nil || len(got) != 1 || got[0].Members != 1 || (got[0].Failed == 1) != (id == f.device.ID) {
			t.Errorf("device %s: %+v err=%v", id, got, err)
		}
	}
	got, err := environment.CurrentMembersFor(ctx, f.path, c.Module, []device.Device{f.device}, nil)
	if err != nil || len(got) != 1 || failure.Primary(got[0].Err) != failure.CodeDrifted || len(got[0].Capture.Outputs) != 0 || len(got[0].ObservationIDs) != 0 {
		t.Errorf("current exposed a conflicting member: %d rows, err=%v", len(got), err)
	}
}
