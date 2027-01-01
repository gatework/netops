package patrol

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
)

func eventSample(at time.Time, id string) Item {
	return Item{Module: "wireless", Rule: "radio", Status: "fail", Severity: "high", Change: "new", Impact: 1,
		ObservedAt: at, Evidence: []string{"sample"}, Correlation: &Correlation{
			Stable: id, Device: "private-device", Object: "private-ap", Site: "private-site", Endpoint: "private-mac", Uplink: "private-uplink",
			UplinkEvidence: []string{"forwarding", "port"}, Recorded: true, Previous: at.Add(-time.Hour),
		}}
}

func TestGroupBeforeFilteringAndPaging(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := Report{Module: "wireless", After: "round", Comparable: true, Items: []Item{
		eventSample(at, "private-1"), eventSample(at.Add(4*time.Minute), "private-2"), eventSample(at.Add(6*time.Minute), "private-3"),
	}}
	r.Items[0].Confirmation = "needs_verification"
	prepareEvents("lab", at.Add(time.Hour), &r)
	a, b, c := r.Items[0].Event, r.Items[1].Event, r.Items[2].Event
	if a.Priority != "P3" || b.Priority != "P1" || len(a.Related) != 4 || a.Related[0].Findings != 2 || len(c.Related) != 0 || !slices.Equal(a.Related[3].Evidence, []string{"forwarding", "port"}) {
		t.Fatalf("%+v %+v %+v", a, b, c)
	}
	opts := Options{Event: a.Related[0].Ref, Limit: 1}
	var p Page
	matches := include(&p, r, opts, nil)
	paged, err := p.paginate(t.Context(), opts, matches)
	if err != nil || !opts.valid("wireless") || paged.Total != 3 || paged.Matched != 2 || paged.Failures != 3 || paged.NeedsVerification != 1 || paged.Items[0].Event.Ref != b.Ref || paged.NextCursor == "" {
		t.Fatal(paged, err)
	}
	raw, err := json.Marshal(paged)
	if err != nil || strings.Contains(string(raw), "private-") {
		t.Fatal("leaked internal key", err)
	}
	opts.Cursor = paged.NextCursor
	opts.Event = b.Ref
	if _, err := p.paginate(t.Context(), opts, matches); err == nil {
		t.Fatal("cursor reused under a different event")
	}
	if (Options{Event: "e_invalid"}).valid("wireless") {
		t.Fatal("invalid event reference")
	}
}

func TestEventRecheck(t *testing.T) {
	t.Parallel()
	now := time.Now()
	projectEvent := func(env, rule, key string, gaps ...string) *Event {
		item := eventSample(now, key)
		item.Subject = "display only"
		item.Rule = rule
		item.Status = "pass"
		item.Change = "resolved"
		r := Report{Module: "wireless", Gaps: gaps, Comparable: true, Items: []Item{item}}
		prepareEvents(env, now, &r)
		return r.Items[0].Event
	}
	e := projectEvent("lab", "rule", "one")
	if !validEventRef(e.Ref) || e.State != "rule_passed" || e.Previous.IsZero() || e.Basis != "saved" {
		t.Fatal(e)
	}
	for _, gap := range []string{"partial_inventory", "future_evidence", "stale_evidence", "last_round_incomplete", "scope_changed"} {
		bad := projectEvent("lab", "rule", "one", gap)
		if bad.Ref != e.Ref || bad.State != "unverified" || !bad.Previous.IsZero() || bad.Priority != "P3" {
			t.Fatal(bad)
		}
	}
	if e.Ref == projectEvent("other", "rule", "one").Ref || e.Ref == projectEvent("lab", "other", "one").Ref || e.Ref == projectEvent("lab", "rule", "two").Ref || projectEvent("lab", "rule", "") != nil {
		t.Fatal("identity collision or display-derived event")
	}
}

func TestNoLinkToDeniedSource(t *testing.T) {
	t.Parallel()
	ctx := WithAccess(t.Context(), func(c context.Context, m string) (context.Context, bool) { return c, m == "wireless" })
	providers := []Provider{{Module: "swtele", Read: func(context.Context, Query) (Report, error) { t.Fatal("unauthorized source"); return Report{}, nil }},
		{Module: "wireless", Read: func(context.Context, Query) (Report, error) {
			return Report{Link: func(context.Context, map[string]Round, *Report) error { t.Fatal("unauthorized link"); return nil }}, nil
		}}}
	_, err := run(ctx, "netops", providers, bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}, Options{}, runMode{assistant: true, handoff: true})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPatrolEventContracts(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"netops", "wireless", "baseline", "fabric", "swtele", "bam", "firemon"} {
		want := module == "netops" || module == "wireless"
		op := operation(module, nil, "", true)
		if got := command(module, nil, bootstrap.Env{}).Flags().Lookup("event") != nil; got != want {
			t.Fatalf("%s event flag = %t", module, got)
		}
		for _, schema := range []object{op.InputSchema, op.OutputSchema} {
			doc, err := json.Marshal(schema)
			if err != nil || strings.Contains(string(doc), `"event":`) != want {
				t.Fatalf("%s event schema, want %t, err %v", module, want, err)
			}
		}
	}
}

func TestEventProjectionKeepsProviderSnapshotPrivate(t *testing.T) {
	t.Parallel()
	now := time.Now()
	q := Query{Environment: "lab", Module: "wireless", Before: "before", After: "after", Now: now}
	for _, handoff := range []bool{false, true} {
		original := Report{Comparable: true, Before: q.Before, After: q.After, Items: []Item{eventSample(now, "same")}}
		original.Link = func(_ context.Context, _ map[string]Round, report *Report) error {
			report.Items[0].Correlation.Uplink = "authorized-join"
			report.Items[0].Correlation.UplinkEvidence[0] = "authorized-observation"
			return nil
		}
		projection, err := inspect(t.Context(), func(context.Context, Query) (Report, error) {
			return original, nil
		}, q, handoff)
		if err != nil {
			t.Fatal(err)
		}
		if err := projection.Link(t.Context(), nil, &projection); err != nil {
			t.Fatal(err)
		}
		prepareEvents(q.Environment, now, &projection)
		if projection.Items[0].Event == nil || projection.Items[0].Correlation.Uplink != "authorized-join" {
			t.Fatal("lost event or authorized join")
		}
		if original.Items[0].Event != nil || original.Items[0].Correlation.Uplink != "private-uplink" || original.Items[0].Correlation.UplinkEvidence[0] != "forwarding" {
			t.Errorf("handoff=%t: per-request metadata retained in provider snapshot", handoff)
		}
	}
}
