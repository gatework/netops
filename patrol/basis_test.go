package patrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/operator"
)

func TestEmptySelectorsCannotSelectDefaults(t *testing.T) {
	t.Parallel()
	sources := []Provider{{"bam", func(context.Context, Query) (Report, error) {
		t.Fatal("explicit empty selector reached a reader")
		return Report{}, nil
	}}}
	cases := []ReviewCase{{Name: "dns", Sources: []string{"bam"}}}
	for _, tc := range []struct {
		target string
		args   []string
	}{
		{"patrol", []string{"--before", "", "--after", ""}},
		{"patrol", []string{"--module", " "}},
		{"patrol", []string{"--rule", ""}},
		{"patrol", []string{"--change="}},
		{"patrol", []string{"--focus", ""}},
		{"patrol", []string{"--event="}},
		{"patrol", []string{"--cursor", " "}},
		{"review", []string{"--case", ""}},
		{"review", []string{"--module", ""}},
		{"review", []string{"--subject-key", ""}},
		{"review", []string{"--basis", ""}},
		{"review", []string{"--cursor", ""}},
		{"review", []string{"--fabric", " "}},
		{"review", []string{"--case", "dns", "--pin", "bam=x,y"}},
		{"review", []string{"--case", "dns", "--pin", "bam= ,y," + strings.Repeat("a", 64)}},
	} {
		cmd := Overview(sources)
		if tc.target == "review" {
			cmd = ReviewOverview(sources, cases)
		}
		cmd.SetArgs(tc.args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("%s %q: %v", tc.target, tc.args, err)
		} else if slices.Contains(tc.args, "--pin") && !strings.Contains(err.Error(), "64位") {
			t.Errorf("missing guidance: %v", err)
		}
	}
	op := ReviewOperation(sources, cases)
	for _, tc := range []struct {
		args  object
		field string
	}{
		{object{"case": "dns", "module": "bam"}, "case"},
		{object{"case": "dns", "pins": []string{"bam=a,b"}}, "pins"},
		{object{"before": "a", "after": "b"}, "module"},
		{object{"basis": strings.Repeat("z", 69)}, "basis"},
	} {
		_, err := op.Invoke(t.Context(), tc.args)
		if issue := operator.ErrorIssue(err); issue.Field != tc.field || issue.Reason != "constraint" {
			t.Errorf("%q issue=%+v", tc.field, issue)
		}
	}
	props := op.InputSchema["properties"].(object)
	if props["pins"].(object)["description"] != pinHelp || props["case"].(object)["description"] != caseHelp {
		t.Fatal("missing pin and case guidance")
	}
}

func TestDynamicConditionsReplay(t *testing.T) {
	t.Parallel()
	layout := handoffLayout(t)
	for _, module := range []string{"bam", "firemon"} {
		t.Run(module, func(t *testing.T) {
			t.Parallel()
			watch := "original-domain-private-value"
			ctx := handoffCaller(t, "alice", module)
			at := time.Now().UTC().Add(-time.Minute)
			read := func(_ context.Context, q Query) (Report, error) {
				item := Item{Identity: "object", Subject: "visible", Rule: "condition", Severity: "high", Layer: "configuration", Status: "fail", Change: "new", DecisionInputs: watch, DecisionMode: "current_conditions"}
				if module == "firemon" {
					item.EvaluatedAt = q.EvaluationTime()
				}
				if watch != "original-domain-private-value" {
					item.Status = "pass"
					item.Change = "resolved"
				}
				return Report{Before: q.Before, After: q.After, Comparable: true, ObservedAt: at, Checked: 1, Items: []Item{item}}, nil
			}
			sources := []Provider{{module, read}}
			cases := []ReviewCase{{Name: "dns", Sources: []string{module}}}
			opts := Options{Module: module, Before: "a", After: "b"}
			page, err := run(ctx, "netops", sources, layout, opts, runMode{assistant: true, handoff: true})
			if err != nil {
				t.Fatal(err)
			}
			d := page.document(ctx, "netops", true)
			raw, err := json.Marshal(d)
			if err != nil || bytes.Contains(raw, []byte(watch)) {
				t.Fatal("criteria leaked")
			}
			action := d["next_actions"].([]object)[0]["arguments"].(object)
			tok := action["basis"].(string)
			key := action["subject_key"].(string)
			expected, ok := parseBasis(module, tok)
			if !ok || (module == "firemon" && !expected.Equal(page.AsOf)) {
				t.Fatal("wrong rule clock", tok)
			}
			replay := replayReview(ctx, t, sources, "netops", action, layout)
			if replay.CurrentFailures != 1 || replay.Items[0].Basis != tok || replay.Items[0].DecisionMode != "matched_conditions" || !replay.Items[0].EvaluatedAt.Equal(expected) || replay.Items[0].Service.Status != "not_verified" {
				t.Fatal(replay)
			}
			pin := module + "=a,b," + key
			byCase := func(raw string) ReviewPage {
				t.Helper()
				p, err := review(ctx, "netops", sources, cases, layout, reviewOptions{Case: "dns", Pins: []string{raw}}, true)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			if p := byCase(pin + "," + tok); p.Matched != 1 || p.Items[0].Basis != tok {
				t.Fatal(p)
			}
			watch = "new-private-value"
			for _, p := range []ReviewPage{replayReview(ctx, t, sources, "netops", action, layout), byCase(pin + "," + tok)} {
				if p.Matched != 0 || p.status() != "partial" || !slices.Contains(p.Reports[0].Gaps, "review_basis_changed") {
					t.Fatal("mutated result", p)
				}
			}
			if p := byCase(pin); p.Matched != 1 || p.Items[0].DecisionMode != "current_conditions" || p.Items[0].Change != "resolved" || p.Items[0].Service.Status != "not_verified" {
				t.Fatal("legacy re-evaluation", p)
			}
			if _, err := review(ctx, "netops", sources, cases, layout, reviewOptions{Case: "dns", Pins: []string{pin + ",junk"}}, true); !errors.Is(err, operator.ErrArguments) {
				t.Fatal("invalid basis accepted", err)
			}
			anon := WithAccess(t.Context(), func(c context.Context, _ string) (context.Context, bool) { return c, true })
			p, err := review(anon, "netops", sources, nil, layout, reviewOptions{Options: opts}, true)
			if err != nil || len(p.Items) != 1 || p.Items[0].Basis != "" || p.Items[0].canReplay {
				t.Fatal("unkeyed review exported private criteria", p, err)
			}
		})
	}
}

func TestHandoffIndexesSkipIneligibleRows(t *testing.T) {
	t.Parallel()
	p := Page{Environment: "lab", Reports: []Report{{Module: "swtele", Before: "a", After: "b", newer: []Round{{Job: "fast", Dimensions: []string{"cpu"}}}}}}
	i := Item{Subject: "same", Module: "swtele", Rule: "cpu", Dimensions: []string{"cpu"}, Status: "fail"}
	p.Items = append(p.Items, i)
	i.reviewKey = strings.Repeat("a", 64)
	p.Items = append(p.Items, i, i)
	i.reviewKey = strings.Repeat("b", 64)
	p.Items = append(p.Items, i)
	d := p.document(t.Context(), "netops", false)
	links := d["result"].(Page).Handoffs
	want := []Handoff{{1, 0, "fixed"}, {3, 1, "fixed"}, {1, 2, "latest"}}
	if !slices.Equal(links, want) {
		t.Fatal(links)
	}
	for _, link := range links {
		args := d["next_actions"].([]object)[link.ActionIndex]["arguments"].(object)
		if args["subject_key"] != p.Items[link.ItemIndex].reviewKey {
			t.Fatal(link, args)
		}
	}
	var out strings.Builder
	p.renderFollowUp(&out, launcher{"netops", []string{"./local tool"}})
	if !strings.Contains(out.String(), "[2]") || !strings.Contains(out.String(), "'./local tool' review") {
		t.Fatal(out.String())
	}
	rows := ReviewPage{Items: []ReviewItem{{Module: "bam"}, {Module: "firemon", canReplay: true}}}
	doc := rows.document(t.Context(), "netops", reviewOptions{}, false)
	if got := doc["result"].(ReviewPage).Handoffs; !slices.Equal(got, []Handoff{{1, 0, "fixed"}}) {
		t.Fatal(got)
	}
	out.Reset()
	if err := rows.render(&out, "netops", reviewOptions{}); err != nil || !strings.Contains(out.String(), "[2]  firemon") || !strings.Contains(out.String(), "复核 [2]  netops review") {
		t.Fatal(err, out.String())
	}
}

func TestMixedCaseGuardsEachObjectIndependently(t *testing.T) {
	t.Parallel()
	layout := handoffLayout(t)
	ctx := WithAccess(handoffCaller(t, "alice", "bam"), func(c context.Context, _ string) (context.Context, bool) { return c, true })
	calls := map[string]int{}
	dnsExpectation := "ip-a"
	at := time.Now().UTC().Add(-time.Minute)
	read := func(_ context.Context, q Query) (Report, error) {
		calls[q.Module]++
		row := Item{Identity: "same", Rule: "watch", Subject: "visible", Severity: "high", Status: "fail", Layer: "configuration", Change: "new"}
		if q.Module == "firemon" {
			row.DecisionInputs = "allow"
			row.EvaluatedAt = q.EvaluationTime()
		} else {
			row.DecisionInputs = dnsExpectation
		}
		return Report{Before: q.Before, After: q.After, ObservedAt: at, Comparable: true, Checked: 1, Items: []Item{row}}, nil
	}
	sources := []Provider{{"bam", read}, {"firemon", read}}
	cases := []ReviewCase{{Name: "dns", Sources: []string{"bam", "firemon"}}}
	query := func(ctx context.Context, pins ...string) ReviewPage {
		t.Helper()
		page, err := review(ctx, "netops", sources, cases, layout, reviewOptions{Case: "dns", Pins: pins}, true)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	var pins []string
	var original []ReviewItem
	for _, src := range sources {
		scope := Options{Module: src.Module, Before: "a", After: "b"}
		page, err := review(ctx, "netops", sources, cases, layout, reviewOptions{Options: scope}, true)
		if err != nil || page.Matched != 1 || page.Items[0].Basis == "" {
			t.Fatal(page, err)
		}
		row := page.Items[0]
		pins = append(pins, src.Module+"=a,b,"+row.SubjectKey+","+row.Basis)
		original = append(original, row)
	}
	if p := query(ctx, pins...); p.CurrentFailures != 2 || p.Pending != 2 || len(p.Reports) != 2 {
		t.Fatal(p)
	}
	dnsExpectation = "ip-b"
	mixed := query(ctx, pins...)
	if mixed.status() != "partial" || mixed.Matched != 1 || mixed.CurrentFailures != 1 || mixed.Pending != 1 || mixed.Items[0].Module != "firemon" || !mixed.Items[0].EvaluatedAt.Equal(original[1].EvaluatedAt) || mixed.Items[0].Service.Status != "not_verified" {
		t.Fatal(mixed)
	}
	drift := mixed.Reports[0]
	if drift.RequestedSubjectKey != original[0].SubjectKey || drift.Comparable || !slices.Contains(drift.Gaps, "review_basis_changed") {
		t.Fatalf("drifting pin was not identified: %+v", drift)
	}
	var terminal strings.Builder
	if err := mixed.render(&terminal, "netops", reviewOptions{Case: "dns", Pins: pins}); err != nil || strings.Contains(terminal.String(), reselectHelp) || !strings.Contains(terminal.String(), original[0].SubjectKey) {
		t.Fatal("unsafe drift guidance", terminal.String(), err)
	}
	if p := query(ctx, strings.Replace(pins[1], "a,b,", "a,c,", 1)); p.Matched != 0 || !slices.Contains(p.Reports[0].Gaps, "review_basis_changed") {
		t.Fatal("substitute pair accepted", p)
	}
	clear(calls)
	limited := WithAccess(ctx, func(c context.Context, m string) (context.Context, bool) { return c, m == "firemon" })
	p := query(limited, pins...)
	if p.Matched != 1 || len(p.Reports) != 1 || p.Reports[0].Module != "firemon" || calls["bam"] != 0 || calls["firemon"] != 1 {
		t.Fatal("expanded scope", p, calls)
	}
}
