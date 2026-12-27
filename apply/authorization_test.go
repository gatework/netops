package apply_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/internal/fake"
)

type twoCommands struct{ apply.Plan[fake.Config] }

func (twoCommands) Commands() []change.Command { return change.Commands("ntp 1", "ntp 2") }

func TestReauthorizeAfterIntent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stage  apply.Stage
		writes int
		status apply.Status
	}{
		{"preflight", apply.StagePrecheck, 0, apply.StatusFailed},
		{"checkpoint", apply.StageCheckpoint, 0, apply.StatusFailed},
		{"first", apply.StageWrite, 0, apply.StatusFailed},
		{"second", apply.StageWrite, 1, apply.StatusUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			j := &journal{}
			s := &batchSession{}
			revoked := errors.New("private-grant-detail")
			req := apply.Request[fake.Config]{Plan: twoCommands{newPlan(t, nil, "ntp 1")}, Journal: j, Mode: apply.ModeExecute}
			req.Reauthorize = func(d device.Device) error {
				r := j.records[len(j.records)-1]
				if d.ID != "sw1" {
					t.Fatal("wrong target", d)
				}
				if tc.stage == apply.StagePrecheck || len(r.Steps) > 0 || r.Pending != nil && *r.Pending == tc.writes {
					return revoked
				}
				return nil
			}
			a, err := apply.Begin(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stage == apply.StageCheckpoint {
				err = a.Checkpoint(ctx, "before", func(context.Context) error { t.Fatal("unauthorized checkpoint"); return nil })
			} else {
				_, err = a.Execute(ctx, s)
			}
			rec, err := a.Finalize(ctx, tc.stage, err, nil)
			if !errors.Is(err, revoked) || strings.Contains(err.Error(), revoked.Error()) ||
				rec.Failure != failure.CodeRejected || rec.Stage != tc.stage || rec.Status != tc.status ||
				rec.Pending != nil || len(rec.Steps) != 0 || rec.Acked != tc.writes || len(s.writes) != tc.writes ||
				(tc.stage == apply.StagePrecheck && s.reviews != 0) {
				t.Fatalf("receipt=%+v reviews=%d writes=%v error=%v", rec, s.reviews, s.writes, err)
			}
		})
	}
}

func TestReauthorizationCancelledDuringCheck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{}
	j := &journal{}
	req := apply.Request[fake.Config]{Plan: newPlan(t, nil, "ntp 1"), Mode: apply.ModeExecute, Journal: j}
	req.Reauthorize = func(device.Device) error {
		if j.records[len(j.records)-1].Pending != nil {
			cancel()
		}
		return nil
	}
	rec, err := run(ctx, s, req)
	if !errors.Is(err, context.Canceled) || rec.Sent() || len(s.writes) > 0 || rec.Status != apply.StatusFailed {
		t.Fatal(rec, err)
	}
}
