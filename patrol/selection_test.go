package patrol

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/operator"
)

func TestSelectRoundsUsesRuntimeHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, save := roundFixture(t, "swtele")
	q.Layout.App = "swtele"
	for _, class := range []string{"fast", "running_config"} {
		for i, id := range []string{"old", "new"} {
			r := save(class+id, 10-i)
			r.Job = q.Module + "." + class
			recordRound(t, q, r)
		}
	}
	save("manual", 1)
	if s, err := SelectRounds(ctx, q, 5); err != nil || len(s.Rounds) != 0 || !slices.Contains(s.Gaps, "regular_pair_unverified") {
		t.Fatalf("used a non-runtime pair %+v %v", s, err)
	}
	if p, _, _ := scheduled(ctx, q, true); !p.Scheduled || p.After != "ledger-fastnew" {
		t.Fatalf("legacy patrol lost its fast fallback %+v", p)
	}
	recordRound(t, q, save("a", 8))
	if s, err := SelectRounds(ctx, q, 2); err != nil || len(s.Rounds) != 1 || s.Query.Before != "" || s.Query.After != "" || s.Continuous != 1 {
		t.Fatalf("single observation %+v %v", s, err)
	}
	for i, id := range []string{"b", "c", "d", "e", "f"} {
		recordRound(t, q, save(id, 7-i))
	}
	for limit := 2; limit <= 5; limit++ {
		s, err := SelectRounds(ctx, q, limit)
		if err != nil || len(s.Gaps) != 0 || !s.Query.Scheduled || s.Query.Before != "ledger-e" || s.Query.After != "ledger-f" ||
			s.Query.BeforeRound.Collection != "e" || s.Query.AfterRound.Collection != "f" || s.Continuous != limit || len(s.Rounds) != limit {
			t.Fatalf("verified history %+v %v", s, err)
		}
		for i, r := range s.Rounds {
			if i > 0 && !r.Finished.Before(s.Rounds[i-1].At) {
				t.Fatal("nonmonotonic rounds")
			}
		}
	}
	q.Profile.Collect.Modules[q.Module].Schedule.Runtime = new(time.Duration)
	if s, err := SelectRounds(ctx, q, 5); err != nil || len(s.Rounds) != 0 {
		t.Fatalf("used a disabled class %+v %v", s, err)
	}
}

func TestSelectRoundsInterruptions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, save := roundFixture(t, "swtele")
	recordRound(t, q, save("a", 10))
	recordRound(t, q, save("b", 9))
	r := save("failed", 8)
	r.State = "failed"
	recordRound(t, q, r)
	s, err := SelectRounds(ctx, q, 5)
	if err != nil || s.Query.After != "ledger-b" || s.Continuous != 0 || !slices.Contains(s.Gaps, "last_round_incomplete") || !slices.Contains(s.Gaps, "incomplete_runtime") {
		t.Fatalf("latest failure %+v %v", s, err)
	}
	recordRound(t, q, save("c", 7))
	s, err = SelectRounds(ctx, q, 5)
	if err != nil || s.Query.Before != "ledger-b" || s.Query.After != "ledger-c" || s.Continuous != 1 || !slices.Equal(s.Gaps, []string{"round_interrupted"}) {
		t.Fatalf("interrupted pair %+v %v", s, err)
	}
	recordRound(t, q, save("d", 6))
	recordRound(t, q, save("e", 5))
	s, err = SelectRounds(ctx, q, 5)
	if err != nil || s.Continuous != 3 || len(s.Rounds) != 5 || !slices.Contains(s.Gaps, "round_interrupted") {
		t.Fatalf("continuous prefix %+v %v", s, err)
	}
	r = save("future", -1)
	recordRound(t, q, r)
	if s, err := SelectRounds(ctx, q, 2); err != nil || s.Query.After != "ledger-e" || s.Continuous != 0 || !slices.Contains(s.Gaps, "last_round_incomplete") {
		t.Fatalf("future attempt %+v %v", s, err)
	}
}

func TestSelectRoundsRejectsIncomparableReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*Round, Round)
		gap    string
	}{
		{"prior_scope", func(r *Round, _ Round) { r.Scope = "old" }, "scope_changed"},
		{"different_members", func(r *Round, _ Round) { r.Coverage = "other" }, "scope_changed"},
		{"missing_collection", func(r *Round, _ Round) { r.Collection = "missing" }, "round_unavailable"},
		{"same_ledger", func(r *Round, next Round) { r.Ledger = next.Ledger }, "round_unavailable"},
		{"overlap", func(r *Round, next Round) { r.Finished = next.At }, "round_unavailable"},
		{"reused", func(r *Round, _ Round) { r.State = "reused" }, "round_interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q, save := roundFixture(t, "swtele")
			old, next := save("old", 2), save("next", 1)
			tc.mutate(&old, next)
			recordRound(t, q, old)
			recordRound(t, q, next)
			s, err := SelectRounds(t.Context(), q, 5)
			if err != nil || s.Query.Scheduled || s.Query.After != "" || len(s.Rounds) != 1 || s.Continuous != 1 ||
				!slices.Contains(s.Gaps, tc.gap) || !slices.Contains(s.Gaps, "regular_pair_unverified") {
				t.Fatalf("incomparable %+v %v", s, err)
			}
		})
	}
}

func TestSelectRoundsInputs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := Query{Module: "swtele", Before: "one", After: "two", Scheduled: true, BeforeRound: Round{Job: "fake"}}
	s, err := SelectRounds(ctx, q, 5)
	if err != nil || s.Query.Scheduled || s.Query.BeforeRound.Job != "" || s.Query.Before != "one" || s.Query.After != "two" || len(s.Rounds)+len(s.Gaps)+s.Continuous != 0 {
		t.Fatalf("pinned %+v %v", s, err)
	}
	for _, limit := range []int{1, 6} {
		if _, err := SelectRounds(ctx, q, limit); !errors.Is(err, operator.ErrArguments) {
			t.Fatal(limit, err)
		}
	}
	restricted := operator.Operation{}.WithDeviceAuthorization(ctx, func(string, device.Device) bool { return false })
	for _, c := range []context.Context{restricted, WithFullSchedule(restricted, "other")} {
		if s, err := SelectRounds(c, q, 2); !errors.Is(err, operator.ErrDenied) || s.Query.Before != "" || len(s.Gaps) != 0 {
			t.Fatalf("restricted query %+v %v", s, err)
		}
	}
	if _, err := SelectRounds(WithFullSchedule(restricted, q.Module), q, 2); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := SelectRounds(canceled, q, 2); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, before := range []string{"", q.After} {
		q.Before = before
		if _, err := SelectRounds(ctx, q, 2); !errors.Is(err, operator.ErrArguments) {
			t.Fatal(before, err)
		}
	}
}
