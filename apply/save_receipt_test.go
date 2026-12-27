package apply_test

import (
	"context"
	"testing"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/internal/fake"
)

type savePlan struct{ *change.Plan[fake.Config] }

func (p savePlan) SaveProcedure() evidence.Digest                   { return p.Baseline() }
func (p savePlan) Commands() []change.Command                       { return nil }
func (p savePlan) Verify(_, _ fake.Config) (evidence.Digest, error) { return p.Baseline(), nil }

type saveSession struct {
	session
	receipt   apply.SaveReceipt
	procedure evidence.Digest
}

func (s *saveSession) SaveReviewedWithReceipt(_ context.Context, digest evidence.Digest) (apply.SaveReceipt, error) {
	s.procedure = digest
	return s.receipt, nil
}

func TestSaveOnlyJournal(t *testing.T) {
	t.Parallel()
	base := fake.Config{"hostname sw1"}
	p := savePlan{newPlan(t, base, "description fixture")}
	for _, confirmed := range []bool{true, false} {
		j := &journal{}
		s := &saveSession{receipt: apply.SaveReceipt{Attempted: true, Sent: true, Confirmed: confirmed, Uncertain: !confirmed}}
		s.cfg = base
		rec, err := run(t.Context(), s, apply.Request[fake.Config]{Plan: p, Mode: apply.ModeExecute, Journal: j})
		if (err == nil) != confirmed || s.procedure != p.SaveProcedure() || len(s.writes) != 0 || rec.SaveReceipt == nil || *rec.SaveReceipt != s.receipt {
			t.Fatalf("save-only result %+v, %v", rec, err)
		}
		rec.SaveReceipt.Confirmed = !confirmed
		if got := j.records[len(j.records)-1].SaveReceipt; got == nil || *got != s.receipt {
			t.Fatalf("journal receipt changed: %+v", got)
		}
	}
}
