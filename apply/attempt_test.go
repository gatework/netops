package apply_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/internal/fake"
)

func TestAttemptObserveStartup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		verified bool
		want     apply.Status
	}{
		{"matches", true, apply.StatusSatisfied},
		{"unconfirmed", false, apply.StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			j := &journal{}
			p := newPlan(t, fake.Config{"hostname sw1"}, "ntp 1")
			a, err := apply.Begin(ctx, apply.Request[fake.Config]{Plan: p, Journal: j, Mode: apply.ModeExecute})
			if err != nil {
				t.Fatal(err)
			}
			observed := evidence.DigestString("live")
			if err := a.ObserveStartup(ctx, observed, true); !errors.Is(err, apply.ErrProtocol) {
				t.Fatalf("before Execute: %v", err)
			}
			s := &session{cfg: fake.Config{"hostname sw1", "ntp 1"}}
			if rec, err := a.Execute(ctx, s); err != nil || rec.Status != apply.StatusSatisfied {
				t.Fatalf("execute: %v %s", err, rec.Status)
			}
			if err := a.ObserveStartup(ctx, "invalid", true); !errors.Is(err, apply.ErrProtocol) {
				t.Fatalf("invalid digest: %v", err)
			}
			err = a.ObserveStartup(ctx, observed, tc.verified)
			if (err == nil) != tc.verified {
				t.Fatalf("observation: %v", err)
			}
			if err := a.ObserveStartup(ctx, observed, !tc.verified); !errors.Is(err, apply.ErrProtocol) {
				t.Fatalf("replaced startup evidence: %v", err)
			}
			// Even if the caller ignores a negative observation, Finalize must fail.
			rec, err := a.Finalize(ctx, apply.StageSave, nil, nil)
			if (err == nil) != tc.verified || rec.Status != tc.want || rec.Sent() || len(s.writes) != 0 {
				t.Fatalf("finalized: %+v err=%v", rec, err)
			}
			if !tc.verified && (rec.Failure != failure.CodeUnconfirmed || rec.Stage != apply.StageSave) {
				t.Fatalf("wrong failure: %+v", rec)
			}
			if err := a.ObserveStartup(ctx, observed, true); !errors.Is(err, apply.ErrProtocol) {
				t.Fatalf("after Finalize: %v", err)
			}
			want := apply.SaveReceipt{StartupVerified: tc.verified}
			for _, r := range []apply.Record{rec, a.Record(), j.records[len(j.records)-1]} {
				if r.Observed != observed || r.SaveReceipt == nil || *r.SaveReceipt != want {
					t.Fatalf("unexpected proof: %+v", r)
				}
			}
		})
	}
}

func TestAttemptRejectsStartupEvidenceOutsideSatisfiedExecution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mode   apply.Mode
		cfg    fake.Config
		cancel bool
		want   error
	}{
		{"wrote", apply.ModeExecute, fake.Config{"hostname sw1"}, false, apply.ErrProtocol},
		{"dry run", apply.ModeDryRun, fake.Config{"hostname sw1", "ntp 1"}, false, apply.ErrProtocol},
		{"cancelled", apply.ModeExecute, fake.Config{"hostname sw1", "ntp 1"}, true, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a, err := apply.Begin(ctx, apply.Request[fake.Config]{Plan: newPlan(t, fake.Config{"hostname sw1"}, "ntp 1"), Journal: &journal{}, Mode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Execute(ctx, &session{cfg: tc.cfg}); err != nil {
				t.Fatal(err)
			}
			if tc.cancel {
				cancel()
			}
			if err := a.ObserveStartup(ctx, evidence.DigestString("live"), true); !errors.Is(err, tc.want) || a.Record().SaveReceipt != nil {
				t.Fatalf("unexpected observation: %v", err)
			}
			_, err = a.Finalize(ctx, apply.StageSave, nil, nil)
			if (err != nil) != tc.cancel {
				t.Fatalf("finalize: %v", err)
			}
		})
	}
}
