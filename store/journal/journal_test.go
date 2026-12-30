package journal_test

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/journal"
)

func TestJournal(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	j, err := journal.Open(t.TempDir(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	ctx := t.Context()
	p, _ := fake.NewPlan(change.Meta{ID: "chg-1", Created: now},
		device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}, fake.Config{},
		fake.AddLine{Line: "x"})
	e, _ := p.Envelope()
	if err := j.SavePlan(ctx, e, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := j.SavePlan(ctx, e, "alice"); err != nil {
		t.Error("idempotent save failed")
	}
	e2 := e
	e2.Digest = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := j.SavePlan(ctx, e2, "mallory"); err == nil {
		t.Error("plan replaced")
	}
	body, err := j.LoadPlan(ctx, "chg-1")
	codec, _ := change.NewCodec(fake.Fingerprint, change.DecodeAs[fake.Config, fake.AddLine]("fake.add"))
	if _, derr := codec.Decode(body); err != nil || derr != nil {
		t.Fatalf("load %v decode %v", err, derr)
	}
	a := governance.Approval{Plan: e.Digest, By: "bob", At: now}
	_ = j.Approve(ctx, "chg-1", a)
	_ = j.Approve(ctx, "chg-1", a)
	if list, _ := j.Approvals(ctx, "chg-1"); len(list) != 1 {
		t.Errorf("approvals %v", list)
	}
	w := j.Execution("chg-1", "sw1")
	_ = w.Write(ctx, apply.Record{Status: apply.StatusPlanned})
	_ = w.Write(ctx, apply.Record{Status: apply.StatusVerified})
	if r, _ := j.Record(ctx, "chg-1", "sw1"); r.Status != apply.StatusVerified {
		t.Errorf("record %+v", r)
	}
	if _, err := j.Record(ctx, "chg-2", "sw1"); !errors.Is(err, journal.ErrNotFound) {
		t.Errorf("missing record: %v", err)
	}
	events, _ := j.Audit(ctx)
	kinds := []string{}
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	if len(kinds) != 3 || kinds[0] != "plan" || kinds[1] != "approve" || kinds[2] != "execute" {
		t.Errorf("audit %v", kinds)
	}
}

func TestAttemptsRetainIndependentExecutions(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	first, err := journal.StartAttempt(ctx, root, "digest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := journal.StartAttempt(ctx, root, "digest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if first.ID == second.ID {
		t.Fatal("attempt collision")
	}
	for _, pair := range []struct {
		a      *journal.Attempt
		status apply.Status
	}{{first, apply.StatusUncertain}, {second, apply.StatusVerified}} {
		if err := pair.a.Execution("plan", "device").Write(ctx, apply.Record{Status: pair.status}); err != nil {
			t.Fatal(err)
		}
	}
	opened, err := journal.OpenAttempt(ctx, root, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	if count, err := opened.AttemptCount(ctx, "digest"); err != nil || count != 2 {
		t.Fatalf("attempt count: %d %v", count, err)
	}
	rec, err := opened.Record(ctx, "plan", "device")
	if err != nil || rec.Status != apply.StatusUncertain || opened.Plan != "digest" {
		t.Fatalf("first attempt: %+v, %v", rec, err)
	}
}

func TestChangeSetApprovals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	j, err := journal.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	var plans []*change.Plan[fake.Config]
	now := time.Now().UTC()
	for i, id := range []string{"first", "second"} {
		d := device.Device{ID: id, Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})}
		p, err := fake.NewPlan(change.Meta{ID: id, Created: now, Author: "alice"}, d, fake.Config{}, fake.AddLine{Line: "ready"})
		if err != nil {
			t.Fatal(err)
		}
		env, err := p.Envelope()
		if err != nil {
			t.Fatal(err)
		}
		bad := env
		bad.Change = []byte("{}")
		if err := j.SavePlan(ctx, bad, "alice"); !errors.Is(err, change.ErrInvalid) {
			t.Fatal("accepted edited envelope")
		}
		if err := j.SavePlan(ctx, env, "alice"); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, p)
	}
	identity, err := ops.ChangeSet(plans)
	if err != nil {
		t.Fatal(err)
	}
	a := governance.Approval{Plan: identity, By: "bob", At: now}
	for _, ids := range [][]string{nil, {"first"}, {"first", "missing"}, {"first", "first", "second"}} {
		if err := j.ApproveSet(ctx, ids, a); err == nil {
			t.Fatal("approved mismatched membership")
		}
	}
	for range 2 {
		if err := j.ApproveSet(ctx, []string{"second", "first"}, a); err != nil {
			t.Fatal(err)
		}
	}
	approvals, err := j.SetApprovals(ctx, identity)
	if err != nil || len(approvals) != 1 || approvals[0] != a {
		t.Fatal("approval changed", err)
	}
	class := governance.ClassNormal
	gate := governance.Gate(governance.Policy{Approvals: map[governance.Class]int{class: 1}}, governance.Request{
		Author: "alice", Class: class, Devices: len(plans), Plan: identity, Now: now, Approvals: approvals,
	})
	if !gate.Allowed {
		t.Fatalf("deployment refused: %v", gate.Refusals)
	}
}

func TestReviewSaveSet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	j, err := journal.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	ids := []string{"p1", "p2"}
	now := time.Now().UTC()
	r := ops.DeployRequest[fake.Config]{Save: true, SaveProcedures: map[string]evidence.Digest{}}
	for i, id := range ids {
		target := "dev-" + id
		d := device.Device{ID: target, Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})}
		p, err := fake.NewPlan(change.Meta{ID: id, Created: now, Author: "alice"}, d, fake.Config{}, fake.AddLine{Line: "ready"})
		if err != nil {
			t.Fatal(err)
		}
		env, err := p.Envelope()
		if err != nil {
			t.Fatal(err)
		}
		if err = j.SavePlan(ctx, env, "alice"); err != nil {
			t.Fatal(err)
		}
		r.Plans = append(r.Plans, p)
		r.SaveProcedures[target] = evidence.DigestString("save " + target)
	}
	digest, err := r.ChangeSet()
	if err != nil {
		t.Fatal(err)
	}
	a := governance.Approval{Plan: digest, By: "bob", At: now}
	if j.ApproveSet(ctx, ids, a) == nil {
		t.Fatal("approved save without procedures")
	}
	if j.ApproveSaveSet(ctx, ids, nil, a) == nil {
		t.Fatal("approved missing procedures")
	}
	swapped := map[string]evidence.Digest{"dev-p1": r.SaveProcedures["dev-p2"], "dev-p2": r.SaveProcedures["dev-p1"]}
	if j.ApproveSaveSet(ctx, ids, swapped, a) == nil {
		t.Fatal("approved swapped procedures")
	}
	for range 2 {
		if err = j.ApproveSaveSet(ctx, []string{"p2", "p1"}, r.SaveProcedures, a); err != nil {
			t.Fatal(err)
		}
	}
	approved, err := j.SetApprovals(ctx, digest)
	if err != nil || len(approved) != 1 || approved[0] != a {
		t.Fatal("lost exact save approval", err)
	}
}
