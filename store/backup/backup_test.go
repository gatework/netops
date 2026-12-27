package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/backup"
)

const finished = "2026-10-14T00:00:00Z"

func put(t *testing.T, root, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReuseBindsTheObservationToItsDevice(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	target := device.Device{ID: "switch-a", Mgmt: netip.MustParseAddr("192.0.2.1"), Name: "lab", Vendor: "lab", Platform: "os-a"}
	at, err := time.Parse(time.RFC3339, finished)
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.Begin(t.Context(), st, []device.Device{target}); err != nil {
		t.Fatal(err)
	}
	row, err := backup.Save(t.Context(), st, target, []byte("cfg"), at, cache.SourceCollected)
	if err != nil || !row.Durable {
		t.Fatalf("save: %+v, %v", row, err)
	}
	if err := backup.Finish(t.Context(), st, []backup.FileReceipt{row}); err != nil {
		t.Fatal(err)
	}
	idx := openBackup(t, root)
	if text, observed, ok, err := idx.Reuse(t.Context(), target, at.Add(time.Minute), time.Hour); err != nil || !ok || text != "cfg" || !observed.Equal(at) {
		t.Fatalf("matching identity: %q, %s, %v, %v", text, observed, ok, err)
	}
	changedID, changedPlatform, changedView := target, target, target
	changedID.ID, changedPlatform.Platform, changedView.Labels = "switch-b", "os-b", map[string]string{"view": "other"}
	for _, d := range []device.Device{changedID, changedPlatform, changedView} {
		if text, _, ok, err := idx.Reuse(t.Context(), d, at, time.Minute); err != nil || ok || text != "" {
			t.Fatalf("reused across identity: %+v, %v, %v", d, ok, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if failed, err := backup.Save(ctx, st, target, []byte("new"), at, cache.SourceCollected); !errors.Is(err, context.Canceled) || failed.Durable {
		t.Fatalf("interrupted save: %+v, %v", failed, err)
	}
	changedHost := target
	changedHost.Mgmt = netip.MustParseAddr("192.0.2.2")
	for _, identity := range []*device.Device{&changedID, &changedHost} {
		row.Identity = identity
		if err := backup.Finish(t.Context(), st, []backup.FileReceipt{row}); err != nil {
			t.Fatal(err)
		}
		if idx := openBackup(t, root); idx.Records()[0].Status != backup.StatusConflict {
			t.Fatalf("contradictory receipt identity: %+v", idx.Records()[0])
		}
	}
	row.Identity = nil
	if err := backup.Finish(t.Context(), st, []backup.FileReceipt{row}); err != nil {
		t.Fatal(err)
	}
	idx = openBackup(t, root)
	if text, _, ok, err := idx.Read(t.Context(), target.Mgmt, 100); err != nil || !ok || text != "cfg" {
		t.Fatalf("offline legacy evidence: %q, %v, %v", text, ok, err)
	}
	if text, _, ok, err := idx.Reuse(t.Context(), target, at, time.Minute); err != nil || ok || text != "" {
		t.Fatalf("ambiguous legacy identity: %q, %v, %v", text, ok, err)
	}
}

func TestCompanionInventoryCannotReassignVerifiedConfig(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := device.Device{ID: "original", Name: "lab", Mgmt: netip.MustParseAddr("192.0.2.7"), Platform: "h3c", Site: "core", Labels: map[string]string{"view": "one"}}
	if err := backup.Begin(ctx, st, []device.Device{target}); err != nil {
		t.Fatal(err)
	}
	receipt, err := backup.Save(ctx, st, target, []byte("cfg"), time.Now(), cache.SourceCollected)
	if err != nil {
		t.Fatal(err)
	}
	if err = backup.Finish(ctx, st, []backup.FileReceipt{receipt}); err != nil {
		t.Fatal(err)
	}
	original := openBackup(t, st.Root())
	for _, field := range []string{"same", "id", "site", "view"} {
		other := target.Clone()
		switch field {
		case "id":
			other.ID = "other"
		case "site":
			other.Site = "edge"
		case "view":
			other.Labels["view"] = "two"
		}
		inv, _ := device.New([]device.Device{other})
		d, err := original.WithInventory(inv)
		if err != nil {
			t.Fatal(err)
		}
		o, err := d.VerifiedObservations(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, found, err := d.Read(ctx, target.Mgmt, 100)
		valid := field == "same"
		if err != nil || found != valid || (o.Counts.Available == 1) != valid || (o.Counts.Conflicts == 1) == valid || d.Records()[0].Device().ID != target.ID {
			t.Fatalf("%s: %+v, found=%v err=%v", field, o, found, err)
		}
	}
}

func writeJSON(t *testing.T, root, name string, value any) {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, name, string(b))
}

func selected(host, file string) map[string]string {
	return map[string]string{"host": host, "name": "lab", "vendor": "lab", "backup_filename": file}
}

func success(host, file, body string) map[string]any {
	return map[string]any{
		"host": host, "name": "lab", "vendor": "lab", "status": "backed_up",
		"path": "/copied/from/" + file, "bytes": len(body), "sha256": evidence.DigestString(body), "finished_at": finished,
	}
}

func summary(t *testing.T, root string, rows ...map[string]any) {
	t.Helper()
	writeJSON(t, root, "summary.json", map[string]any{"schema_version": 2, "mode": "backup", "devices": rows})
}

func openBackup(t *testing.T, root string) *backup.Directory {
	t.Helper()
	d, err := backup.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDirectoryRecords(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rows := []map[string]string{
		selected("192.0.2.1", "a.txt"), selected("192.0.2.2", "b.txt"),
		selected("192.0.2.3", "c.txt"), selected("192.0.2.4", "d.txt"),
		selected("::ffff:192.0.2.4", "e.txt"), selected("not-an-address", "f.txt"),
		selected("192.0.2.6", "../x"), selected("192.0.2.7", "same.txt"), selected("192.0.2.8", "same.txt"),
	}
	writeJSON(t, root, "plan.json", map[string]any{"selected": rows})
	put(t, root, "a.txt", "clock\n")
	put(t, root, "b.txt", "stale")
	summary(t, root, success("192.0.2.1", "a.txt", "clock\n"), map[string]any{
		"host": "192.0.2.2", "name": "lab", "vendor": "lab", "status": "failed", "error_code": "login_timeout",
		"diagnostic": "private diagnostic", "finished_at": finished,
	})
	d := openBackup(t, root)
	counts := backup.Counts{Selected: 9, Available: 1, Missing: 2, Invalid: 2, Conflicts: 4}
	if d.Counts() != counts {
		t.Fatalf("counts %v, want %v", d.Counts(), counts)
	}
	records := d.Records()
	if len(records) != len(rows) || len(d.Entries()) != 1 || records[0].CapturedAt.Format(time.RFC3339) != finished ||
		records[0].Digest != string(evidence.DigestString("clock\n")) || records[0].Bytes != 6 {
		t.Fatalf("inventory %v", records)
	}
	for i, want := range []string{"", "login_timeout", "receipt_missing", "duplicate_host", "duplicate_host",
		"invalid_host", "invalid_filename", "duplicate_file", "duplicate_file"} {
		if records[i].Reason != want {
			t.Errorf("reason[%d] = %s, want %s", i, records[i].Reason, want)
		}
	}
	for _, r := range records[1:] {
		if text, _, ok, err := d.Read(t.Context(), r.Host, 20); ok || err != nil || text != "" {
			t.Fatalf("non-readable row %s gave %q, %v, %v", r.Status, text, ok, err)
		}
	}
	records[0].File = "other"
	if text, _, ok, err := d.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 20); !ok || err != nil || text != "clock\n" {
		t.Fatalf("verified data %q, %v, %v", text, ok, err)
	}
	put(t, root, "a.txt", "other\n")
	if text, _, ok, err := d.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 20); ok || !errors.Is(err, backup.ErrIntegrity) || text != "" {
		t.Fatalf("changed content %q, %v, %v", text, ok, err)
	}
	put(t, root, "a.txt", "longer bytes")
	if r := openBackup(t, root).Records()[0]; r.Status != backup.StatusInvalid || r.Reason != "integrity_mismatch" {
		t.Fatalf("changed length: %v", r)
	}
}

func TestDirectoryRequiresMatchingReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
		change       func(r map[string]any)
	}{
		{"name mismatch", "receipt_identity", func(r map[string]any) { r["name"] = "other" }},
		{"file mismatch", "invalid_receipt", func(r map[string]any) { r["path"] = "/elsewhere/other.txt" }},
		{"traversal", "invalid_receipt", func(r map[string]any) { r["path"] = "../a.txt" }},
		{"success with error", "invalid_receipt", func(r map[string]any) { r["error_code"] = "login_timeout" }},
		{"unknown status", "invalid_receipt", func(r map[string]any) { r["status"] = "invented" }},
		{"missing time", "invalid_receipt", func(r map[string]any) { delete(r, "finished_at") }},
		{"bad length", "invalid_receipt", func(r map[string]any) { r["bytes"] = "invalid" }},
		{"missing length", "invalid_receipt", func(r map[string]any) { delete(r, "bytes") }},
		{"missing digest", "invalid_receipt", func(r map[string]any) { delete(r, "sha256") }},
		{"partial", "collection_failed", func(r map[string]any) { r["status"] = "saved_with_error"; r["error_code"] = "private" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeJSON(t, root, "plan.json", map[string]any{"selected": []any{selected("192.0.2.1", "a.txt")}})
			put(t, root, "a.txt", "abc")
			r := success("192.0.2.1", "a.txt", "abc")
			tc.change(r)
			summary(t, root, r)
			d := openBackup(t, root)
			if d.Records()[0].Reason != tc.reason || d.Counts().Available != 0 {
				t.Errorf("unexpected record %v", d.Records())
			}
		})
	}
}

func TestDirectoryBoundaryAndLegacy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const filename = "lab-192.0.2.1.txt"
	put(t, root, filename, "cmd")
	host := netip.MustParseAddr("192.0.2.1")
	d := openBackup(t, root)
	if info := d.Records()[0]; info.Status != backup.StatusAvailable || info.CapturedAt.IsZero() || info.Bytes != 3 || info.Digest != "" {
		t.Fatalf("legacy metadata %v", info)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := backup.Open(ctx, root); !errors.Is(err, context.Canceled) {
		t.Errorf("open after cancel: %v", err)
	}
	if _, _, _, err := d.Read(ctx, host, 100); !errors.Is(err, context.Canceled) {
		t.Errorf("read after cancel: %v", err)
	}
	r := success(host.String(), filename, "cmd")
	summary(t, root, r, r)
	if rec := openBackup(t, root).Records()[0]; rec.Status != backup.StatusConflict || rec.Reason != "duplicate_receipt" {
		t.Fatalf("duplicated receipt %v", rec)
	}
	put(t, root, "summary.json", "{}")
	if rec := openBackup(t, root).Records()[0]; rec.Reason != "invalid_summary" {
		t.Fatalf("out-of-contract summary %v", rec)
	}
	outside := t.TempDir()
	put(t, outside, "private", "outside")
	for _, name := range []string{filename, "summary.json"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "private"), filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if text, _, ok, err := d.Read(t.Context(), host, 100); ok || text != "" || !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("replaced file read %q, %v, %v", text, ok, err)
	}
	writeJSON(t, root, "plan.json", map[string]any{"selected": []any{selected(host.String(), filename)}})
	if rec := openBackup(t, root).Records()[0]; rec.Reason != "invalid_summary" {
		t.Errorf("symlink summary %v", rec)
	}
}

func FuzzOpenSummary(f *testing.F) {
	f.Add(`{"schema_version":2,"mode":"backup","devices":[]}`)
	f.Add(`{"devices":[{"host":"192.0.2.1","error_code":"diagnostic"}]}`)
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 64<<10 {
			t.Skip()
		}
		root := t.TempDir()
		writeJSON(t, root, "plan.json", map[string]any{"selected": []any{selected("192.0.2.1", "a.txt")}})
		put(t, root, "a.txt", "abc")
		put(t, root, "summary.json", raw)
		d := openBackup(t, root)
		records := d.Records()
		if len(records) != 1 || d.Counts().Selected != 1 || strings.Contains(records[0].Reason, "diagnostic") {
			t.Fatalf("invalid summary result: %v", records)
		}
		text, _, ok, err := d.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 4)
		if ok && (err != nil || text != "abc" || records[0].Digest != string(evidence.DigestString(text))) {
			t.Fatal("success without the recorded configuration")
		}
	})
}

func TestOperatorReportIsBackupEvidence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	name, body := "sw1-192.0.2.1-abcdef.txt", "hostname sw1"
	put(t, root, name, body)
	writeJSON(t, root, "report.json", map[string]any{"schema": "netops/v1", "generated": finished, "result": map[string]any{
		"operation": "backup.run",
		"targets":   []any{map[string]any{"device": map[string]string{"id": "switch", "name": "sw1", "mgmt": "192.0.2.1"}, "status": "succeeded"}},
		"artifacts": []any{map[string]any{"device": "switch", "path": name, "kind": "text", "durable": true, "bytes": len(body), "sha256": evidence.DigestString(body)}},
	}})
	idx := openBackup(t, root)
	text, at, ok, err := idx.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 1000)
	if !ok || err != nil || text != body || at.Format(time.RFC3339) != finished {
		t.Fatalf("backup not readable: counts=%+v at=%s err=%v", idx.Counts(), at, err)
	}
	target := device.Device{Name: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}
	if _, _, reused, err := idx.Reuse(t.Context(), target, at, time.Minute); err != nil || reused || idx.Records()[0].TimeBasis != "batch_generated" {
		t.Fatalf("batch generation time accepted as a device observation: %v, %v", reused, err)
	}
	put(t, root, name, "hostname sw2")
	if _, _, _, err := idx.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 1000); !errors.Is(err, backup.ErrIntegrity) {
		t.Fatalf("changed backup accepted: %v", err)
	}
}

func TestVerifiedObservationsUseSelectedBytes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rows := []map[string]string{selected("192.0.2.1", "a.txt"), selected("192.0.2.2", "b.txt"), selected("bad-address", "bad.txt")}
	writeJSON(t, root, "plan.json", map[string]any{"selected": rows})
	a := success("192.0.2.1", "a.txt", "abc")
	a["source"], a["format"] = "reused", "text"
	summary(t, root, a, success("192.0.2.2", "b.txt", "old"))
	put(t, root, "a.txt", "abc")
	put(t, root, "b.txt", "new")
	d := openBackup(t, root)
	host := netip.MustParseAddr("192.0.2.1")
	selectedHost := func(r backup.Record) bool { return r.Host == host }
	one, err := d.VerifiedObservations(t.Context(), selectedHost)
	if err != nil || one.Counts != (backup.Counts{Selected: 1, Available: 1}) || one.Records[0].Source != cache.SourceReused || one.Records[0].Format != "text" || one.Records[0].TimeBasis != "observation" {
		t.Fatalf("selected observation: %+v, %v", one, err)
	}
	check := d.Verification()
	if text, _, err := check.Read(t.Context(), host); err != nil || text != "abc" {
		t.Fatal(text, err)
	}
	put(t, root, "a.txt", "bad")
	captured, err := check.Observations(t.Context(), nil)
	if err != nil || captured.Counts != (backup.Counts{Selected: 3, Available: 1, Invalid: 2}) || captured.Records[1].Reason != "integrity_mismatch" || !captured.Records[1].CapturedAt.IsZero() || captured.Records[2].Reason != "invalid_host" {
		t.Fatalf("report evidence: %+v, %v", captured, err)
	}
	current, err := d.VerifiedObservations(t.Context(), nil)
	if err != nil || current.Counts.Invalid != 3 || !current.Oldest.IsZero() || !current.Newest.IsZero() {
		t.Fatalf("fresh verification: %+v, %v", current, err)
	}
}
