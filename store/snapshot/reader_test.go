package snapshot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/snapshot"
)

func readerFixture(tb testing.TB, count int) (string, string, *device.Inventory) {
	tb.Helper()
	root := tb.TempDir()
	host := netip.MustParseAddr("2001:db8::1")
	m := snapshot.Manifest{Schema: snapshot.Schema, Environment: "lab", Kind: "configuration", Skipped: []netip.Addr{netip.MustParseAddr("192.0.2.2")}}
	var devices []device.Device
	for i := range count {
		d := device.Device{ID: fmt.Sprintf("sw-%d", i), Mgmt: host, Platform: "h3c", Labels: map[string]string{"view": "default"}}
		devices = append(devices, d)
		m.Members = append(m.Members, snapshot.Member{Device: d, Status: "missing"})
		host = host.Next()
	}
	b, err := json.Marshal(m)
	if err != nil {
		tb.Fatal(err)
	}
	id := string(evidence.DigestOf(b))
	if err := os.Mkdir(filepath.Join(root, id), 0700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, id, "manifest.json"), b, 0600); err != nil {
		tb.Fatal(err)
	}
	inv, report := device.New(devices)
	if report.Accepted != count {
		tb.Fatal(report)
	}
	return root, id, inv
}

func TestSetReaderRevalidatesOnEveryRead(t *testing.T) {
	t.Parallel()
	root, id, inv := readerFixture(t, 2)
	var reader snapshot.SetReader
	load := func() (*snapshot.Set, error) { return reader.OpenBoundSetAt(t.Context(), root, "lab", id, inv) }
	s, err := load()
	if err != nil {
		t.Fatal(err)
	}
	s.Manifest.Members[0].Device.Labels["view"] = "other"
	s.Manifest.Members[0].Status = "available"
	s.Manifest.Skipped[0] = netip.Addr{}
	s.ID = "replaced"
	s, err = load()
	if err != nil || s.Manifest.Members[0].Device.Labels["view"] != "default" || s.Manifest.Members[0].Status != "missing" || !s.Manifest.Skipped[0].IsValid() || s.ID != id {
		t.Fatal("mutations reached shared manifest", err)
	}
	ds := inv.All()
	ds[1].Platform = "other"
	changed, _ := device.New(ds)
	if _, err := reader.OpenBoundSetAt(t.Context(), root, "lab", id, changed); err == nil {
		t.Fatal("ignored inventory change")
	}
	if _, err := reader.OpenBoundSetAt(t.Context(), root, "other", id, inv); err == nil {
		t.Fatal("ignored environment change")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reader.OpenBoundSetAt(ctx, root, "lab", id, inv); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	path := filepath.Join(root, id, "manifest.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-1] = ' '
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatal("ignored corrupt manifest", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := load(); err == nil {
		t.Fatal("reused removed manifest")
	}
}

func TestSetReaderConcurrent(t *testing.T) {
	t.Parallel()
	root, id, inv := readerFixture(t, 4)
	var reader snapshot.SetReader
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s, err := reader.OpenBoundSetAt(t.Context(), root, "lab", id, inv)
			if err != nil {
				t.Error(err)
				return
			}
			s.Manifest.Members[0].Device.Labels["view"] = "other"
		})
	}
	wg.Wait()
}

func BenchmarkBoundManifest(b *testing.B) {
	root, id, inv := readerFixture(b, 1000)
	var reader snapshot.SetReader
	for _, tc := range []struct {
		name string
		open func(context.Context, string, string, string, *device.Inventory) (*snapshot.Set, error)
	}{{"independent", snapshot.OpenBoundSetAt}, {"repeated", reader.OpenBoundSetAt}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			ctx := b.Context()
			for b.Loop() {
				if _, err := tc.open(ctx, root, "lab", id, inv); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
