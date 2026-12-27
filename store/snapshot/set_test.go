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
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestPinnedImport(t *testing.T) {
	ctx := t.Context()
	d := device.Device{ID: "sw", Mgmt: netip.MustParseAddr("192.0.2.10"), Platform: "nxos"}
	inv, _ := device.New([]device.Device{d})
	root := filepath.Join(t.TempDir(), "cache")
	src := t.TempDir()
	path := filepath.Join(src, d.Mgmt.String())
	c := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "show clock", Raw: "one", RecordedAt: time.Unix(100, 0).UTC()}}}
	write := func() {
		t.Helper()
		if err := snapshot.WriteExport(ctx, path, "lab", d, c); err != nil {
			t.Fatal(err)
		}
	}
	write()
	imp := func(preview bool) *snapshot.Set {
		t.Helper()
		_, s, err := snapshot.ImportSet(ctx, root, "lab", inv, src, preview)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	preview := imp(true)
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created state: %v", err)
	}
	first := imp(false)
	if first.ID != preview.ID || imp(false).ID != first.ID {
		t.Fatal("unstable import ID")
	}
	c.Outputs[0].Raw = "two"
	c.Outputs[0].RecordedAt = time.Unix(200, 0).UTC()
	write()
	if imp(false).ID == first.ID {
		t.Fatal("new observations reused old ID")
	}
	c.Outputs[0].Raw = "old"
	c.Outputs[0].RecordedAt = time.Unix(50, 0).UTC()
	write()
	imp(false)
	cur, ok, err := snapshot.NewFleet(root, inv).Load(ctx, d.Mgmt)
	if err != nil || !ok || cur.Outputs[0].Raw != "two" {
		t.Fatal("older import replaced current observation")
	}
	frozen, err := snapshot.ReadAll(ctx, first.RuntimeDir())
	if err != nil || len(frozen) != 1 || frozen[0].Outputs[0].Raw != "one" {
		t.Fatal("first import changed")
	}
	other := device.Device{ID: "absent", Mgmt: netip.MustParseAddr("192.0.2.20"), Platform: "nxos"}
	both, report := device.New([]device.Device{d, other})
	if report.Accepted != 2 {
		t.Fatal(report)
	}
	for _, dir := range []string{src, t.TempDir()} {
		if dir != src {
			if err := os.WriteFile(filepath.Join(dir, "sw-192.0.2.10.txt"), []byte("hostname sw"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		_, set, err := snapshot.ImportSet(ctx, root, "lab", both, dir, false)
		if err == nil || set == nil || len(set.Manifest.Members) != 2 {
			t.Fatalf("expected a partial import, got set %v, err %v", set, err)
		}
		missing := set.Manifest.Members[1]
		if missing.Device.ID != other.ID || missing.Status != "missing" || missing.Digest != "" {
			t.Fatalf("missing device receipt: %+v", missing)
		}
	}
	if err := first.Manifest.Members[0].VerifyCapture(cur); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("accepted a newer capture: %v", err)
	}
	d.ID = "replacement"
	reassigned, _ := device.New([]device.Device{d})
	if _, err := snapshot.OpenBoundSet(ctx, root, "lab", first.ID, reassigned); err == nil {
		t.Fatal("replayed reassigned device")
	}
}
