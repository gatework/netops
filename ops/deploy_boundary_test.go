package ops_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/ops"
)

// Explicitly isolate the test fleet. Tests of individual gates may replace
// any of these dependencies. Production has no fallback authorization path.
func testControls[C any](r ops.DeployRequest[C]) ops.DeployRequest[C] {
	if r.Authorize == nil {
		r.Authorize = func(device.Device) error { return nil }
	}
	if r.Leases == nil {
		r.Leases = lease.NewManager(&leaseStore{live: make(map[string]lease.Lease)}, nil)
		r.Holder = lease.Holder{Tool: "test", Actor: "test-operator"}
	}
	if r.Governance == nil {
		r.Governance = &ops.Governance{
			Request: governance.Request{Class: governance.ClassNormal},
			Policy:  governance.Policy{MaxDevices: map[governance.Class]int{governance.ClassNormal: len(r.Plans)}},
		}
	}
	return r
}

func deployForTest[C any](ctx context.Context, r ops.DeployRequest[C]) (ops.DeployReport, error) {
	if r.Mode == apply.ModeExecute {
		r = testControls(r)
	}
	if r.Save && r.SaveProcedures == nil {
		r.SaveProcedures = make(map[string]evidence.Digest, len(r.Plans))
		for _, p := range r.Plans {
			r.SaveProcedures[p.Target().ID] = fake.SaveDigest()
		}
	}
	return ops.Deploy(ctx, r)
}

func TestDeployRequiresControlsBeforeDial(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"missing_authorization", "missing_leases", "missing_governance", "dry_run"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			dial, devs := lab(1, "hostname sw")
			req := ops.DeployRequest[fake.Config]{Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs), Dialer: dial, Read: fake.Read, Journal: new(journals).For}
			if missing == "dry_run" {
				req.Mode = apply.ModeDryRun
				rep, err := ops.Deploy(t.Context(), req)
				if err != nil || !rep.Succeeded() || len(devs["sw1"].Writes()) != 0 {
					t.Fatalf("dry run: %+v, %v", rep, err)
				}
				return
			}
			req = testControls(req)
			switch missing {
			case "missing_authorization":
				req.Authorize = nil
			case "missing_leases":
				req.Leases = nil
			case "missing_governance":
				req.Governance = nil
			}
			rep, err := ops.Deploy(t.Context(), req)
			if !errors.Is(err, apply.ErrProtocol) || failure.Primary(err) != failure.CodeInvalid || failure.Reason(err) != missing || rep.Succeeded() || dial.Opens() != 0 || len(devs["sw1"].Writes()) != 0 {
				t.Fatalf("deployment passed without %s: %+v, %v", missing, rep, err)
			}
		})
	}
}
