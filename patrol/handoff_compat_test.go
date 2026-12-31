package patrol

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/evidence"
)

func TestHandoffInterruptedPairAndNewerReceipt(t *testing.T) {
	t.Parallel()
	q, save := roundFixture(t, "swtele")
	before, after := save("old", 10), save("new", 5)
	failed := save("interrupted", 7)
	failed.State = "failed"
	for _, r := range []Round{before, failed, after} {
		recordRound(t, q, r)
	}
	newer := save("other", 3)
	newer.Job = "swtele.fast"
	recordRound(t, q, newer)
	ctx := t.Context()
	history, err := SelectRounds(ctx, q, 5)
	if err != nil || history.Continuous != 1 || !slices.Equal(history.Gaps, []string{"round_interrupted"}) {
		t.Fatal("lost interruption", history, err)
	}
	for _, handoff := range []bool{false, true} {
		pair, gaps, other := scheduled(ctx, q, handoff)
		if !pair.Scheduled || pair.Before != before.Ledger || pair.After != after.Ledger || !slices.Equal(gaps, history.Gaps) {
			t.Fatal("advisory changed the interrupted selection", pair, gaps)
		}
		if handoff && (len(other) != 1 || other[0].Ledger != newer.Ledger) || !handoff && len(other) > 0 {
			t.Fatal("incorrect advisory", handoff, other)
		}
	}
	repeated := save("repeated", 1)
	repeated.Job, repeated.Ledger = newer.Job, before.Ledger
	recordRound(t, q, repeated)
	if _, gaps, other := scheduled(ctx, q, true); len(other) != 0 || !slices.Equal(gaps, history.Gaps) {
		t.Fatal("older ledger advertised as a new observation", gaps, other)
	}
}

func TestHandoffSharedSourceDoesNotCarryCallerKeys(t *testing.T) {
	t.Parallel()
	q := Query{Module: "fabric", Environment: "default", Before: "native-a", After: "native-b", Assistant: true}
	shared, err := handoffSource(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	read := func(context.Context, Query) (Report, error) { return shared, nil }
	first, err := inspect(handoffCaller(t, "alice", q.Module), read, q, true)
	if err != nil || first.Items[0].reviewKey == "" {
		t.Fatal("missing original handoff", err)
	}
	key := first.Items[0].reviewKey
	unscoped, err := inspect(t.Context(), read, q, true)
	if err != nil || unscoped.Items[0].reviewKey != "" {
		t.Fatal("returned a previous caller's key", err)
	}
	second, err := inspect(handoffCaller(t, "bob", q.Module), read, q, true)
	if err != nil || second.Items[0].reviewKey == key || first.Items[0].reviewKey != key || shared.Items[0].reviewKey != "" {
		t.Fatal("scoped handoff mutated provider data or another caller's report", err)
	}
}

func TestHandoffRejectsLostIdentity(t *testing.T) {
	t.Parallel()
	q := Query{Module: "swtele", Environment: "default", Before: "native-a", After: "native-b"}
	ctx := t.Context()
	report, err := handoffSource(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	item := &report.Items[0]
	q.SubjectKey = subjectKey(ctx, q, *item)
	item.Subject, item.Identity = item.Identity, ""
	var page ReviewPage
	err = readSource(ctx, &page, q, func(context.Context, Query) (Report, error) { return report, nil }, reviewOptions{SubjectKey: q.SubjectKey}, false)
	if err != nil || len(page.Items) > 0 || len(page.Reports) != 1 || !slices.Contains(page.Reports[0].Gaps, "pinned_object_unavailable") {
		t.Fatal("display label silently substituted for original object identity", page, err)
	}
}

func TestHandoffExcludesUnreplayableObjects(t *testing.T) {
	t.Parallel()
	for _, problem := range []string{"duplicate_outcome", "ambiguous_observation", "missing_identity", "duplicate_row", "label_collision", "unobserved", "invalid_rule"} {
		t.Run(problem, func(t *testing.T) {
			t.Parallel()
			read := func(ctx context.Context, q Query) (Report, error) {
				r, err := handoffSource(ctx, q)
				if err != nil {
					return Report{}, err
				}
				i := r.Items[0]
				r.Items = []Item{i}
				switch problem {
				case "duplicate_row":
					r.Items = append(r.Items, i)
				case "label_collision":
					i.Subject, i.Identity = i.Identity, ""
					r.Items = append(r.Items, i)
				case "unobserved":
					r.Items[0].Unobserved = true
				case "invalid_rule":
					r.Items[0].Rule = strings.Repeat("r", 161)
				default:
					r.Items[0].Gaps = []string{problem}
					r.Items[0].Status = "unknown"
					r.Items[0].Evidence = []string{"record"}
				}
				return r, nil
			}
			layout := handoffLayout(t)
			ctx := handoffCaller(t, "alice", "fabric")
			sources := []Provider{{"fabric", read}}
			opt := reviewOptions{Module: "fabric", Before: "native-a", After: "native-b", Limit: 1}
			for _, assistant := range []bool{false, true} {
				p, err := run(ctx, "netops", sources, layout, opt.Options, runMode{assistant: assistant, handoff: true})
				if err != nil || p.Matched == 0 || len(p.followUp("netops", false)) != 0 {
					t.Fatal("patrol offered an unusable handoff or hid the issue", err, p)
				}
				r, err := review(ctx, "netops", sources, nil, layout, opt, assistant)
				if err != nil || r.Matched == 0 || len(r.document(ctx, "netops", opt, false)["next_actions"].([]object)) != 0 {
					t.Fatal("review offered an unusable handoff or hid the issue", err, r)
				}
				var out strings.Builder
				if err := r.render(&out, "netops", opt); err != nil || strings.Contains(out.String(), "--subject-key") {
					t.Fatal("rendered an unusable command", err, out.String())
				}
			}
		})
	}
}

func TestHandoffDispatchSkipPreservesPatrol(t *testing.T) {
	t.Parallel()
	q, save := roundFixture(t, "fabric")
	ctx := t.Context()
	recordRound(t, q, save("old", 8))
	latest := save("latest", 4)
	recordRound(t, q, latest)
	skip := SkippedSlot{At: q.Now.Add(-time.Minute), Reason: "publication_timeout"}
	if err := RecordSkip(ctx, q.Layout.Paths(q.Environment).Jobs(), q.Environment, latest.Job, evidence.Digest(latest.Scope), skip); err != nil {
		t.Fatal(err)
	}
	read := func(_ context.Context, choice Query) (Report, error) {
		item := Item{Status: "pass", Rule: "member", Identity: "leaf", Layer: "runtime"}
		return Report{Before: choice.Before, After: choice.After, ObservedAt: choice.AfterRound.At, Checked: 1, Comparable: true, Items: []Item{item}}, nil
	}
	report, err := inspect(ctx, read, q, true)
	if err != nil || report.Before != "old" || report.After != "latest" || len(report.Gaps)+len(report.newer) != 0 {
		t.Fatal("dispatch skip changed the published patrol", report, err)
	}
	reports, rows, err := readReview(ctx, q, read)
	if err != nil || len(reports) != 1 || !slices.Contains(reports[0].Gaps, "skipped_runtime_publication_timeout") ||
		len(rows) != 1 || rows[0].Runtime.Status != "not_verified" {
		t.Fatal("rolling review lost the later skip", reports, rows, err)
	}
}

func TestHandoffInvalidSkipCannotConfirmRecovery(t *testing.T) {
	t.Parallel()
	q, save := roundFixture(t, "fabric")
	ctx := t.Context()
	recordRound(t, q, save("old", 8))
	latest := save("latest", 4)
	recordRound(t, q, latest)
	dir := q.Layout.Paths(q.Environment).Jobs()
	future := SkippedSlot{At: q.Now.Add(time.Minute), Reason: "backoff"}
	if err := RecordSkip(ctx, dir, q.Environment, latest.Job, evidence.Digest(latest.Scope), future); err != nil {
		t.Fatal(err)
	}
	read := func(_ context.Context, choice Query) (Report, error) {
		items := []Item{
			{Status: "pass", Rule: "member", Identity: "leaf", Layer: "runtime", Change: "resolved"},
			{Status: "fail", Rule: "config", Identity: "leaf", Layer: "configuration", Change: "new"},
		}
		return Report{Before: choice.Before, After: choice.After, ObservedAt: choice.AfterRound.At, Checked: 2, Comparable: true, Items: items}, nil
	}
	for _, reason := range []string{"future", "malformed"} {
		if reason == "malformed" {
			path, err := skipPath(dir, latest.Job)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		reports, rows, err := readReview(ctx, q, read)
		if err != nil || len(reports) != 1 || !slices.Contains(reports[0].Gaps, "invalid_skip_receipt") || len(rows) != 2 {
			t.Fatal(reason, reports, rows, err)
		}
		for _, row := range rows {
			v, historical := row.Runtime, "pass"
			if row.Rule == "config" {
				v, historical = row.Configuration, "fail"
			}
			if v.Status != "not_verified" || !slices.Contains(v.Gaps, "invalid_skip_receipt") || row.active() || row.Change != "incomparable" || row.Historical != historical {
				t.Fatal(reason, row)
			}
		}
	}
}
