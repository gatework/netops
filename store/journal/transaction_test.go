package journal_test

import (
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/store/journal"
)

func TestAuditFailureRollsBackChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// An unencodable timestamp fails the event inside each transaction.
	badClock := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := badClock
	j, err := journal.Open(t.TempDir(), func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	p, err := fake.NewPlan(change.Meta{ID: "plan", Created: now},
		device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}, fake.Config{},
		fake.AddLine{Line: "x"})
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Envelope()
	if err != nil {
		t.Fatal(err)
	}
	if err := j.SavePlan(ctx, env, "alice"); err == nil {
		t.Fatal("accepted a plan without an audit event")
	}
	if _, err := j.LoadPlan(ctx, "plan"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("plan persisted despite rollback: %v", err)
	}
	clock = now
	if err := j.SavePlan(ctx, env, "alice"); err != nil {
		t.Fatal(err)
	}
	approval := governance.Approval{Plan: env.Digest, By: "bob", At: now}
	if err := j.Approve(ctx, "missing", approval); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("approval for missing plan: %v", err)
	}
	other := approval
	other.Plan = evidence.DigestString("different")
	if err := j.Approve(ctx, "plan", other); err == nil {
		t.Fatal("approved another plan digest")
	}
	other = approval
	other.By = " bob"
	if err := j.Approve(ctx, "plan", other); err == nil {
		t.Fatal("approved ambiguous actor")
	}
	clock = badClock
	if err := j.Approve(ctx, "plan", approval); err == nil {
		t.Fatal("accepted an approval without an audit event")
	}
	if _, err := j.Approvals(ctx, "plan"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("approval persisted despite rollback: %v", err)
	}
	w := j.Execution("plan", "sw1")
	final := apply.Record{Status: apply.StatusVerified}
	if err := w.Write(ctx, final); err == nil {
		t.Fatal("accepted a final record without an audit event")
	}
	if _, err := j.Record(ctx, "plan", "sw1"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("execution persisted despite rollback: %v", err)
	}
	clock = now
	for range 2 {
		if err := j.Approve(ctx, "plan", approval); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(ctx, final); err != nil {
			t.Fatal(err)
		}
	}
	if events, err := j.Audit(ctx); err != nil || len(events) != 3 {
		t.Fatalf("events %v, err %v", events, err)
	}
}

func TestConcurrentRetryPreservesLatestRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	j, err := journal.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	info, err := os.Stat(filepath.Join(dir, "journal.sqlite"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode: %v, %v", info, err)
	}
	intent := apply.Record{Status: apply.StatusPlanned}
	if err := j.Execution("plan", "device").Write(ctx, intent); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			other, err := journal.Open(dir, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer other.Close()
			writer := other.Execution("plan", "device")
			for _, rec := range []apply.Record{{Status: apply.StatusVerified}, intent} {
				if err := writer.Write(ctx, rec); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if r, err := j.Record(ctx, "plan", "device"); err != nil || r.Status != apply.StatusVerified {
		t.Fatalf("regressed state %v, %v", r.Status, err)
	}
	if events, err := j.Audit(ctx); err != nil || len(events) != 1 {
		t.Fatalf("events %v, %v", events, err)
	}
}

func TestOpenExistingNeverCreatesOrWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	if _, err := journal.OpenExisting(ctx, dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing journal: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("files created during lookup: %v, %v", entries, err)
	}
	a, err := journal.StartAttempt(ctx, dir, "digest")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := journal.OpenAttempt(ctx, dir, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.Execution("plan", "device").Write(ctx, apply.Record{Status: apply.StatusPlanned}); err == nil {
		t.Fatal("read-only attempt allowed a write")
	}
}

func TestJournalRejectsOtherFormatsAndUnsafeFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legacy", "other schema", "public file", "symlink"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "journal.sqlite")
			var err error
			switch name {
			case "legacy":
				err = os.WriteFile(filepath.Join(dir, "audit.jsonl"), []byte("{}"), 0600)
			case "other schema":
				var j *journal.Journal
				j, err = journal.Open(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err = j.Close(); err != nil {
					t.Fatal(err)
				}
				var db *sql.DB
				db, err = sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ExecContext(t.Context(), "PRAGMA user_version=999")
				err = errors.Join(err, db.Close())
			case "public file":
				if err = os.WriteFile(path, nil, 0600); err == nil {
					err = os.Chmod(path, 0644)
				}
			case "symlink":
				err = os.Symlink(filepath.Join(dir, "target"), path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if j, err := journal.Open(dir, nil); err == nil {
				_ = j.Close()
				t.Fatal("opened an incompatible journal")
			}
			if name == "legacy" {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("old journal modified: %v", err)
				}
			}
		})
	}
}

func TestDistinctDeviceAttemptsHaveIndependentAuditEntries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	j, err := journal.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	w := j.Execution("plan", "device")
	for _, id := range []string{"first", "second", "first"} {
		r := apply.Record{Identity: apply.Identity{Attempt: id}, Status: apply.StatusVerified}
		if err := w.Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if events, err := j.Audit(ctx); err != nil || len(events) != 2 || events[0].Attempt != "first" || events[1].Attempt != "second" {
		t.Fatalf("events %v, %v", events, err)
	}
	if r, err := j.Record(ctx, "plan", "device"); err != nil || r.Identity.Attempt != "second" {
		t.Fatalf("latest attempt %s, %v", r.Identity.Attempt, err)
	}
}

func TestBundleAttemptRetainsPendingPerDevice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	plan := "reviewed-bundle"
	first, err := journal.StartAttempt(ctx, root, plan)
	if err != nil {
		t.Fatal(err)
	}
	const id = "shared-plan"
	pending := 0
	for _, key := range []string{"sw2", "sw1"} {
		r := apply.Record{Identity: apply.Identity{PlanID: id, Device: device.Device{ID: key}}, Status: apply.StatusVerified}
		if key == "sw1" {
			r.Status = apply.StatusExecuting
			r.Pending = &pending
		}
		if err := first.Execution(id, key).Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := journal.StartAttempt(ctx, root, plan)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if _, err := next.Record(ctx, id, "sw1"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("new invocation inherited old pending write: %v", err)
	}
	if err := next.Execution(id, "sw1").Write(ctx, apply.Record{Status: apply.StatusSatisfied}); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.OpenAttempt(ctx, root, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Records(ctx, id)
	if err != nil || len(got) != 2 || got[0].Identity.Device.ID != "sw1" || got[0].Status != apply.StatusExecuting || !got[0].Sent() ||
		got[1].Identity.Device.ID != "sw2" || got[1].Status != apply.StatusVerified {
		t.Fatalf("unexpected attempt records %+v, %v", got, err)
	}
	if events, err := reopened.Audit(ctx); err != nil || len(events) != 1 || events[0].Device != "sw2" {
		t.Fatalf("incomplete command appeared as final: %+v, %v", events, err)
	}
}
