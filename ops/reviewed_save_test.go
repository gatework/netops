package ops_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
)

func TestDeployRejectsUnreviewedSaveBeforeDial(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	r := testControls(ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
		Dialer: dial, Read: fake.Read, Journal: new(journals).For, Save: true,
	})
	_, err := ops.Deploy(t.Context(), r)
	if !errors.Is(err, apply.ErrProtocol) || dial.Opens() != 0 {
		t.Fatalf("unbound save: err=%v sessions=%d writes=%d saved=%v", err, dial.Opens(), len(devs["sw1"].Writes()), len(devs["sw1"].Saved()) > 0)
	}
}

func TestDeploymentSaveApprovalBindsTargetAndProcedure(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	r := testControls(ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: plans(t, 2, "ntp 1", devs),
		Dialer: dial, Read: fake.Read, Journal: new(journals).For, Now: func() time.Time { return t0 },
	})
	base, err := r.ChangeSet()
	if err != nil {
		t.Fatal(err)
	}
	r.Save = true
	other := evidence.DigestString("different procedure")
	for _, bad := range []map[string]evidence.Digest{
		{"sw1": fake.SaveDigest()},
		{"sw1": fake.SaveDigest(), "sw2": "invalid"},
		{"sw1": fake.SaveDigest(), "sw3": other},
		{"sw1": fake.SaveDigest(), "sw2": other, "sw3": other},
	} {
		r.SaveProcedures = bad
		if _, err := ops.Deploy(t.Context(), r); !errors.Is(err, apply.ErrProtocol) || dial.Opens() != 0 {
			t.Fatalf("invalid binding accepted: %v", err)
		}
	}
	r.SaveProcedures = map[string]evidence.Digest{"sw1": fake.SaveDigest(), "sw2": other}
	first, err := r.ChangeSet()
	if err != nil || first == base {
		t.Fatal("save was not bound", err)
	}
	slices.Reverse(r.Plans)
	if reversed, err := r.ChangeSet(); err != nil || reversed != first {
		t.Fatal("changing order changed binding", err)
	}
	r.SaveProcedures["sw1"], r.SaveProcedures["sw2"] = other, fake.SaveDigest()
	if swapped, err := r.ChangeSet(); err != nil || swapped == first {
		t.Fatal("interchanging save procedures retained approval", err)
	}
	r.Governance.Policy.Approvals = map[governance.Class]int{governance.ClassNormal: 1}
	for _, stale := range []evidence.Digest{base, first} {
		r.Governance.Request.Approvals = []governance.Approval{{By: "bob", At: t0, Plan: stale}}
		if _, err := ops.Deploy(t.Context(), r); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 {
			t.Fatalf("stale approval accepted: %v", err)
		}
	}
	r.Save = false
	if _, err := r.ChangeSet(); !errors.Is(err, apply.ErrProtocol) {
		t.Fatal("ignored save review", err)
	}
}

func TestDeploymentSaveReviewedBeforeCheckpointAndAtDispatch(t *testing.T) {
	t.Parallel()
	for _, drift := range []bool{true, false} {
		dial, devs := lab(1, "hostname sw")
		d := devs["sw1"]
		d.Checkpoints = true
		approved := fake.SaveDigest()
		if drift {
			approved = evidence.DigestString("old procedure")
		}
		reviews := map[string]evidence.Digest{"sw1": approved}
		j := new(journals)
		r := testControls(ops.DeployRequest[fake.Config]{
			Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs), Dialer: dial, Read: fake.Read,
			Save: true, SaveProcedures: reviews, Checkpoint: true, Journal: j.For,
			Authorize: func(device.Device) error { reviews["sw1"] = evidence.DigestString("caller changed review"); return nil },
		})
		rep, err := ops.Deploy(t.Context(), r)
		if err != nil || len(rep.Waves) != 1 {
			t.Fatal(err)
		}
		o := rep.Waves[0].Outcomes[0]
		rec := j.last("chg/sw1")
		if drift {
			if o.Succeeded() || o.Saved || rec.Sent() || len(rec.Steps) > 0 || rec.Failure != failure.CodeDrifted || rec.Stage != apply.StagePrecheck || len(d.Writes()) != 0 || len(d.Saved()) != 0 {
				t.Fatalf("write on drift: %+v", rec)
			}
		} else if !o.Succeeded() || !o.Saved || len(rec.Steps) != 2 || rec.Steps[1].Stage != apply.StageSave || !rec.Steps[1].Acked || len(d.Writes()) != 1 || len(d.Saved()) == 0 {
			t.Fatalf("expected one save after checkpoint: %+v", rec)
		}
	}
}

type reviewedSave struct {
	calls   int
	receipt ops.SaveReceipt
	err     error
}

func (r reviewedSave) CheckSave(ctx context.Context, _ evidence.Digest) error { return ctx.Err() }
func (r reviewedSave) SaveReviewed(ctx context.Context, _ evidence.Digest, beforeSend func(context.Context) error) (ops.SaveReceipt, error) {
	for range r.calls {
		_ = beforeSend(ctx)
	}
	return r.receipt, r.err
}

func TestConfirmSavePreservesEvidence(t *testing.T) {
	t.Parallel()
	ack := ops.SaveReceipt{Attempted: true, Sent: true, Confirmed: true}
	lost := errors.New("lost acknowledgement")
	for _, tc := range []reviewedSave{
		{0, ack, nil},
		{2, ack, nil},
		{1, ops.SaveReceipt{Sent: true, Confirmed: true}, nil},
		{1, ops.SaveReceipt{Attempted: true, Confirmed: true}, nil},
		{1, ops.SaveReceipt{Attempted: true, Sent: true}, nil},
		{1, ops.SaveReceipt{Attempted: true, Sent: true, Confirmed: true, Uncertain: true}, nil},
		{1, ops.SaveReceipt{Attempted: true, Sent: true, Uncertain: true}, lost},
	} {
		want := tc.err
		if want == nil {
			want = change.ErrUnverified
		}
		receipt, err := ops.ConfirmSave(t.Context(), tc, fake.SaveDigest())
		if !errors.Is(err, want) || receipt != tc.receipt {
			t.Fatalf("save receipt lost or accepted: %+v, %v", receipt, err)
		}
	}
	receipt, err := ops.ConfirmSave(t.Context(), reviewedSave{1, ack, nil}, fake.SaveDigest())
	if err != nil || receipt != ack || receipt.StartupVerified {
		t.Fatalf("unexpected startup proof: %+v, %v", receipt, err)
	}
}

func TestDeploymentSaveNeverFallsBackToBareSave(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	d := devs["sw1"]
	d.Checkpoints = true
	legacy := &reviewingDialer{Dialer: dial, check: func(context.Context, []change.Command, string, bool) error { return nil }}
	j := new(journals)
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs), Dialer: legacy, Read: fake.Read,
		Save: true, Checkpoint: true, Journal: j.For,
	})
	if err != nil || rep.Succeeded() || legacy.checkpointed || len(d.Writes()) != 0 || len(d.Saved()) != 0 {
		t.Fatalf("unexpected fallback: %+v, %v", rep, err)
	}
	rec := j.last("chg/sw1")
	if rec.Stage != apply.StagePrecheck || rec.Failure != failure.CodeUnsupported || rec.Sent() {
		t.Fatalf("wrong preflight refusal: %+v", rec)
	}
}

func TestDeploymentSaveAcknowledgedThenCloseFailed(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	dial.CloseErr = failure.New(failure.CodeClosed, "close")
	j := new(journals)
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs), Dialer: dial,
		Read: fake.Read, Journal: j.For, Save: true,
	})
	if err != nil || rep.Succeeded() || len(rep.Waves) != 1 || len(rep.Waves[0].Outcomes) != 1 {
		t.Fatalf("close lost: %+v, %v", rep, err)
	}
	o := rep.Waves[0].Outcomes[0]
	rec := j.last("chg/sw1")
	want := ops.SaveReceipt{Attempted: true, Sent: true, Confirmed: true}
	if o.SaveReceipt == nil || *o.SaveReceipt != want || rec.SaveReceipt == nil || *rec.SaveReceipt != want {
		t.Fatalf("save proof missing: outcome=%+v journal=%+v", o.SaveReceipt, rec.SaveReceipt)
	}
	o.SaveReceipt.Confirmed = false
	if !o.Record.SaveReceipt.Confirmed || !rec.SaveReceipt.Confirmed {
		t.Fatal("shared mutable save proof")
	}
	if !o.Saved || o.Succeeded() || rec.Status != apply.StatusUncertain || rec.Stage != apply.StageClose || len(rec.Steps) != 1 || !rec.Steps[0].Acked || dial.Opens() != 1 {
		t.Fatalf("lost acknowledgment or repeated save: %+v", rec)
	}
}
