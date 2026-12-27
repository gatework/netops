package ops_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/ops"
)

func TestRollbackRequiresIndependentReviewAndMatchingState(t *testing.T) {
	t.Parallel()
	for _, method := range []ops.RollbackMethod{ops.RestoreScript, ops.RestoreCheckpoint} {
		t.Run(string(method), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dial, devs := lab(1, "hostname sw")
			dev := devs["sw1"]
			dev.Checkpoints = true
			j := &journals{}
			ps := plans(t, 1, "ntp 1", devs)
			now := func() time.Time { return t0 }
			rep, err := deployForTest(ctx, ops.DeployRequest[fake.Config]{Plans: ps, Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read, Journal: j.For, Checkpoint: true, Now: now})
			if err != nil || !rep.Succeeded() {
				t.Fatal(rep, err)
			}
			rec := rep.Waves[0].Outcomes[0].Record
			meta := change.Meta{ID: "undo", Created: t0, Author: "alice", Ticket: "CHG-1"}
			early := meta
			early.Created = rec.Finished.Add(-time.Second)
			if _, err := ops.NewRollback(early, ps[0], rec, method); !errors.Is(err, apply.ErrProtocol) {
				t.Errorf("rollback predates original receipt: %v", err)
			}
			p, err := ops.NewRollback(meta, ps[0], rec, method)
			if err != nil {
				t.Fatal(err)
			}
			digest, err := p.Digest()
			if err != nil || digest == rec.Identity.PlanDigest {
				t.Fatal(digest, err)
			}
			other := rec
			other.Identity.Attempt = "other"
			alt, err := ops.NewRollback(meta, ps[0], other, method)
			if err != nil {
				t.Fatal(err)
			}
			if d, _ := alt.Digest(); d == digest {
				t.Fatal("missing execution binding")
			}
			other.Unconfirmed = true
			if _, err := ops.NewRollback(meta, ps[0], other, method); !errors.Is(err, apply.ErrProtocol) {
				t.Fatal(err)
			}
			st := &leaseStore{live: make(map[string]lease.Lease)}
			req := ops.RollbackRequest[fake.Config]{Plan: p, Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read, Journal: j.For(ps[0]), Now: now,
				Authorize: func(device.Device) error { return nil }, Leases: lease.NewManager(st, nil), Holder: lease.Holder{Tool: "test", Actor: "operator"},
				Governance: ops.Governance{Request: governance.Request{Class: governance.ClassNormal, Ticket: meta.Ticket}}}
			for _, bad := range [][]governance.Approval{nil, {{By: "bob", Plan: rep.ChangeSet, At: t0}}, {{By: "alice", Plan: digest, At: t0}}, {{By: "bob", Plan: digest, At: t0.Add(time.Minute)}}} {
				req.Governance.Request.Approvals = bad
				if _, err := ops.Rollback(ctx, req); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 1 || st.releases != 0 {
					t.Fatal(err)
				}
			}
			req.Governance.Request.Approvals = []governance.Approval{{By: "bob", Plan: digest, At: t0}}
			wrong := req
			wrong.Governance.Request.Ticket = "CHG-2"
			if _, err := ops.Rollback(ctx, wrong); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 1 || st.releases != 0 {
				t.Fatalf("rollback ticket mismatch accepted: %v", err)
			}
			dev.SetConfig("hostname sw", "ntp 1", "external")
			r, err := ops.Rollback(ctx, req)
			if !errors.Is(err, change.ErrDrifted) || r.Failure != failure.CodeDrifted || r.Sent() || len(dev.Writes()) != 1 || len(dev.Config()) != 3 {
				t.Fatal(r, err)
			}
			dev.SetConfig("hostname sw", "ntp 1")
			checks := 0
			revoked := req
			revoked.Reauthorize = func(device.Device) error {
				checks++
				if checks == 1 {
					return nil
				}
				return ops.ErrUnauthorized
			}
			r, err = ops.Rollback(ctx, revoked)
			stage := apply.StageWrite
			if method == ops.RestoreCheckpoint {
				stage = apply.StageRestore
			}
			if !errors.Is(err, ops.ErrUnauthorized) || r.Stage != stage || r.Sent() || r.Status != apply.StatusFailed ||
				!slices.Equal(dev.Config(), []string{"hostname sw", "ntp 1"}) || len(dev.Writes()) != 1 {
				t.Fatalf("authorization revoked after restore preflight: %+v %v", r, err)
			}
			r, err = ops.Rollback(ctx, req)
			if err != nil || r.Status != apply.StatusVerified || r.Identity.PlanDigest != digest || r.Identity.Attempt == rec.Identity.Attempt || !slices.Equal(dev.Config(), []string{"hostname sw"}) {
				t.Fatal(r, err)
			}
			if !(ops.Outcome{Record: r, RolledBack: true}).Succeeded() {
				t.Fatal("independent recovery counted as a failed operation")
			}
			if method == ops.RestoreCheckpoint && !slices.Contains(r.Steps, apply.Step{Stage: apply.StageRestore, Name: p.Checkpoint(), Acked: true}) {
				t.Fatal(r)
			}
			r, err = ops.Rollback(ctx, req)
			if err != nil || r.Status != apply.StatusSatisfied || r.Sent() || st.releases != 4 {
				t.Fatal(r, err)
			}
		})
	}
}
