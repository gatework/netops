package patrol

import (
	"context"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator"
	store "github.com/gatework/netops/v2/store/environment"
)

func roundFixture(t *testing.T, module string) (Query, func(id string, delta int) Round) {
	t.Helper()
	ctx := t.Context()
	layout := bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir()}}
	c := store.CollectionRef{Environment: "lab", Module: module}
	dir := layout.Paths(c.Environment).Jobs()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := store.Path(layout.DatabaseTarget(c.Environment), c.Environment)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenWriter(ctx, path, c.Environment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	q := Query{Module: c.Module, Environment: c.Environment, Layout: layout, Path: path, Now: time.Now().UTC()}
	local := &bootstrap.ModuleSchedule{Enabled: true, All: true}
	q.Profile = &bootstrap.Environment{Name: "lab"}
	q.Profile.Collect.Modules = map[string]bootstrap.CollectionDefaults{module: {Schedule: local}}
	scope := string(ScheduleScope("lab", module, local))
	return q, func(id string, delta int) Round {
		t.Helper()
		at := q.Now.Add(-time.Duration(delta) * time.Minute)
		d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "nxos"}
		o := capture.Output{Command: "show member", RecordedAt: at, Raw: "answer"}
		cmd := cache.CommandReceipt{Command: o.Command, ObservedAt: at, Source: cache.SourceCollected, Digest: o.Digest()}
		dim := cache.DimensionReceipt{Dimension: "member", Status: evidence.StatusComplete, Source: cmd.Source, ObservedAt: at, Commands: []cache.CommandReceipt{cmd}}
		receipt := cache.Receipt{Device: d, Stored: true, Source: cmd.Source, Dimensions: []cache.DimensionReceipt{dim}}
		m, err := store.AttestedMember(receipt, capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}})
		if err != nil {
			t.Fatal(err)
		}
		r := Round{Environment: "lab", Job: module + ".runtime", Collection: id, Scope: scope, At: at.Add(-time.Second), Finished: at.Add(time.Second), State: "completed"}
		if module == "swtele" {
			r.Ledger = "ledger-" + id
		}
		if err = db.Save(ctx, store.Collection{ID: id, Module: module, Started: r.At, Finished: r.Finished, Devices: []store.Member{m}}); err != nil {
			t.Fatal(err)
		}
		if err = r.Confirm(ctx, path); err != nil || r.State != "completed" || r.Members != 1 || len(r.Dimensions) != 1 {
			t.Fatalf("confirmation %+v %v", r, err)
		}
		return r
	}
}

func recordRound(t *testing.T, q Query, r Round) {
	t.Helper()
	l := q.Layout
	l.App = "netops"
	if err := Record(t.Context(), l.Paths(q.Environment).Jobs(), r); err != nil {
		t.Fatal(err)
	}
}

func TestRegularEvidenceSelection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, save := roundFixture(t, "fabric")
	local := q.Profile.Collect.Modules[q.Module].Schedule
	scope := string(ScheduleScope("lab", q.Module, local))
	recordRound(t, q, save("one", 10))
	recordRound(t, q, save("two", 5))
	save("manual", 3)
	for _, job := range []string{"fabric.runtime", "fabric.fast"} {
		recordRound(t, q, Round{Environment: "lab", Job: job, At: q.Now.Add(-time.Minute), State: "failed", Scope: scope})
	}
	pair, gaps, _ := scheduled(ctx, q, true)
	if !pair.Scheduled || pair.Before != "one" || pair.After != "two" || !slices.Contains(gaps, "last_round_incomplete") || !slices.Contains(gaps, "incomplete_fast") {
		t.Fatal(pair.Before, pair.After, gaps)
	}
	restricted := operator.Operation{}.WithDeviceAuthorization(ctx, func(string, device.Device) bool { return false })
	if p, g, _ := scheduled(restricted, q, true); p.Scheduled || len(g) > 0 {
		t.Fatal("revealed restricted receipts", g)
	}
	local.All = false
	local.Select = []string{"site=other"}
	if p, g, _ := scheduled(ctx, q, true); p.Scheduled || !slices.Contains(g, "scope_changed") {
		t.Fatal("compared old scope", g)
	}
}

func regularEvidence(t *testing.T) (Query, func(job, id string, minutesAgo int)) {
	t.Helper()
	q, save := roundFixture(t, "fabric")
	return q, func(job, id string, minutesAgo int) {
		t.Helper()
		r := save(id, minutesAgo)
		if job != "" {
			r.Job = job
			recordRound(t, q, r)
		}
	}
}

func TestReadReviewRegularCadences(t *testing.T) {
	t.Parallel()
	q, save := regularEvidence(t)
	save("fabric.runtime", "r1", 10)
	save("fabric.fast", "f1", 8)
	save("fabric.runtime", "r2", 5)
	save("fabric.fast", "f2", 4)
	save("", "manual", 3)

	read := func(_ context.Context, choice Query) (Report, error) {
		if !choice.Review || !choice.Scheduled || choice.BeforeRound.Job != choice.AfterRound.Job {
			t.Fatalf("expected regular review pair, got %+v", choice)
		}
		item := Item{Identity: "leaf", Rule: "membership", Layer: "runtime", Dimensions: []string{"member"}}
		switch {
		case choice.AfterRound.Job == "fabric.runtime" && choice.Before == "r1" && choice.After == "r2":
			item.Status = "pass"
		case choice.AfterRound.Job == "fabric.fast" && choice.Before == "f1" && choice.After == "f2":
			item.Status = "fail"
		default:
			t.Fatalf("unexpected regular pair %+v", choice)
		}
		return Report{Before: choice.Before, After: choice.After, ObservedAt: choice.AfterRound.At.Add(time.Second),
			Checked: 1, Comparable: true, Items: []Item{item}}, nil
	}

	reports, rows, err := readReview(t.Context(), q, read)
	if err != nil || len(reports) != 2 || len(rows) != 1 || rows[0].Runtime.Status != "fail" || rows[0].After != "f2" {
		t.Fatal("latest regular observation", reports, rows, err)
	}
	actions := (ReviewPage{Items: rows}).actions("fabric", reviewOptions{}, false)
	if len(actions) != 1 || actions[0]["arguments"].(object)["after"] != "f2" {
		t.Fatal("same object in independent cadences lost its selected pair", actions)
	}

	reports, rows, err = readReview(t.Context(), q, func(ctx context.Context, choice Query) (Report, error) {
		r, err := read(ctx, choice)
		r.Items[0].ObservedAt = q.Now.Add(-5 * time.Minute)
		return r, err
	})
	if err != nil || len(rows) != 1 || rows[0].Runtime.Status != "not_verified" || rows[0].Change != "incomparable" ||
		!slices.Contains(rows[0].Runtime.Gaps, "conflicting_observations") {
		t.Fatal("contradictory observations", reports, rows, err)
	}
	if rows[0].Historical != "unknown" || rows[0].Before != "" || rows[0].After != "" || rows[0].canReplay ||
		len(reports) != 2 || reports[0].After == "" || reports[1].After == "" || reports[1].Comparable {
		t.Fatal("conflicting observations must keep both sources without picking a handoff", reports, rows)
	}

	scope := ScheduleScope(q.Environment, q.Module, q.Profile.Collect.Modules[q.Module].Schedule)
	failed := Round{Environment: q.Environment, Job: "fabric.runtime", At: q.Now.Add(-time.Minute), State: "failed", Scope: string(scope)}
	if err := Record(t.Context(), q.Layout.Paths(q.Environment).Jobs(), failed); err != nil {
		t.Fatal(err)
	}
	reports, rows, err = readReview(t.Context(), q, read)
	if err != nil || len(reports) != 2 || len(rows) != 1 || rows[0].Runtime.Status != "fail" || rows[0].After != "f2" {
		t.Fatal("runtime interruption masked fast failure", reports, rows, err)
	}
	gaps := make(map[string][]string)
	for _, report := range reports {
		gaps[report.Selection] = report.Gaps
	}
	if fast, ok := gaps["fabric.fast"]; !ok || len(fast) != 0 || !slices.Contains(gaps["fabric.runtime"], "last_round_incomplete") ||
		!slices.Contains(gaps["fabric.runtime"], "incomplete_runtime") {
		t.Fatal("cadence gaps", gaps)
	}
}

func TestReviewMissingBatchDoesNotMaskOtherCadence(t *testing.T) {
	t.Parallel()
	q, save := regularEvidence(t)
	save("fabric.fast", "fast1", 8)
	save("fabric.fast", "fast2", 4)
	// Only the runtime receipt remains after a historical rotation.
	scope := ScheduleScope(q.Environment, q.Module, q.Profile.Collect.Modules[q.Module].Schedule)
	r := Round{Environment: q.Environment, Job: "fabric.runtime", At: q.Now.Add(-time.Hour), Finished: q.Now.Add(-59 * time.Minute),
		State: "completed", Collection: "removed", Coverage: "missing", Scope: string(scope)}
	if err := Record(t.Context(), q.Layout.Paths(q.Environment).Jobs(), r); err != nil {
		t.Fatal(err)
	}
	reports, rows, err := readReview(t.Context(), q, func(_ context.Context, choice Query) (Report, error) {
		return Report{Before: choice.Before, After: choice.After, ObservedAt: choice.AfterRound.At, Checked: 1, Comparable: true,
			Items: []Item{{Identity: "leaf", Rule: "membership", Layer: "runtime", Status: "fail"}}}, nil
	})
	if err != nil || len(rows) != 1 || !rows[0].active() || len(reports) != 2 {
		t.Fatal("missing runtime batch masked fast failure", reports, rows, err)
	}
	for _, report := range reports {
		if slices.Contains(report.Gaps, "round_unavailable") != (report.Selection == "fabric.runtime") {
			t.Fatal("wrong source of missing evidence", report)
		}
	}
}

func TestReviewNewerCadenceNeedsObjectEvidence(t *testing.T) {
	t.Parallel()
	q, save := regularEvidence(t)
	save("fabric.runtime", "r1", 10)
	save("fabric.runtime", "r2", 8)
	save("fabric.fast", "f1", 6)
	save("fabric.fast", "f2", 4)
	for _, status := range []string{"pass", "fail"} {
		read := func(_ context.Context, c Query) (Report, error) {
			r := Report{Checked: 1, Comparable: true, Before: c.Before, After: c.After, ObservedAt: c.AfterRound.At.Add(time.Second)}
			if c.After == "r2" {
				r.Items = []Item{{Identity: "leaf", Rule: "membership", Layer: "runtime", Status: status, Dimensions: []string{"member"}}}
			}
			return r, nil
		}
		_, items, err := readReview(t.Context(), q, read)
		if err != nil || len(items) != 1 {
			t.Fatal("historical observation lost", items, err)
		}
		v := items[0]
		if v.Historical != status || v.Runtime.Status != "not_verified" || !slices.Contains(v.Runtime.Gaps, "newer_round_unmatched") || v.After != "r2" || v.active() || v.Change != "incomparable" {
			t.Fatal("unmatched later round changed history or implied current state", v)
		}
	}
}

func TestReviewUnrelatedCadenceKeepsVerdict(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	q := Query{Module: "fabric", AfterRound: Round{Scope: "a", Job: "fabric.runtime", Finished: at, Collection: "runtime"}}
	next := Round{Scope: "a", Job: "fabric.fast", At: at.Add(time.Minute), Collection: "fast", Dimensions: []string{"interface"}}
	for _, kind := range []string{"different_scope", "different_dimension", "overlap", "same_batch", "unknown_dimensions"} {
		r := next
		i := Item{Layer: "runtime", Dimensions: []string{"interface"}}
		switch kind {
		case "different_scope":
			r.Scope = "b"
		case "different_dimension":
			i.Dimensions = []string{"interface", "config"}
		case "overlap":
			r.At = at
		case "same_batch":
			r.Collection = "runtime"
		case "unknown_dimensions":
			i.Dimensions = nil
		}
		plan := schedulePlan{choices: []scheduleChoice{{query: Query{AfterRound: r}}}}
		v := ReviewItem{Runtime: Verdict{Status: "fail"}}
		plan.qualifyCurrent(q, i, &v)
		if !v.active() {
			t.Error("unrelated evidence obscured failure", kind)
		}
	}
}
