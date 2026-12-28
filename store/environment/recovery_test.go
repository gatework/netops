package environment_test

import (
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

func TestCommitHoldsAndProjectionHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := historyFixture(device.Device{ID: "unit", Mgmt: netip.MustParseAddr("192.0.2.1")}, time.Now().UTC(), "committed", "raw", "cpu")
	pending := env.Hold{CollectionID: c.ID, Kind: "pending", Owner: c.ID}
	missing := env.Hold{CollectionID: "unknown", Kind: "pending", Owner: c.ID}
	c.CommitHolds = []env.Hold{pending, missing}
	ref := env.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
	if err := db.Save(ctx, c); err == nil {
		t.Fatal("published evidence without acquiring every source")
	}
	if _, err := env.DescribeBatch(ctx, path, ref); !errors.Is(err, env.ErrReplayUnavailable) {
		t.Fatalf("rolled-back acquisition visible: %v", err)
	}
	c.CommitHolds = []env.Hold{pending}
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	check := func(want env.Hold) {
		t.Helper()
		items, more, err := env.ListHolds(ctx, path, "lab", env.Hold{}, 10, 0)
		if err != nil || more || !slices.Equal(items, []env.Hold{want}) {
			t.Fatalf("got %v %v %v, want %v", items, more, err, want)
		}
	}
	check(pending)
	published := env.Hold{CollectionID: c.ID, Kind: "ledger", Owner: "batch"}
	if err := db.ExchangeHolds(ctx, []env.Hold{published, missing}, c.CommitHolds); err == nil {
		t.Fatal("released pending before acquiring all ledger references")
	}
	check(pending)
	if err := db.ExchangeHolds(ctx, []env.Hold{published}, c.CommitHolds); err != nil {
		t.Fatal(err)
	}
	check(published)
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	check(published)
}

func TestWalkCollectionMembersStopsAtVisitorError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx := t.Context()
	at := time.Now().UTC()
	a := historyFixture(device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}, at, "run", "raw A", "cpu")
	b := historyFixture(device.Device{ID: "b", Mgmt: netip.MustParseAddr("192.0.2.2")}, at, "run", "raw B", "cpu")
	a.Devices = append(a.Devices, b.Devices...)
	if err := env.Publish(ctx, root, "lab", a); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "lab.sqlite")
	ref := env.CollectionRef{Environment: "lab", Module: a.Module, ID: a.ID}
	summary, err := env.DescribeBatch(ctx, path, ref)
	if err != nil || summary.ID != a.ID || summary.Members != 2 || summary.Failed != 0 {
		t.Fatal(summary, err)
	}
	ref.Environment = "other"
	if _, err := env.DescribeBatch(ctx, path, ref); !errors.Is(err, env.ErrReplayUnavailable) {
		t.Fatal(err)
	}
	metadata, err := env.WalkCollectionMembers(ctx, path, a.Module, a.ID, device.Selector{}, func(env.Member) error { return nil })
	if err != nil || metadata != summary {
		t.Fatal(metadata, summary, err)
	}
	stop := errors.New("visitor stopped")
	seen := 0
	_, err = env.WalkCollectionMembers(ctx, path, a.Module, a.ID, device.Selector{}, func(m env.Member) error {
		seen++
		if len(m.Capture.Outputs) != 1 || !m.Receipt.BatchStored {
			t.Fatal("unverified member")
		}
		return stop
	})
	if seen != 1 || !errors.Is(err, stop) {
		t.Fatal(seen, err)
	}
}
