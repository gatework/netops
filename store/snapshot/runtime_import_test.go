package snapshot_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestCurrentImportRejectsLegacy(t *testing.T) {
	t.Parallel()
	dev := device.Device{ID: "edge", Mgmt: host, Platform: "switch"}
	inv, _ := device.New([]device.Device{dev})
	for _, version := range []int{0, 1} {
		src, root := t.TempDir(), filepath.Join(t.TempDir(), "cache")
		dir := filepath.Join(src, host.String())
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(dir, "01-show")
		if err := os.WriteFile(base+".txt", []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		meta := fmt.Sprintf(`{"schema":%d,"sequence":1,"command":"show","host":"192.0.2.222","success":true,"error":"timeout","bytes":4,"sha256":%q,"recorded_at":"2025-01-01T00:00:00Z"}`, version, evidence.DigestString("data"))
		if err := os.WriteFile(base+".json", []byte(meta), 0600); err != nil {
			t.Fatal(err)
		}
		for _, preview := range []bool{true, false} {
			res, _, err := snapshot.ImportSet(t.Context(), root, "lab", inv, src, preview)
			if !errors.Is(err, snapshot.ErrCorrupt) || res.Updated != 0 {
				t.Errorf("schema %d preview=%t updated=%d err=%v", version, preview, res.Updated, err)
			}
			if _, ok, err := snapshot.NewFleet(root, inv).Load(t.Context(), host); ok || err != nil {
				t.Errorf("legacy evidence reached live cache: %v %v", ok, err)
			}
		}
	}
}

func currentExport(t *testing.T, src string, d device.Device) capture.Capture {
	t.Helper()
	c := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{
		{Command: "show", Raw: "new", RecordedAt: t0, CollectionID: "sample", Identity: evidence.IdentityMatched},
		{Command: "check", Raw: "two", RecordedAt: t0, CollectionID: "sample", Identity: evidence.IdentityMismatch},
	}}
	if err := snapshot.WriteExport(t.Context(), filepath.Join(src, d.Mgmt.String()), "lab", d, c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestImportDemotesPositiveIdentity(t *testing.T) {
	t.Parallel()
	dev := device.Device{ID: "edge", Mgmt: host, Platform: "switch", Labels: map[string]string{"view": "a"}}
	inv, _ := device.New([]device.Device{dev})
	src, root := t.TempDir(), t.TempDir()
	c := currentExport(t, src, dev)
	private, err := snapshot.OpenDevice(t.TempDir(), dev)
	if err != nil {
		t.Fatal(err)
	}
	if err := private.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	got, ok, err := private.Load(t.Context(), host)
	if err != nil || !ok || !got.Outputs[0].SameObservation(c.Outputs[0]) {
		t.Fatalf("private: %+v %v", got, err)
	}
	res, set, err := snapshot.ImportSet(t.Context(), root, "lab", inv, src, false)
	if err != nil || res.Updated != 1 {
		t.Fatalf("import: %+v %v", res, err)
	}
	fixed, err := set.ReadCommands(t.Context(), host, nil)
	if err != nil {
		t.Fatal(err)
	}
	active, ok, err := snapshot.NewFleet(root, inv).Load(t.Context(), host)
	if err != nil || !ok {
		t.Fatalf("active: %v %v", ok, err)
	}
	for _, got := range []capture.Capture{fixed, active} {
		if len(got.Outputs) != 2 || got.Outputs[0].Identity != evidence.IdentityUnavailable || got.Outputs[1].Identity != evidence.IdentityMismatch ||
			got.Outputs[0].CollectionID != c.Outputs[0].CollectionID {
			t.Fatalf("untrusted identity: %+v", got)
		}
	}
}

func corruptExport(t *testing.T, dir, field string, value any) {
	t.Helper()
	base := filepath.Join(dir, "02-check")
	if field == "body" {
		if err := os.Remove(base + ".txt"); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(base + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if value == nil {
		delete(m, field)
	} else {
		m[field] = value
	}
	raw, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if field == "duplicate" {
		raw = append([]byte(`{"success":true,`), raw[1:]...)
	}
	if err := os.WriteFile(base+".json", raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestImportValidatesWholeRuntimeSetBeforePromotion(t *testing.T) {
	t.Parallel()
	first := device.Device{ID: "edge", Mgmt: host, Platform: "switch"}
	second := device.Device{ID: "core", Mgmt: netip.MustParseAddr("192.0.2.2"), Platform: "switch", Labels: map[string]string{"view": "b"}}
	inv, _ := device.New([]device.Device{first, second})
	for field, value := range map[string]any{
		"schema": 1, "environment": "elsewhere", "device_key": "other", "host": "192.0.2.3", "view": "a", "command_count": 3, "sequence": 1,
		"error": "timeout", "success": nil, "recorded_at": nil, "bytes": 7, "sha256": evidence.DigestString("wrong"), "body": nil, "duplicate": nil,
		"unknown": true, "identity": "ambiguous",
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			src, root := t.TempDir(), t.TempDir()
			currentExport(t, src, first)
			currentExport(t, src, second)
			corruptExport(t, filepath.Join(src, second.Mgmt.String()), field, value)
			active, err := snapshot.OpenDevice(root, first)
			if err != nil {
				t.Fatal(err)
			}
			old := capture.Output{Command: "show", Raw: "previous", RecordedAt: t0.Add(-time.Hour), CollectionID: "old", Identity: evidence.IdentityMatched}
			if err := active.Save(t.Context(), capture.Capture{Host: host, Outputs: []capture.Output{old}}); err != nil {
				t.Fatal(err)
			}
			for _, preview := range []bool{true, false} {
				res, set, err := snapshot.ImportSet(t.Context(), root, "lab", inv, src, preview)
				if !errors.Is(err, snapshot.ErrCorrupt) || res.Updated != 0 || set != nil {
					t.Fatalf("preview=%v: %+v %v", preview, res, err)
				}
				got, ok, err := active.Load(t.Context(), host)
				if err != nil || !ok || len(got.Outputs) != 1 || !old.SameObservation(got.Outputs[0]) {
					t.Fatalf("changed first member: %+v %v", got, err)
				}
				if ids, err := snapshot.SetIDs(root); err != nil || len(ids) != 0 {
					t.Fatalf("published invalid set: %v %v", ids, err)
				}
			}
		})
	}
}

func TestReadExportEnforcesScopeAndCompleteness(t *testing.T) {
	t.Parallel()
	dev := device.Device{ID: "edge", Mgmt: host, Platform: "switch", Labels: map[string]string{"view": "a"}}
	src := t.TempDir()
	currentExport(t, src, dev)
	path := filepath.Join(src, host.String())
	got, err := snapshot.ReadExport(t.Context(), path, "lab", dev)
	if err != nil || len(got.Outputs) != 2 || got.Outputs[0].Identity != evidence.IdentityUnavailable || got.Outputs[1].Identity != evidence.IdentityMismatch {
		t.Fatalf("unverified identity: %v", err)
	}
	reject := func(scope string, d device.Device) {
		t.Helper()
		c, err := snapshot.ReadExport(t.Context(), path, scope, d)
		if err == nil || !c.Empty() {
			t.Fatal("accepted mismatched or incomplete evidence")
		}
	}
	reject("other", dev)
	other := dev.Clone()
	other.Labels["view"] = "b"
	reject("lab", other)
	other = dev.Clone()
	other.ID = "different"
	reject("lab", other)
	corruptExport(t, path, "sha256", evidence.DigestString("tampered"))
	reject("lab", dev)
}
