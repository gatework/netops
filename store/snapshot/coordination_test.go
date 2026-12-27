package snapshot_test

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestPruneSkipsActiveGeneration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st, err := snapshot.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := store.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a slow writer from another handle, leaving a stale backup
	// alongside the published directory while preparing its next generation.
	active := []string{"." + host.String() + ".123", host.String() + ".old"}
	for _, name := range append(active, host.String(), ".192.0.2.200.123") {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := files.Lock(t.Context(), "capture/"+host.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Hour)
	n, err := st.Prune(now)
	if closeErr := lock.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || n != 1 {
		t.Fatalf("only the idle device may be pruned, removed %d, err %v", n, err)
	}
	for _, name := range active {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.Prune(now); err != nil || n != len(active) {
		t.Fatalf("unlocked leftovers removed %d, err %v", n, err)
	}
}

func TestImportRejectsHostAliasesBeforeWriting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	cache := filepath.Join(t.TempDir(), "cache")
	d := device.Device{ID: "sw", Mgmt: netip.MustParseAddr("192.0.2.10"), Platform: "nxos"}
	inv, _ := device.New([]device.Device{d})
	for i, name := range []string{"192.0.2.10", "::ffff:192.0.2.10"} {
		c := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "show clock", Raw: name, RecordedAt: t0.Add(time.Duration(i) * time.Hour)}}}
		if err := snapshot.WriteDir(ctx, filepath.Join(dir, name), c); err != nil {
			t.Fatal(err)
		}
	}
	for _, preview := range []bool{true, false} {
		result, set, err := snapshot.ImportSet(ctx, cache, "lab", inv, dir, preview)
		if !errors.Is(err, snapshot.ErrCorrupt) || set != nil || result.Updated != 0 {
			t.Errorf("duplicate host preview=%v updated=%d err=%v", preview, result.Updated, err)
		}
		if _, ok, err := snapshot.NewFleet(cache, inv).Load(ctx, d.Mgmt); err != nil || ok {
			t.Fatalf("ambiguous export touched the live cache, found=%v err=%v", ok, err)
		}
	}
}
