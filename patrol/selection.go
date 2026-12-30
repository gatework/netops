package patrol

import (
	"context"
	"slices"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/operator"
)

// Selection binds the chosen pair to a verified history of the same job and
// scope, newest first. Only Rounds[:Continuous] is uninterrupted. A failed
// attempt can leave two comparable rounds but no continuous trend.
type Selection struct {
	Query      Query
	Rounds     []Round
	Continuous int
	Gaps       []string
}

// SelectRounds reads up to limit (2–5) regular receipts using the caller's
// resolved environment, database and clock. Swtele uses runtime only.
// Explicit Before and After IDs bypass receipts and need validation by the
// source. A missing automatic pair leaves both IDs empty and reports a gap.
// Device-scoped callers need an explicit whole-environment grant.
func SelectRounds(ctx context.Context, q Query, limit int) (Selection, error) {
	if err := ctx.Err(); err != nil {
		return Selection{}, err
	}
	if !scheduleAllowed(ctx, q.Module) {
		return Selection{}, operator.ErrDenied
	}
	if limit < 2 || limit > 5 || q.Module == "" || (q.Before == "") != (q.After == "") || q.Before != "" && q.Before == q.After {
		return Selection{}, operator.ErrArguments
	}
	q.Scheduled, q.BeforeRound, q.AfterRound = false, Round{}, Round{}
	if q.After != "" {
		return Selection{Query: q}, nil
	}
	l := q.Layout
	l.App = q.Module
	if q.Now.IsZero() || q.Environment == "" || q.Profile != nil && q.Profile.Name != "" && q.Profile.Name != q.Environment ||
		l.Managed() && l.Paths(q.Environment).Dir == "" {
		return Selection{}, operator.ErrArguments
	}
	s := selectScheduled(ctx, q, limit, q.Module == "swtele")
	if err := ctx.Err(); err != nil {
		return Selection{}, err
	}
	if !s.Query.Scheduled {
		s.Gaps = append(s.Gaps, "regular_pair_unverified")
	}
	slices.Sort(s.Gaps)
	s.Gaps = slices.Compact(s.Gaps)
	return s, nil
}

func scheduleAllowed(ctx context.Context, module string) bool {
	return operator.DeviceAuthorization(ctx) == nil || ctx.Value(scheduleKey{}) == module
}

// The patrol command also checks other configured classes for incomplete
// attempts. Device-scoped sources retain their observation-only fallback.
func scheduled(ctx context.Context, q Query) (Query, []string) {
	if !scheduleAllowed(ctx, q.Module) {
		return q, nil
	}
	s := selectScheduled(ctx, q, 2, false)
	return s.Query, s.Gaps
}

func selectScheduled(ctx context.Context, q Query, limit int, runtimeOnly bool) Selection {
	s := Selection{Query: q}
	if q.Module == "bam" || !q.Layout.Managed() {
		return s
	}
	l := q.Layout
	l.App = "netops"
	paths := l.Paths(q.Environment)
	if paths.Dir == "" {
		return s
	}
	if err := bootstrap.CheckManagedPath(paths.Dir, paths.Jobs()); err != nil {
		s.Gaps = []string{"invalid_receipt"}
		return s
	}
	var scope string
	var project, local bootstrap.SchedulePeriods
	if q.Profile != nil {
		project = q.Profile.Schedule().SchedulePeriods
		if m := q.Profile.Collect.Modules[q.Module].Schedule; m != nil {
			local = m.SchedulePeriods
			if m.All || len(m.Select) > 0 {
				scope = string(ScheduleScope(q.Environment, q.Module, m))
			}
		}
	}
	for _, class := range classes(q.Module, local, project) {
		if runtimeOnly && class != "runtime" {
			continue
		}
		job := q.Module + "." + class
		entries, err := rounds(ctx, paths.Jobs(), q.Environment, job)
		if err != nil {
			s.Gaps = append(s.Gaps, "invalid_receipt")
			continue
		}
		if len(entries) == 0 {
			continue
		}
		if scope != "" && entries[0].Scope != scope {
			s.Gaps = append(s.Gaps, "scope_changed")
			continue
		}
		if entries[0].State != "completed" || entries[0].Finished.After(q.Now) {
			s.Gaps = append(s.Gaps, "last_round_incomplete", "incomplete_"+class)
		}
		if !s.Query.Scheduled {
			selected := verifyRounds(ctx, q, entries, limit)
			s.Gaps = append(s.Gaps, selected.Gaps...)
			if len(selected.Rounds) > len(s.Rounds) {
				s.Query, s.Rounds, s.Continuous = selected.Query, selected.Rounds, selected.Continuous
			}
		}
	}
	return s
}

func verifyRounds(ctx context.Context, q Query, entries []Round, limit int) Selection {
	s := Selection{Query: q}
	for i, r := range entries {
		if r.Scope != entries[0].Scope {
			s.Gaps = append(s.Gaps, "scope_changed")
			break
		}
		if r.State != "completed" || r.Finished.After(q.Now) {
			if i > 0 && i == s.Continuous {
				s.Gaps = append(s.Gaps, "round_interrupted")
			}
			continue
		}
		if !distinctRound(q.Module, s.Rounds, r) {
			s.Gaps = append(s.Gaps, "round_unavailable")
			continue
		}
		if len(s.Rounds) > 0 && s.Rounds[0].Coverage != r.Coverage {
			s.Gaps = append(s.Gaps, "scope_changed")
			break
		}
		saved := r.Coverage
		if r.Confirm(ctx, q.Path) != nil || r.State != "completed" || saved != r.Coverage {
			s.Gaps = append(s.Gaps, "round_unavailable")
			break
		}
		s.Rounds = append(s.Rounds, r)
		if i == s.Continuous {
			s.Continuous++
		}
		if len(s.Rounds) == limit {
			break
		}
	}
	if len(s.Rounds) >= 2 {
		s.Query.AfterRound, s.Query.BeforeRound = s.Rounds[0], s.Rounds[1]
		s.Query.After, s.Query.Before = s.Rounds[0].id(q.Module), s.Rounds[1].id(q.Module)
		s.Query.Scheduled = true
	}
	return s
}

func distinctRound(module string, newer []Round, r Round) bool {
	id := r.id(module)
	if id == "" || r.Coverage == "" || r.Finished.Before(r.At) {
		return false
	}
	for _, n := range newer {
		if !r.Finished.Before(n.At) || n.id(module) == id || n.Collection == r.Collection {
			return false
		}
	}
	return true
}
