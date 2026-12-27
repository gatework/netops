package ops_test

import (
	"context"
	"testing"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
)

type reviewingDialer struct {
	ops.Dialer
	check        func(context.Context, []change.Command, string, bool) error
	checkpointed bool
}

func (d *reviewingDialer) Open(ctx context.Context, target device.Device, run func(context.Context, ops.Session) error) (error, error) {
	return d.Dialer.Open(ctx, target, func(ctx context.Context, s ops.Session) error {
		caps, ok := s.(writeSession)
		if !ok {
			return failure.New(failure.CodeUnsupported, "test session")
		}
		return run(ctx, reviewingSession{writeSession: caps, d: d})
	})
}

type writeSession interface {
	ops.Session
	ops.Writer
	Save(ctx context.Context) (ops.SaveReceipt, error)
	ops.Checkpointer
}
type reviewingSession struct {
	writeSession
	d *reviewingDialer
}

func (s reviewingSession) Preflight(ctx context.Context, commands []change.Command, name string, save bool) error {
	return s.d.check(ctx, commands, name, save)
}

func (s reviewingSession) Checkpoint(ctx context.Context, name string) error {
	s.d.checkpointed = true
	return s.writeSession.Checkpoint(ctx, name)
}

func TestDeploymentReviewsBatchBeforeCheckpoint(t *testing.T) {
	t.Parallel()
	dial, devs := lab(1, "hostname sw")
	devs["sw1"].Checkpoints = true
	ps := plans(t, 1, "ntp 1", devs)
	j := &journals{}
	checked := false
	d := &reviewingDialer{Dialer: dial, check: func(_ context.Context, cmds []change.Command, name string, save bool) error {
		checked = len(cmds) == 1 && cmds[0].Text == "ntp 1" && name != "" && save
		return failure.New(failure.CodeInvalid, "review").Because("vetoed")
	}}
	rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
		Mode: apply.ModeExecute, Plans: ps, Dialer: d, Read: fake.Read, Journal: j.For, Save: true, Checkpoint: true,
	})
	if err != nil || rep.Succeeded() || !checked || d.checkpointed || len(devs["sw1"].Writes()) != 0 {
		t.Fatalf("review=%v checkpoint=%v report=%+v err=%v", checked, d.checkpointed, rep, err)
	}
	if final := j.last("chg/sw1"); final.Status != apply.StatusFailed || final.Stage != apply.StagePrecheck || final.Sent() {
		t.Fatalf("unexpected intent: %+v", final)
	}
}
