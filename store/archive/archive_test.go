package archive_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/config"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/store/archive"
)

var day = time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)

func backup(text string, at time.Time) config.Backup {
	return config.Backup{Device: "sw1", Text: text, Normalized: evidence.DigestString(text), At: at, Source: "backup"}
}

func TestArchive(t *testing.T) {
	t.Parallel()
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	r1, err := a.Put(ctx, backup("hostname sw1\n", day))
	if err != nil || !r1.Changed || r1.Version.Seq != 1 {
		t.Fatalf("first put %+v %v", r1, err)
	}
	r2, _ := a.Put(ctx, backup("hostname sw1\n", day.Add(24*time.Hour)))
	if r2.Changed {
		t.Error("unchanged backup stored again")
	}
	if checked, _ := a.Checked(ctx, "sw1"); !checked.Equal(day.Add(24 * time.Hour)) {
		t.Errorf("checked %v", checked)
	}
	for _, text := range []string{"hostname sw1\n", "hostname stale\n"} {
		if _, err := a.Put(ctx, backup(text, day.Add(12*time.Hour))); err == nil {
			t.Fatalf("accepted stale observation %q", text)
		}
	}
	if checked, err := a.Checked(ctx, "sw1"); err != nil || !checked.Equal(day.Add(24*time.Hour)) {
		t.Fatalf("stale write changed observation time: %v %v", checked, err)
	}
	r3, _ := a.Put(ctx, backup("hostname sw1-new\n", day.Add(48*time.Hour)))
	if !r3.Changed || r3.Previous.Seq != 1 || r3.Version.Seq != 2 {
		t.Errorf("change %+v", r3)
	}
	if _, err := a.Put(ctx, backup("x", day)); err == nil {
		t.Error("backup older than the latest version accepted")
	}
	v, err := a.At(ctx, "sw1", day.Add(30*time.Hour))
	if err != nil || v.Seq != 1 {
		t.Errorf("At = %+v %v", v, err)
	}
	if text, _ := a.Get(ctx, v); text != "hostname sw1\n" {
		t.Errorf("Get = %q", text)
	}
	if _, err := a.At(ctx, "sw1", day.Add(-time.Hour)); !errors.Is(err, archive.ErrNotFound) {
		t.Errorf("before first: %v", err)
	}
	n, err := a.Prune(ctx, archive.Retention{Keep: 1}, day.Add(72*time.Hour))
	if err != nil || n != 1 {
		t.Errorf("prune %d %v", n, err)
	}
	if _, err := a.Get(ctx, v); !errors.Is(err, archive.ErrNotFound) {
		t.Error("unreferenced object not swept")
	}
	ids, _ := a.Devices(ctx)
	if len(ids) != 1 || ids[0] != "sw1" {
		t.Errorf("devices %v", ids)
	}
}

func TestImportObservationOrder(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "configurations")
	ctx := t.Context()
	entry := backup("hostname sw1", day)
	for _, tc := range []struct {
		e                          config.Backup
		preview, changed, conflict bool
	}{
		{entry, true, true, false}, {entry, false, true, false}, {entry, false, false, false},
		{backup("different", day), false, false, true},
		{backup("older", day.Add(-time.Hour)), false, false, false},
		{backup(entry.Text, day.Add(time.Hour)), false, true, false},
	} {
		changed, err := archive.Import(ctx, root, tc.e, tc.preview)
		if changed != tc.changed || (err != nil) != tc.conflict {
			t.Fatalf("changed %t, err %v", changed, err)
		}
		if tc.preview {
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preview created destination")
			}
		}
	}
	a, err := archive.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.Head(ctx, entry.Device)
	if err != nil || h.Version.Seq != 1 || h.Version.Digest != entry.Normalized || !h.Checked.Equal(day.Add(time.Hour)) {
		t.Fatalf("head %+v, err %v", h, err)
	}
}
