package ops_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/health"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/rollout"
)

type transientJournal struct {
	apply.Journal
	attempts int
}

func (j *transientJournal) Write(ctx context.Context, r apply.Record) error {
	if r.Observed != "" {
		j.attempts++
		if j.attempts == 1 {
			return errors.New("temporary storage failure")
		}
	}
	return j.Journal.Write(ctx, r)
}

func TestDeployFinalJournalRetryDoesNotCompleteSkippedSteps(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	j := &journals{}
	first := &transientJournal{Journal: j.For(ps[0])}
	notify, events := notifier(t)
	var checks int
	req := ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: ps, Dialer: dial, Read: fake.Read, Save: true,
		Notify: notify, Strategy: rollout.Strategy{WaveSize: 1},
		Journal: func(p *change.Plan[fake.Config]) apply.Journal {
			if p == ps[0] {
				return first
			}
			return j.For(p)
		},
		Health: func(context.Context, ops.Session, device.Device) (health.Snapshot, error) {
			checks++
			return health.Snapshot{}, nil
		},
	}
	rep, err := deployForTest(t.Context(), req)
	if err != nil || rep.Succeeded() || !rep.Stopped || len(rep.Waves) != 1 || len(rep.Pending) != 1 {
		t.Fatalf("journal failure did not stop deployment: %+v, %v", rep, err)
	}
	o := rep.Waves[0].Outcomes[0]
	if o.Succeeded() || !slices.Contains(o.Codes, failure.CodeStorage) || o.Saved || checks != 1 {
		t.Fatalf("skipped health check or save counted as success: %+v, checks=%d", o, checks)
	}
	final := j.last("chg/sw1")
	diag := apply.Diagnostic{Stage: apply.StageJournal, Code: failure.CodeStorage}
	if first.attempts != 2 || final.Unconfirmed || final.Status != apply.StatusUncertain || !slices.Contains(final.Diagnostics, diag) {
		t.Fatalf("final receipt after %d attempts: %+v", first.attempts, final)
	}
	if dial.Opens() != 1 || len(devs["sw1"].Writes()) != 1 || len(devs["sw1"].Saved()) != 0 {
		t.Fatal("unexpected session, replay or save")
	}
	if got := kinds(events.Events()); !slices.Equal(got, []string{string(event.KindChangeUncertain)}) {
		t.Fatalf("events %v", got)
	}
}

func TestDeployRejectsConcurrentAliasesBeforeOpeningAnyWave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		alias    string
		reviewed bool
	}{
		{"generated", "192.0.2.2", false},
		{"generated mapped", "::ffff:192.0.2.2", false},
		{"reviewed", "192.0.2.2", true},
		{"reviewed mapped", "::ffff:192.0.2.2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dial, devs := lab(3, "hostname sw")
			ps := plans(t, 3, "ntp 1", devs)
			ds := devices(3)
			ds[2].Mgmt = netip.MustParseAddr(tc.alias)
			p, err := fake.NewPlan(ps[2].Meta(), ds[2], fake.Config(devs["sw3"].Config()),
				fake.AddLine{Line: "ntp 1"})
			if err != nil {
				t.Fatal(err)
			}
			ps[2] = p
			j := &journals{}
			req := ops.DeployRequest[fake.Config]{
				Mode: apply.ModeExecute, Plans: ps, Dialer: dial, Read: fake.Read, Journal: j.For,
				Strategy: rollout.Strategy{Canary: 1, WaveSize: 2},
			}
			if tc.reviewed {
				req.Waves = []rollout.Wave{{Index: 1, Devices: ds[:1]}, {Index: 2, Devices: ds[1:]}}
			}
			if _, err := deployForTest(t.Context(), req); !errors.Is(err, batch.ErrInvalid) || dial.Opens() != 0 {
				t.Fatalf("aliases: err=%v, opens=%d", err, dial.Opens())
			}
			req.Waves = nil
			req.Strategy = rollout.Strategy{WaveSize: 1}
			if rep, err := deployForTest(t.Context(), req); err != nil || !rep.Succeeded() || dial.Opens() != 3 {
				t.Fatalf("serial access: %+v, %v", rep, err)
			}
		})
	}
}

type rejectPlan struct{}

func (rejectPlan) Write(context.Context, apply.Record) error {
	return errors.New("cannot persist plan")
}

func TestDeployPersistsBeforeOpening(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Plans: plans(t, 1, "ntp 1", devs), Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read,
		Journal: func(*change.Plan[fake.Config]) apply.Journal { return rejectPlan{} },
		Health: func(context.Context, ops.Session, device.Device) (health.Snapshot, error) {
			t.Error("read before planned")
			return health.Snapshot{}, nil
		},
	})
	if err != nil || rep.Succeeded() || dial.Opens() != 0 || rep.Waves[0].Outcomes[0].Record.Failure != failure.CodeStorage {
		t.Fatal(rep, err)
	}
}

func TestDeployValidatesEntireScheduleAndReview(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	req := ops.DeployRequest[fake.Config]{Mode: apply.ModeExecute, Plans: ps, Dialer: dial, Read: fake.Read, Journal: new(journals).For}
	w := []rollout.Wave{{Index: 1, Devices: []device.Device{ps[0].Target()}}, {Index: 2, Devices: make([]device.Device, batch.MaxWorkers+1)}}
	req.Waves = w
	if _, err := deployForTest(t.Context(), req); err == nil || dial.Opens() != 0 {
		t.Fatal("oversized final wave", err)
	}
	req.Waves = nil
	digest, err := ops.ChangeSet(ps)
	if err != nil {
		t.Fatal(err)
	}
	req.Governance = &ops.Governance{Policy: governance.Policy{Approvals: map[governance.Class]int{governance.ClassNormal: 1}}, Request: governance.Request{
		Class: governance.ClassNormal, Author: "bob", Approvals: []governance.Approval{{By: "alice", At: t0, Plan: digest}},
	}}
	if rep, err := deployForTest(t.Context(), req); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 || !slices.Contains(rep.Gate.Refusals, governance.ReasonInvalidAuthor) {
		t.Fatal(rep, err)
	}
	req.Governance.Request.Author = ""
	if rep, err := deployForTest(t.Context(), req); !errors.Is(err, ops.ErrDenied) || dial.Opens() != 0 || !slices.Contains(rep.Gate.Refusals, governance.ReasonSelfApproval) {
		t.Fatal(rep, err)
	}
}

func TestDeployHealthErrorIgnoresFailureBudget(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	n := 0
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Plans: plans(t, 2, "ntp 1", devs), Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read,
		Journal: new(journals).For, Save: true, Strategy: rollout.Strategy{WaveSize: 1, MaxFailures: 3},
		Health: func(context.Context, ops.Session, device.Device) (health.Snapshot, error) {
			n++
			if n > 1 {
				return health.Snapshot{}, failure.New(failure.CodeTimeout, "read")
			}
			return health.Snapshot{}, nil
		},
	})
	if !errors.Is(err, ops.ErrHealth) || len(rep.Pending) != 1 || !rep.Stopped || dial.Opens() != 1 || len(devs["sw1"].Saved()) > 0 {
		t.Fatal(rep, err)
	}
	rec := rep.Waves[0].Outcomes[0].Record
	if rec.Status != apply.StatusUncertain || rec.Stage != apply.StageHealth || rec.Failure != failure.CodeTimeout || !rec.Observed.Valid() {
		t.Fatal(rec)
	}
}

func TestDeployFreezesReviewedWavesBeforeCallbacks(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	waves := []rollout.Wave{{Index: 1, Devices: []device.Device{ps[0].Target()}}, {Index: 2, Devices: []device.Device{ps[1].Target()}}}
	devs["sw1"].AfterWrite = func(*fake.Device) { waves[1].Devices[0] = ps[0].Target() }
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Plans: ps, Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read, Waves: waves, Journal: new(journals).For,
	})
	if err != nil || !rep.Succeeded() || len(devs["sw1"].Writes()) != 1 || len(devs["sw2"].Writes()) != 1 {
		t.Fatal(rep, err)
	}
}

func TestDeployRejectsAffinityBypassInReviewedWaves(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	ds := devices(2)
	ds[1].Role = "other"
	req := ops.DeployRequest[fake.Config]{
		Plans: ps, Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read, Journal: new(journals).For,
		Waves:    []rollout.Wave{{Index: 1, Devices: ds}},
		Strategy: rollout.Strategy{AntiAffinity: func(d device.Device) string { return d.Role }},
	}
	if _, err := deployForTest(t.Context(), req); !errors.Is(err, rollout.ErrInvalid) || dial.Opens() != 0 {
		t.Fatalf("wave overrode plan affinity: err=%v opens=%d", err, dial.Opens())
	}
}

func TestDeployRechecksApprovalBetweenWaves(t *testing.T) {
	t.Parallel()
	dial, devs := lab(2, "hostname sw")
	ps := plans(t, 2, "ntp 1", devs)
	digest, err := ops.ChangeSet(ps)
	if err != nil {
		t.Fatal(err)
	}
	now := t0
	g := &ops.Governance{
		Policy:  governance.Policy{ApprovalTTL: time.Hour, Approvals: map[governance.Class]int{governance.ClassNormal: 1}},
		Request: governance.Request{Class: governance.ClassNormal, Approvals: []governance.Approval{{By: "bob", At: t0, Plan: digest}}},
	}
	devs["sw1"].AfterWrite = func(*fake.Device) {
		now = t0.Add(2 * time.Hour)
		// Reusing the caller's policy or approval would authorize wave two.
		g.Policy.ApprovalTTL = 0
		g.Request.Approvals[0].At = now
	}
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Plans: ps, Mode: apply.ModeExecute, Dialer: dial, Read: fake.Read, Journal: new(journals).For,
		Strategy: rollout.Strategy{WaveSize: 1}, Now: func() time.Time { return now },
		Governance: g,
	})
	if !errors.Is(err, ops.ErrDenied) || !rep.Stopped || len(rep.Pending) != 1 || dial.Opens() != 1 || !slices.Contains(rep.Gate.Refusals, governance.ReasonApprovalExpired) {
		t.Fatalf("expired approval: err=%v stopped=%v pending=%d opens=%d gate=%+v", err, rep.Stopped, len(rep.Pending), dial.Opens(), rep.Gate)
	}
}

func TestDeployRevokedBeforeSaveAndCloseFailure(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	dial.CloseErr = failure.New(failure.CodeClosed, "close")
	dev := devs["sw1"]
	j := &journals{}
	req := ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
		Dialer: dial, Read: fake.Read, Journal: j.For, Save: true,
		Reauthorize: func(device.Device) error {
			if len(dev.Writes()) > 0 {
				return ops.ErrUnauthorized
			}
			return nil
		},
	}
	rep, err := deployForTest(t.Context(), req)
	if err != nil || rep.Succeeded() || len(rep.Waves) != 1 || len(rep.Waves[0].Outcomes) != 1 {
		t.Fatal(rep, err)
	}
	o := rep.Waves[0].Outcomes[0]
	r := j.last("chg/sw1")
	if r.Stage != apply.StageSave || r.Status != apply.StatusUncertain || r.Acked != 1 ||
		!r.Observed.Valid() || !slices.Contains(o.Codes, failure.CodeRejected) || !slices.Contains(o.Codes, failure.CodeClosed) ||
		o.Saved || len(dev.Saved()) != 0 || len(dev.Writes()) != 1 || dial.Opens() != 1 {
		t.Fatalf("unexpected write, save or final outcome: %+v", o)
	}
}

func TestDeployObserversCannotRewriteOutcome(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	ps := plans(t, 1, "ntp 1", devs)
	j := &journals{}
	req := ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: ps, Dialer: dial, Read: fake.Read, Journal: j.For,
		Events: batch.Events[ops.Outcome]{Finished: func(r batch.Result[ops.Outcome]) {
			r.Value.Record.Commands[0] = "changed"
		}},
	}
	rep, err := deployForTest(t.Context(), req)
	if err != nil || !rep.Succeeded() {
		t.Fatal(err)
	}
	if rep.Waves[0].Outcomes[0].Record.Commands[0] == "changed" {
		t.Fatal("event callback changed reviewed command")
	}
}
