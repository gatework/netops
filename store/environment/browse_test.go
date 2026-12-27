package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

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
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := environment.ListBatches(canceled, db, ref, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
