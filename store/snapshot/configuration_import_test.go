package snapshot_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/backup"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestConfigurationImportOrderAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	src, root := t.TempDir(), t.TempDir()
	paths := snapshot.StoragePaths{Cache: filepath.Join(root, "cache"), Snapshots: filepath.Join(root, "sets"),
		Configurations: filepath.Join(root, "archive")}
	const count = 8
	devices := make([]device.Device, count)
	at := time.Unix(1234, 0)
	write := func(d device.Device, text string, observed time.Time) {
		t.Helper()
		path := filepath.Join(src, backup.Target(d).File)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, observed, observed); err != nil {
			t.Fatal(err)
		}
	}
	for n := range devices {
		name := fmt.Sprintf("sw%02d", n)
		devices[n] = device.Device{ID: name, Name: name, Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(n + 1)}), Platform: "nxos"}
		write(devices[n], "hostname "+name, at)
	}
	reversed := slices.Clone(devices)
	slices.Reverse(reversed)
	inv, _ := device.New(reversed)
	run := func(preview bool) (snapshot.ImportResult, *snapshot.Set, error) {
		return snapshot.ImportSetAt(ctx, paths, "lab", inv, src, preview)
	}
	preview, plan, err := run(true)
	if err != nil || preview.Updated != count || plan == nil {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	if _, err := os.Stat(paths.Configurations); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview touched archive: %v", err)
	}
	for _, want := range []int{count, 0} {
		result, set, err := run(false)
		if err != nil || result.Updated != want || set == nil || set.ID != plan.ID {
			t.Fatalf("import: %+v, %v", result, err)
		}
		dir, err := backup.Open(ctx, set.ConfigDir())
		if err != nil {
			t.Fatal(err)
		}
		records := dir.Records()
		if len(records) != count || len(set.Manifest.Members) != count {
			t.Fatal("lost receipts")
		}
		for n, d := range devices {
			text, m, err := set.ReadConfig(ctx, d.Mgmt)
			if err != nil || text != "hostname "+d.Name || m.Device.ID != d.ID ||
				set.Manifest.Members[n].Device.ID != d.ID || records[n].Host != d.Mgmt {
				t.Fatalf("receipt mismatch at %d: %+v, %v", n, m, err)
			}
		}
	}
	// Two same-time conflicts must keep their archive heads. An unrelated
	// newer device is committed even with an unreadable member in the set.
	write(devices[1], "changed", at)
	write(devices[2], "newer", at.Add(time.Minute))
	write(devices[4], "changed", at)
	write(devices[6], "", at)
	result, set, err := run(false)
	if err == nil || result.Updated != 1 || set == nil || set.Manifest.Members[6].Status != "invalid" {
		t.Fatalf("partial import: %+v, %v", result, err)
	}
	first, second := strings.Index(err.Error(), "sw01:"), strings.Index(err.Error(), "sw04:")
	if first < 0 || second <= first {
		t.Fatalf("unordered conflicts: %v", err)
	}
	a, err := archive.OpenExisting(paths.Configurations)
	if err != nil {
		t.Fatal(err)
	}
	for n, d := range devices {
		head, err := a.Head(ctx, store.DeviceKey(d, ""))
		if err != nil {
			t.Fatal(err)
		}
		want := "hostname " + d.Name
		if n == 2 {
			want = "newer"
		}
		if text, err := a.Get(ctx, head.Version); err != nil || text != want {
			t.Fatalf("archive mismatch at %d: %v", n, err)
		}
	}
}
