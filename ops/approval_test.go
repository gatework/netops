package ops_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
)

func TestDeployRequiresApprovalOfCompletedChangeSet(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	meta := ps[1].Meta()
	meta.Created = t0.Add(time.Second)
	meta.Ticket = "ops-543"
	var err error
	ps[1], err = fake.NewPlan(meta, ps[1].Target(), fake.Config(devs["sw2"].Config()), fake.AddLine{Line: "ntp 1"})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := ops.ChangeSet(ps)
	if err != nil {
		t.Fatal(err)
	}
	g := &ops.Governance{Policy: governance.Policy{Approvals: map[governance.Class]int{governance.ClassNormal: 1}},
		Request: governance.Request{Class: governance.ClassNormal, Ticket: meta.Ticket, Approvals: []governance.Approval{{By: "bob", At: t0, Plan: digest}}}}
	req := ops.DeployRequest[fake.Config]{Mode: apply.ModeExecute, Plans: ps, Dialer: dial, Read: fake.Read, Journal: new(journals).For, Governance: g, Now: func() time.Time { return meta.Created }}
	rep, err := deployForTest(t.Context(), req)
	if !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 || rep.Gate == nil || rep.Gate.Allowed {
		t.Fatalf("approval predates a member: opened %d, %v", dial.Opens(), err)
	}
	g.Request.Approvals[0].At = meta.Created
	g.Request.Ticket = "other"
	if _, err = deployForTest(t.Context(), req); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 {
		t.Fatal("replaced the reviewed ticket", err)
	}
	g.Request.Ticket = meta.Ticket
	g.Request.Approvals[0].Ticket = "other"
	if _, err = deployForTest(t.Context(), req); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 {
		t.Fatal("approval for another ticket", err)
	}
	g.Request.Approvals[0].Ticket = meta.Ticket
	if rep, err = deployForTest(t.Context(), req); err != nil || !rep.Succeeded() {
		t.Errorf("valid approval refused: %v, %v", rep.Gate, err)
	}
}
