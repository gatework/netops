package journal_test

import (
	"database/sql"
	"errors"
	"net/netip"
	"path/filepath"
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

func reviewedJournal(t *testing.T) (*journal.Journal, *sql.DB, governance.Approval) {
	t.Helper()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	j, err := journal.Open(root, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	})
	p, err := fake.NewPlan(change.Meta{ID: "p1", Created: now, Author: "alice"}, device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}, fake.Config{}, fake.AddLine{Line: "cmd"})
	if err != nil {
		t.Fatal(err)
	}
	e, err := p.Envelope()
	if err != nil {
		t.Fatal(err)
	}
	if err := j.SavePlan(t.Context(), e, "alice"); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return j, db, governance.Approval{By: "bob", At: now, Plan: e.Digest}
}

func TestDamagedPlanBlocksApproval(t *testing.T) {
	t.Parallel()
	j, db, a := reviewedJournal(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, "UPDATE plans SET body='{}'"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.LoadPlan(ctx, "p1"); err == nil {
		t.Error("returned corrupt envelope")
	}
	if err := j.Approve(ctx, "p1", a); err == nil {
		t.Error("approved corrupt plan")
	}
	a.Plan, _ = change.SetDigest([]evidence.Digest{a.Plan})
	if err := j.ApproveSet(ctx, []string{"p1"}, a); err == nil {
		t.Error("approved corrupt member")
	}
}

func TestJournalApprovalChronology(t *testing.T) {
	t.Parallel()
	j, _, a := reviewedJournal(t)
	ctx := t.Context()
	a.At = a.At.Add(-time.Nanosecond)
	if err := j.Approve(ctx, "p1", a); err == nil {
		t.Error("approval predates plan")
	}
	a.Plan, _ = change.SetDigest([]evidence.Digest{a.Plan})
	if err := j.ApproveSet(ctx, []string{"p1"}, a); err == nil {
		t.Error("approval predates member")
	}
	if ev, err := j.Audit(ctx); err != nil || len(ev) != 1 {
		t.Fatalf("audit has %d events, %v", len(ev), err)
	}
}

func TestDamagedApprovalsRejected(t *testing.T) {
	t.Parallel()
	j, db, a := reviewedJournal(t)
	ctx := t.Context()
	if err := j.Approve(ctx, "p1", a); err != nil {
		t.Fatal(err)
	}
	a.Plan, _ = change.SetDigest([]evidence.Digest{a.Plan})
	if err := j.ApproveSet(ctx, []string{"p1"}, a); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE approvals SET body=replace(CAST(body AS TEXT),'2026-12-01','2026-12-02');
 UPDATE set_approvals SET members='["unknown"]'`); err != nil {
		t.Fatal(err)
	}
	if err := j.ApproveSet(ctx, []string{"p1"}, a); err == nil {
		t.Error("retry accepted damaged approval")
	}
	if list, err := j.Approvals(ctx, "p1"); err == nil || len(list) != 0 {
		t.Error("returned modified decision")
	}
	if list, err := j.SetApprovals(ctx, a.Plan); err == nil || len(list) != 0 {
		t.Error("returned approval with incorrect membership")
	}
}

func TestJournalRejectsStaleAndDamagedExecution(t *testing.T) {
	t.Parallel()
	j, db, a := reviewedJournal(t)
	ctx := t.Context()
	w := j.Execution("p1", "sw1")
	r := apply.Record{Identity: apply.Identity{Attempt: "run", PlanDigest: a.Plan}, Status: apply.StatusVerified, Acked: 1}
	if err := w.Write(ctx, r); err != nil {
		t.Fatal(err)
	}
	// The owner can downgrade an apparently successful execution after lease loss.
	r.Status = apply.StatusUncertain
	if err := w.Write(ctx, r); err != nil {
		t.Fatal(err)
	}
	stale := r
	stale.Status = apply.StatusExecuting
	if err := w.Write(ctx, stale); err == nil {
		t.Error("accepted stale intent after finalization")
	}
	if got, err := j.Record(ctx, "p1", "sw1"); err != nil || got.Status != apply.StatusUncertain {
		t.Errorf("latest %s, %v", got.Status, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE executions SET body='{"status":"verified"}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Record(ctx, "p1", "sw1"); err == nil {
		t.Error("accepted altered status")
	}
	if list, err := j.Records(ctx, "p1"); err == nil || len(list) > 0 {
		t.Error("listed altered status")
	}
}

func TestExecutionRequiresBothSidesOfCommit(t *testing.T) {
	t.Parallel()
	for _, broken := range []string{"receipt", "event"} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			j, db, _ := reviewedJournal(t)
			ctx := t.Context()
			w := j.Execution("p1", "sw1")
			r := apply.Record{Status: apply.StatusPlanned}
			if err := w.Write(ctx, r); err != nil {
				t.Fatal(err)
			}
			stmt := "DELETE FROM executions"
			if broken == "event" {
				stmt = "DELETE FROM events WHERE kind='execute'"
			}
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
			if ids, err := j.ExecutionPlans(ctx); err != nil || len(ids) != 1 || ids[0] != "p1" {
				t.Error("execution lost from plan index", err)
			}
			if _, err := j.Record(ctx, "p1", "sw1"); err == nil || errors.Is(err, journal.ErrNotFound) {
				t.Errorf("partial execution treated as valid or absent: %v", err)
			}
			if records, err := j.Records(ctx, "p1"); err == nil || len(records) != 0 {
				t.Errorf("partial execution returned %d records", len(records))
			}
			r.Status = apply.StatusVerified
			if err := w.Write(ctx, r); err == nil {
				t.Fatal("overwrote damaged record")
			}
		})
	}
}

func TestOldAttemptCannotOverwriteNewReceipt(t *testing.T) {
	t.Parallel()
	j, _, _ := reviewedJournal(t)
	ctx := t.Context()
	w := j.Execution("p1", "sw1")
	r := apply.Record{Identity: apply.Identity{Attempt: "first"}, Status: apply.StatusVerified}
	for _, id := range []string{"first", "second"} {
		r.Identity.Attempt = id
		if err := w.Write(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	r.Identity.Attempt = "first"
	r.Status = apply.StatusUncertain
	if err := w.Write(ctx, r); err == nil {
		t.Error("accepted a late correction for an older attempt")
	}
	if got, err := j.Record(ctx, "p1", "sw1"); err != nil || got.Identity.Attempt != "second" {
		t.Fatal("lost newer execution", err)
	}
}

func TestJournalAllowsFailureCorrections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		prior, correction apply.Record
	}{
		{"unissued checkpoint", apply.Record{Status: apply.StatusExecuting, Steps: []apply.Step{{Stage: apply.StageCheckpoint}}}, apply.Record{Status: apply.StatusFailed, Stage: apply.StageCheckpoint}},
		{"cancelled save", apply.Record{Status: apply.StatusExecuting, Acked: 1, Steps: []apply.Step{{Stage: apply.StageSave}}}, apply.Record{Status: apply.StatusUncertain, Stage: apply.StageSave, Acked: 1}},
		{"second journal failure", apply.Record{Status: apply.StatusSatisfied}, apply.Record{Status: apply.StatusFailed, Stage: apply.StageJournal}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j, _, _ := reviewedJournal(t)
			w := j.Execution("p1", "sw1")
			for _, r := range []apply.Record{tc.prior, tc.correction} {
				if err := w.Write(t.Context(), r); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := j.Record(t.Context(), "p1", "sw1"); err != nil || got.Status != tc.correction.Status {
				t.Errorf("correction lost: %s %v", got.Status, err)
			}
		})
	}
}
