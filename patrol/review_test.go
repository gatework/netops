package patrol

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/operator"
)

func TestReviewLayers(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	q := Query{Environment: "lab", Module: "example", Now: now}
	r := Report{Before: "a", After: "b", ObservedAt: now.Add(-time.Minute)}
	proof := Verification{Environment: "lab", Module: "example", Rule: "clock", ServiceScope: "client-A/ntp", Identity: "station", Execution: "e", Reference: "client", At: now.Add(-time.Second), ValidUntil: now.Add(time.Minute), Result: "pass"}
	item := Item{ServiceScope: "client-A/ntp", Identity: "station", Subject: "desk", Status: "pass", Layer: "configuration", Rule: "clock", Change: "resolved"}
	ctx := t.Context()
	row := project(ctx, q, r, item)
	if row.Configuration.Status != "pass" || row.Runtime.Status != "not_verified" || row.Service.Status != "not_verified" || len(row.Verify) == 0 {
		t.Fatal(row)
	}
	item.Verification = &proof
	if v := project(ctx, q, r, item); v.Service.Status != "pass" || len(v.Service.Evidence) != 2 || len(v.Verify) != 0 {
		t.Fatal(v)
	}
	proof.Result = "fail"
	if v := project(ctx, q, r, item); v.Service.Status != "fail" || !v.active() || v.Configuration.Status != "pass" {
		t.Fatal(v)
	}
	proof.Result = "pass"
	item.RemediatedAt = proof.At
	if v := project(ctx, q, r, item); v.Service.Status != "not_verified" {
		t.Fatal("verification predates or coincides with remediation", v)
	}
	item.RemediatedAt = time.Time{}
	for name, change := range map[string]func(*Verification){
		"other_module":      func(v *Verification) { v.Module = "wireless" },
		"other_region":      func(v *Verification) { v.Region = "west" },
		"other_rule":        func(v *Verification) { v.Rule = "ntp-policy" },
		"other_service":     func(v *Verification) { v.ServiceScope = "client-B/ntp" },
		"missing_result":    func(v *Verification) { v.Result = "" },
		"other_device":      func(v *Verification) { v.Identity = "other" },
		"other_environment": func(v *Verification) { v.Environment = "other" },
		"no_id":             func(v *Verification) { v.Execution = "" },
		"no_reference":      func(v *Verification) { v.Reference = "" },
		"prior":             func(v *Verification) { v.At = r.ObservedAt },
		"future":            func(v *Verification) { v.At = now.Add(time.Second) },
		"expired":           func(v *Verification) { v.ValidUntil = now },
	} {
		bad := proof
		change(&bad)
		item.Verification = &bad
		if v := project(ctx, q, r, item); v.Service.Status != "not_verified" || len(v.Verify) == 0 {
			t.Fatal(name, v)
		}
	}
	item.Unobserved = true
	if v := project(ctx, q, r, item); !v.ObservedAt.IsZero() || v.After != "" || len(v.Configuration.Evidence) != 0 {
		t.Fatal("borrowed unrelated evidence", v)
	}
	item = Item{Status: "fail", Layer: "runtime", Change: "persistent", Gaps: []string{"stale_evidence"}}
	if v := project(ctx, q, r, item); v.active() || v.Historical != "fail" || v.Change != "incomparable" {
		t.Fatal(v)
	}
}

func TestReviewAuthorizationAndReplay(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	l := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	sources := []Provider{
		{"denied", func(context.Context, Query) (Report, error) { t.Fatal("read outside access"); return Report{}, nil }},
		{"example", func(_ context.Context, q Query) (Report, error) {
			if !q.Review || !q.Assistant || q.Before != "p" || q.After != "q" {
				t.Fatalf("wrong request %+v", q)
			}
			return Report{Before: "p", After: "q", ObservedAt: now, Comparable: true, Items: []Item{
				{Identity: "private-a", Subject: "item-a", Rule: "r", Status: "fail", Layer: "runtime", Change: "new"},
				{Identity: "private-b", Subject: "item-b", Rule: "r", Status: "pass", Layer: "configuration"},
			}}, nil
		}},
	}
	ctx := WithAccess(t.Context(), func(c context.Context, m string) (context.Context, bool) { return c, m == "example" })
	opts := reviewOptions{Module: "example", Before: "p", After: "q", Limit: 1}
	p, err := review(ctx, "netops", sources, nil, l, opts, true)
	if err != nil || p.Pending != 2 || p.CurrentFailures != 1 || p.NextCursor == "" || p.Matched != 2 {
		t.Fatal(p, err)
	}
	data, err := json.Marshal(p.document(ctx, "netops", opts, false))
	if err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), "denied") {
		t.Fatal(string(data), err)
	}
	a := p.actions("netops", opts, false)[0]["arguments"].(object)
	if a["before"] != "p" || a["after"] != "q" || a["subject_key"] != p.Items[0].SubjectKey || a["module"] != "example" {
		t.Fatal(a)
	}
	opts.Cursor = p.NextCursor
	if next, err := review(ctx, "netops", sources, nil, l, opts, true); err != nil || len(next.Items) != 1 || next.Items[0].Subject != "item-b" {
		t.Fatal(next, err)
	}
	opts.Rule = "r"
	if _, err := review(ctx, "netops", sources, nil, l, opts, true); !errors.Is(err, operator.ErrArguments) {
		t.Fatal("changed query reused cursor", err)
	}
	opts.Cursor = ""
	opts.SubjectKey = p.Items[0].SubjectKey
	if only, err := review(ctx, "netops", sources, nil, l, opts, true); err != nil || only.Matched != 1 || len(only.actions("netops", opts, false)) != 0 {
		t.Fatal(only, err)
	}
	opts.Module = "denied"
	if _, err := review(ctx, "netops", sources, nil, l, opts, true); !errors.Is(err, operator.ErrDenied) {
		t.Fatal(err)
	}
}

func TestSkippedSlotIsNotAnAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	l := bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir()}}
	dir := l.Paths("lab").Jobs()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	job := "fabric.fast"
	local := &bootstrap.ModuleSchedule{Enabled: true, All: true}
	profile := &bootstrap.Environment{Name: "lab"}
	profile.Collect.Modules = map[string]bootstrap.CollectionDefaults{"fabric": {Schedule: local}}
	scope := ScheduleScope("lab", "fabric", local)
	now := time.Now().UTC()
	r := Round{Job: job, Environment: "lab", At: now.Add(-time.Hour), Scope: string(scope), State: "completed", Collection: "kept"}
	if err := Record(ctx, dir, r); err != nil {
		t.Fatal(err)
	}
	for _, why := range []string{"backoff", "publication_timeout", "publication_cancelled"} {
		if err := RecordSkip(ctx, dir, "lab", job, scope, SkippedSlot{At: now, Reason: why}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := LastSkip(ctx, dir, "lab", job, scope)
	if err != nil || s.At.IsZero() || s.Reason != "publication_cancelled" {
		t.Fatal(s, err)
	}
	if changed, err := LastSkip(ctx, dir, "lab", job, "new"); err != nil || !changed.At.IsZero() {
		t.Fatal(changed, err)
	}
	if got, err := LastReceipt(ctx, dir, "lab", job, scope); err != nil || got == nil || got.Collection != "kept" {
		t.Fatal(got, err)
	}
	q := Query{Environment: "lab", Module: "fabric", Profile: profile, Layout: l, Now: now, Review: true}
	if gaps := scheduledPairs(ctx, q).allGaps; !slices.Contains(gaps, "skipped_fast_publication_cancelled") {
		t.Fatal(gaps)
	}
	if err := RecordSkip(ctx, dir, "lab", job, scope, SkippedSlot{At: now, Reason: "completed"}); err == nil {
		t.Fatal("accepted an attempt")
	}
}

func TestCasePinsAreIndependent(t *testing.T) {
	t.Parallel()
	layout := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	now := time.Now().UTC().Add(-time.Hour)
	spec := []ReviewCase{{Name: "dns", Sources: []string{"dns", "other"}, Steps: []string{"check each view"}}}
	ctx := WithAccess(t.Context(), func(c context.Context, m string) (context.Context, bool) { return c, m == "dns" })
	calls := 0
	source := func(c context.Context, q Query) (Report, error) {
		calls++
		status := "pass"
		if q.After == "bad" {
			status = "fail"
		}
		i := Item{Identity: q.After, Subject: q.After, Rule: "dns", Layer: "configuration", Status: status}
		if !q.MatchesReview(c, i) {
			t.Error("pin failed to match", q.After)
		}
		return Report{Before: q.Before, After: q.After, ObservedAt: now, Checked: 1, Comparable: true, Items: []Item{i}}, nil
	}
	sources := []Provider{{"dns", source}, {"other", func(context.Context, Query) (Report, error) { t.Fatal("read omitted source"); return Report{}, nil }}}
	options := reviewOptions{Case: "dns"}
	for _, target := range []string{"good", "bad"} {
		key := subjectKey(ctx, Query{Module: "dns", Environment: "default", Assistant: true}, Item{Subject: target, Rule: "dns"})
		options.Pins = append(options.Pins, "dns=first,"+target+","+key)
	}
	p, err := review(ctx, "netops", sources, spec, layout, options, true)
	if err != nil || len(p.Reports) != 2 || p.Matched != 2 || p.CurrentFailures != 1 || p.Pending != 2 || calls != 2 {
		t.Fatal(err, p)
	}
	options.Pins = append(options.Pins, options.Pins[0])
	if _, err := review(ctx, "netops", sources, spec, layout, options, true); !errors.Is(err, operator.ErrArguments) || calls != 2 {
		t.Fatal("duplicate pin", err, calls)
	}
}

func TestReviewMissingCadenceAndPins(t *testing.T) {
	t.Parallel()
	q := Query{Module: "fabric", AfterRound: Round{Job: "fabric.runtime", Dimensions: []string{"a"}}, Before: "a", After: "b", Region: "west"}
	partial := reviewSource(q, &Report{After: "b"}, nil)
	if partial.Before != "" || partial.RequestedBefore != "a" || partial.RequestedAfter != "" || partial.Region != "west" || !slices.Contains(partial.Gaps, "before_not_verified") {
		t.Fatal(partial)
	}
	item := Item{Dimensions: []string{"a"}}
	if covers(q, item) {
		t.Fatal("missing first dimension")
	}
	q.BeforeRound.Dimensions = []string{"a"}
	if !covers(q, item) {
		t.Fatal("valid pair")
	}
}

func TestReviewPinnedSourceFailure(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("a", 64)
	q := Query{Environment: "lab", Module: "fabric", SubjectKey: key, Before: "old", After: "new"}
	var page ReviewPage
	read := func(context.Context, Query) (Report, error) {
		return Report{}, errors.New("storage error with private details")
	}
	err := readSource(t.Context(), &page, q, read, reviewOptions{Pins: []string{"fabric=old,new," + key}}, true)
	if err != nil || len(page.Reports) != 1 {
		t.Fatal(err, page)
	}
	r := page.Reports[0]
	if r.RequestedBefore != "old" || r.RequestedAfter != "new" || r.RequestedSubjectKey != key ||
		r.Before != "" || r.After != "" || !slices.Contains(r.Gaps, "source_unavailable") {
		t.Fatal(r)
	}
}

func TestReviewBindingIsExplicit(t *testing.T) {
	t.Parallel()
	for _, env := range []string{"", "lab"} {
		ops := Bind(nil, "sample", nil, env)
		if len(ops) != 1 || ops[0].ID != "sample.patrol" {
			t.Fatalf("implicit change to a patrol catalog: %v", ops)
		}
		for range 2 {
			ops = BindWithReview(ops, "sample", nil, env)
			if len(ops) != 2 || ops[1].ID != "sample.review" || ops[1].Effect != "read" {
				t.Fatalf("invalid review catalog: %v", ops)
			}
		}
	}
}
