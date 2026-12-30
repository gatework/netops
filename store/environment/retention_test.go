package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	env "github.com/gatework/netops/v2/store/environment"
)

func historyFixture(d device.Device, at time.Time, id, raw string, dim evidence.Dimension) env.Collection {
	o := capture.Output{Command: "show " + string(dim), Raw: raw, RecordedAt: at}
	r := cache.Receipt{Device: d, Source: cache.SourceCollected, Stored: true, Dimensions: []cache.DimensionReceipt{{
		Dimension: dim, Status: evidence.StatusComplete, ObservedAt: at, Source: cache.SourceCollected,
		Commands: []cache.CommandReceipt{{Command: o.Command, Source: cache.SourceCollected, Digest: o.Digest(), ObservedAt: at}},
	}}}
	m := env.Member{Device: d, Capture: capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}}, Receipt: r}
	return env.Collection{ID: id, Module: "unit", Started: at, Finished: at, Devices: []env.Member{m}}
}

func TestHistoryRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "lab.sqlite")
	backup := filepath.Join(root, "backup.sqlite")
	policy := env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if _, err := env.PreviewHistory(ctx, path, "lab", policy, now); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := historyFixture(d, now.AddDate(0, 0, -90), "old", "unique", "cpu")
	for _, c := range []env.Collection{
		old, historyFixture(d, now.AddDate(0, 0, -80), "old-memory", "keep", "memory"),
		historyFixture(d, now.AddDate(0, 0, -12), "am", "shared", "cpu"),
		historyFixture(d, now.AddDate(0, 0, -12).Add(time.Hour), "pm", "shared", "cpu"),
		historyFixture(d, now.AddDate(0, 0, -6), "recent", "current", "cpu"),
		historyFixture(d, now.AddDate(0, 0, -1), "latest", "current", "cpu"),
		{ID: "failed", Module: "unit", Started: now, Finished: now, Devices: []env.Member{{Device: d, Receipt: cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}}}},
	} {
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	pre, err := env.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil || pre.Candidates != 2 || pre.Reclaimable != 6 {
		t.Fatal(pre, err)
	}
	if rows, err := env.CurrentMembersFor(ctx, path, "unit", []device.Device{}, nil); err != nil || len(rows) != 0 {
		t.Error("empty selection widened to fleet", len(rows), err)
	}
	other := policy
	other.DailyDays++
	if alt, err := env.PreviewHistory(ctx, path, "lab", other, now); err != nil || alt.Candidates != pre.Candidates || alt.Digest == pre.Digest {
		t.Error("approval not bound to retention policy", err)
	}
	if err := env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	holds := []env.Hold{{CollectionID: "old", Kind: "plan", Owner: "p"}}
	if err := db.SetHolds(ctx, holds, true); err != nil {
		t.Fatal(err)
	}
	check := func(filter env.Hold, offset int, want env.Hold, more bool) {
		t.Helper()
		items, next, err := env.ListHolds(ctx, path, "lab", filter, 1, offset)
		if err != nil || next != more || len(items) != 1 || items[0] != want {
			t.Fatal(items, next, err)
		}
	}
	otherHold := env.Hold{CollectionID: "old", Kind: "report", Owner: "r"}
	if err := db.SetHolds(ctx, []env.Hold{otherHold}, true); err != nil {
		t.Fatal(err)
	}
	preview, err := env.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"", "plan", "report"} {
		if runs, logical := preview.Capacity.HeldUsage(kind); runs != 1 || logical != 6 {
			t.Fatalf("usage %q: %d, %d", kind, runs, logical)
		}
	}
	check(env.Hold{}, 0, holds[0], true)
	check(env.Hold{}, 1, otherHold, false)
	check(env.Hold{Owner: "r"}, 0, otherHold, false)
	if err := db.SetHolds(ctx, []env.Hold{otherHold}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PruneHistory(ctx, path, "lab", backup, policy, now, pre.Digest); !errors.Is(err, env.ErrGenerationChanged) {
		t.Fatal(err)
	}
	if err := db.SetHolds(ctx, holds, false); err != nil {
		t.Fatal(err)
	}
	post, err := env.PruneHistory(ctx, path, "lab", backup, policy, now, pre.Digest)
	if err != nil || post.Removed != 2 {
		t.Fatal(post, err)
	}
	report := post.CapacityReport
	if report == nil || report.SourceBefore == nil || report.Backup == nil || report.SourceAfter == nil || report.AfterIssue != "" {
		t.Fatalf("incomplete capacity report %+v", report)
	}
	before, saved, after := report.SourceBefore, report.Backup, report.SourceAfter
	for _, sample := range []*env.Capacity{before, saved, after} {
		stamp, err := time.Parse(time.RFC3339Nano, sample.MeasuredAt)
		if err != nil || stamp.Location() != time.UTC || !sample.Generation.Valid() {
			t.Fatalf("invalid sample %+v", sample)
		}
	}
	if before.WALBytes == 0 || saved.WALBytes != 0 || !reflect.DeepEqual(saved, post.Capacity) || before.BodyBytes != saved.BodyBytes {
		t.Fatalf("source and backup attribution before=%+v saved=%+v legacy=%+v", before, saved, post.Capacity)
	}
	if before.Generation == after.Generation || before.BodyBytes-after.BodyBytes != pre.Reclaimable || after.LastRemoved != post.Removed {
		t.Fatalf("unchanged rotation before=%+v after=%+v", before, after)
	}
	checkAfter, err := env.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil {
		t.Fatal(err)
	}
	checkAfter.Capacity.MeasuredAt = after.MeasuredAt
	if !reflect.DeepEqual(after, checkAfter.Capacity) {
		t.Fatalf("post-commit capacity differs from status %+v %+v", after, checkAfter.Capacity)
	}
	if err := db.Save(ctx, old); err == nil {
		t.Fatal("reused retired ID")
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	if err := env.Read(ctx, path, func(db *sql.DB) error {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM bodies").Scan(&n); err != nil {
			return err
		}
		if n != 3 {
			t.Fatalf("body count %d", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := env.CurrentDimensions(ctx, path, "lab", "unit", []device.Device{d}, nil)
	if err != nil || len(rows) != 2 || rows[0].CollectionID != "latest" || rows[1].CollectionID != "old-memory" || rows[0].AttemptID != "failed" || rows[0].MemberFailure != failure.CodeIncomplete || !rows[0].Fallback {
		t.Fatal(rows, err)
	}
	if rows, err := env.CurrentDimensions(ctx, path, "lab", "unit", []device.Device{}, nil); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.SetHolds(cancelCtx, holds, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestViewScopedSpool(t *testing.T) {
	t.Parallel()
	var spool env.CaptureSpool
	defer spool.Close()
	var receipts []cache.Receipt
	for _, view := range []string{"first", "second"} {
		d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1"), Labels: map[string]string{"view": view}}
		m := historyFixture(d, time.Now(), "v", view, "cpu").Devices[0]
		m.Capture.DeviceKey = m.Receipt.DeviceKey()
		if err := spool.Put(t.Context(), m.Capture); err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, m.Receipt)
	}
	for m, err := range spool.Members(t.Context(), receipts, nil) {
		if err != nil || m.Capture.Outputs[0].Raw != m.Device.Labels["view"] {
			t.Fatal(m, err)
		}
	}
}

func TestHistoryFleet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC().Truncate(time.Second)
	var keys []string
	for _, age := range []int{31, 0} {
		at := now.AddDate(0, 0, -age)
		c := env.Collection{ID: fmt.Sprintf("fleet-%d", age), Module: "unit", Started: at, Finished: at}
		for i := range 1000 {
			d := device.Device{ID: fmt.Sprintf("switch-%d", i), Mgmt: netip.AddrFrom4([4]byte{10, 1, byte(i / 250), byte(i%250 + 1)})}
			c.Devices = append(c.Devices, historyFixture(d, at, c.ID, "shared", "cpu").Devices[0])
			if age == 0 && (i == 0 || i == 999) {
				keys = append(keys, cache.DeviceKey(d, ""))
			}
		}
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		keys []string
		want int
	}{{nil, 1000}, {keys, 2}, {[]string{}, 0}} {
		rows, err := env.CurrentDimensionKeys(ctx, path, "lab", "unit", test.keys, []evidence.Dimension{"cpu"})
		if err != nil || len(rows) != test.want {
			t.Fatal(len(rows), err)
		}
		for _, row := range rows {
			if row.CollectionID != "fleet-0" || row.Fallback {
				t.Fatal(row)
			}
		}
	}
	if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	s, err := env.PreviewHistory(ctx, path, "lab", env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}, now)
	if err != nil || s.Candidates != 1 || s.Reclaimable != 0 {
		t.Fatal(s, err)
	}
}

func TestJobHoldsAndLateEvaluation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "lab.sqlite")
	backup := filepath.Join(root, "backup.sqlite")
	p := env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
	now := time.Now().UTC()
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.2")}
	job, release := env.WithJobHolds(ctx, "task-1")
	old := historyFixture(d, now.AddDate(0, 0, -40), "held", "old", "cpu")
	if err := env.Publish(job, root, "lab", old); err != nil {
		t.Fatal(err)
	}
	if err := env.Publish(ctx, root, "lab", historyFixture(d, now, "latest", "new", "cpu")); err != nil {
		t.Fatal(err)
	}
	plan := func() env.HistorySummary {
		s, err := env.PreviewHistory(ctx, path, "lab", p, now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := plan(); s.Held != 1 || s.Candidates != 0 {
		t.Fatal(s)
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	pre := plan()
	if pre.Candidates != 1 || pre.Held != 0 {
		t.Fatal(pre)
	}
	if err := env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	if err := env.PublishAssessment(ctx, root, "lab", old.ID, []env.Finding{{DeviceKey: cache.DeviceKey(d, ""), Rule: "late", Status: "fail"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PruneHistory(ctx, path, "lab", backup, p, now, pre.Digest); !errors.Is(err, env.ErrGenerationChanged) {
		t.Fatal(err)
	}
	if s := plan(); s.Digest == pre.Digest || s.Collections != 2 {
		t.Fatal(s)
	}
}

func TestFirstFailureHasNoInventedDimension(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	now := time.Now().UTC()
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	c := env.Collection{ID: "first", Module: "unit", Started: now, Finished: now, Devices: []env.Member{{Device: d, Receipt: cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}}}}
	if err := env.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	rows, err := env.CurrentDimensions(ctx, filepath.Join(root, "lab.sqlite"), "lab", "unit", nil, nil)
	if err != nil || len(rows) != 1 || rows[0].Dimension != "" || rows[0].AttemptID != "first" || rows[0].MemberFailure != failure.CodeIncomplete || rows[0].CollectionID != "" || rows[0].Status != evidence.StatusFailed {
		t.Fatal(rows, err)
	}
}

func TestHistoryGuards(t *testing.T) {
	for name, mutation := range map[string]string{
		"public failure":     "UPDATE members SET failure='incomplete'",
		"public source":      "UPDATE members SET source='fallback'",
		"projection":         "UPDATE private_handoffs SET payload='{}'",
		"external reference": "CREATE TABLE report_links(id TEXT REFERENCES collections(collection_id) ON DELETE CASCADE)",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "data.sqlite")
			db, err := env.OpenWriter(ctx, path, "lab")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
			c := historyFixture(d, time.Now().UTC(), "sample", "raw", "cpu")
			c.Devices[0].Projection = []byte(`{"version":1}`)
			if err := db.Save(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := env.VerifyHistory(ctx, path, "lab"); err != nil {
				t.Fatal(err)
			}
			if err := db.Write(ctx, func(tx *sql.Tx) error { _, e := tx.ExecContext(ctx, mutation); return e }); err != nil {
				t.Fatal(err)
			}
			if err := env.VerifyHistory(ctx, path, "lab"); err == nil {
				t.Error("unsafe history accepted")
			}
		})
	}
}

func TestHistoryCancelledMeasurementAfterCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "lab.sqlite")
	backup := filepath.Join(root, "backup.sqlite")
	policy := env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
	now := time.Now().UTC()
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []env.Collection{
		historyFixture(d, now.AddDate(0, 0, -90), "old", "retire", "cpu"),
		historyFixture(d, now, "latest", "current", "cpu"),
	} {
		if err := db.Save(ctx, c); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	pre, err := env.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil || pre.Candidates != 1 {
		t.Fatal(pre, err)
	}
	if err := env.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	txCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	writes := 0
	watched := env.ObserveWrites(txCtx, func(time.Duration) {
		writes++
		cancel()
	})
	got, err := env.PruneHistory(watched, path, "lab", backup, policy, now, pre.Digest)
	if err != nil || writes != 1 || got.Removed != 1 {
		t.Fatalf("committed prune writes=%d removed=%d err=%v", writes, got.Removed, err)
	}
	if report := got.CapacityReport; report == nil || report.SourceAfter != nil || report.AfterIssue != failure.CodeCancelled || report.AfterAttemptedAt == "" {
		t.Fatalf("missing read failure %+v", report)
	}
	for file, want := range map[string]int{path: 1, backup: 2} {
		if err := env.VerifyHistory(ctx, file, "lab"); err != nil {
			t.Fatal(err)
		}
		status, err := env.PreviewHistory(ctx, file, "lab", policy, now)
		if err != nil || status.Collections != want || status.Candidates != want-1 {
			t.Fatal(status, err)
		}
	}
}
