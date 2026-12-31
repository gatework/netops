package patrol

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/operator"
)

func TestPrioritiesAndCursor(t *testing.T) {
	t.Parallel()
	rows := []Item{
		{Severity: "critical", Status: "fail", Impact: 1, Change: "new", Subject: "c"},
		{Severity: "high", Status: "fail", Impact: 9, Change: "new", Subject: "d"},
		{Severity: "critical", Status: "fail", Impact: 2, Change: "persistent", Subject: "b"},
		{Severity: "critical", Status: "fail", Impact: 2, Change: "worse", Subject: "a"},
	}
	p := Page{Environment: "lab"}
	opts := Options{Limit: 2}
	first, err := p.paginate(t.Context(), opts, rows)
	if err != nil || first.NextCursor == "" || first.Items[0].Subject != "a" || first.Items[1].Subject != "b" {
		t.Fatal(first, err)
	}
	opts.Cursor = first.NextCursor
	second, err := p.paginate(t.Context(), opts, rows)
	if err != nil || second.NextCursor != "" || second.Items[0].Subject != "c" || second.Items[1].Subject != "d" {
		t.Fatal(second, err)
	}
	opts.Changes = true
	if _, err = p.paginate(t.Context(), opts, rows); !errors.Is(err, operator.ErrArguments) {
		t.Fatal("changed selection reused cursor", err)
	}
	opts.Changes = false
	rows[0].Subject = "changed"
	if _, err = p.paginate(t.Context(), opts, rows); !errors.Is(err, operator.ErrArguments) {
		t.Fatal("changed evidence reused cursor", err)
	}
}

func TestAuthorizedScopeAndUnverifiedPair(t *testing.T) {
	t.Parallel()
	l := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	providers := []Provider{
		{Module: "swtele", Read: func(context.Context, Query) (Report, error) {
			return Report{After: "recent", Comparable: true, Items: []Item{{Status: "fail", Change: "new", Severity: "high"}}}, nil
		}},
		{Module: "fabric", Read: func(context.Context, Query) (Report, error) { t.Fatal("denied source was read"); return Report{}, nil }},
	}
	if _, err := run(t.Context(), "netops", providers, l, Options{}, runMode{assistant: true, handoff: true}); !errors.Is(err, operator.ErrDenied) {
		t.Fatal(err)
	}
	ctx := WithAccess(t.Context(), func(c context.Context, m string) (context.Context, bool) { return c, m == "swtele" })
	p, err := run(ctx, "netops", providers, l, Options{Changes: true}, runMode{assistant: true, handoff: true})
	if err != nil || len(p.Reports) != 1 || p.Reports[0].Comparable || p.status() != "partial" || p.Changes != 0 || p.Matched != 0 || p.Failures != 1 {
		t.Fatal(p, err)
	}
	var b strings.Builder
	if err := p.render(&b, Options{}, launcher{"netops", []string{"netops"}}); err != nil || strings.Contains(b.String(), "fabric") || !strings.Contains(b.String(), "证据缺口 1 个模块") {
		t.Fatal(b.String(), err)
	}
}

func TestBoundedReceiptsAndInterruptions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := Query{Layout: bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir()}}, Module: "fabric", Environment: "lab", Now: time.Now().UTC()}
	dir := q.Layout.Paths(q.Environment).Jobs()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	r := Round{Job: "fabric.runtime", Environment: "lab", Scope: "one", State: "running"}
	for i := range 35 {
		r.At = q.Now.Add(time.Duration(i-35) * time.Hour)
		if err := Record(ctx, dir, r); err != nil {
			t.Fatal(err)
		}
	}
	r.State = "failed"
	if err := Record(ctx, dir, r); err != nil {
		t.Fatal(err)
	}
	rows, err := rounds(ctx, dir, "lab", r.Job)
	if err != nil || len(rows) != 32 || rows[0].State != "failed" || rows[1].At.Equal(r.At) {
		t.Fatal(len(rows), err)
	}
	if _, g, _ := scheduled(ctx, q, true); !slices.Contains(g, "last_round_incomplete") {
		t.Fatal(g)
	}
	if err := os.WriteFile(roundPath(dir, r.Job), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, g, _ := scheduled(ctx, q, true); !slices.Contains(g, "invalid_receipt") {
		t.Fatal(g)
	}
}

func TestOptionsAndFilters(t *testing.T) {
	t.Parallel()
	for i, o := range []Options{{Before: "one"}, {Before: "a", After: "a"}, {Before: "b", After: "a"}, {Limit: 101}, {Region: "west"}, {FailuresOnly: true, Issues: true}} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			if o.valid("netops") {
				t.Errorf("accepted %+v", o)
			}
		})
	}
}

func TestPatrolChangeAndRule(t *testing.T) {
	t.Parallel()
	opts := Options{Change: []string{"new", "worse", "resolved"}, Rule: "port.errors"}
	if !opts.valid("swtele") {
		t.Fatal("valid filter rejected")
	}
	for _, state := range []string{"new", "worse", "resolved", "persistent", "incomparable", "improved"} {
		matching := Item{Change: state, Rule: opts.Rule}
		if opts.matches(matching) != slices.Contains(opts.Change, state) {
			t.Errorf("wrong result for %q", state)
		}
		matching.Rule = "port.errors.total"
		if opts.matches(matching) {
			t.Error("rule must match exactly")
		}
	}
	opts.Changes = true
	if opts.valid("swtele") {
		t.Error("conflicting change filters accepted")
	}
}

func TestFollowUpPinsScheduledBatchesAndHonorsBinding(t *testing.T) {
	t.Parallel()
	p := Page{
		Environment: "lab",
		Reports:     []Report{{Module: "baseline", Before: "earlier", After: "later"}},
		Items:       []Item{{Module: "baseline", DeviceKey: "device", Rule: "clock.timezone", PatrolRef: "pinned", Next: "baseline.findings"}},
	}
	var text strings.Builder
	p.renderNextAction(&text, Options{Environment: p.Environment}, launcher{"netops", []string{"netops"}})
	for _, part := range []string{"--before", "earlier", "--after", "later"} {
		if !strings.Contains(text.String(), part) {
			t.Error(text.String())
		}
	}
	for _, env := range []bool{false, true} {
		actions := p.nextActions(env)
		if len(actions) != 1 {
			t.Fatal(actions)
		}
		args, ok := actions[0]["arguments"].(object)
		if !ok || (args["environment"] == "lab") != env || args["collection_id"] != "later" || args["patrol_ref"] != "pinned" {
			t.Error(actions)
		}
	}
	p.Items[0].Next = "baseline.change.plan"
	if len(p.nextActions(true)) != 0 {
		t.Error("unexpected action")
	}
}

func TestFollowUpIncludesNonFirstPinnedObject(t *testing.T) {
	t.Parallel()
	p := Page{
		Environment: "lab",
		Reports:     []Report{{Module: "baseline", After: "batch", Source: "current_policy_replay", CheckCounts: map[string]int{"disabled": 1}}},
		Items: []Item{
			{Module: "baseline", Rule: "snmp.default_community", Reason: "masked_policy", Status: "fail", CheckStatus: "fail"},
			{Module: "baseline", Rule: "ntp.servers", Status: "fail", DeviceKey: "second", PatrolRef: "pinned-2", Next: "baseline.findings"},
			{Module: "baseline", Rule: "logging.hosts", Status: "fail", DeviceKey: "third", PatrolRef: "pinned-3", Next: "baseline.findings"},
		},
	}
	for _, detail := range []bool{false, true} {
		var b strings.Builder
		if err := p.render(&b, Options{Detail: detail}, launcher{"netops", []string{"netops"}}); err != nil {
			t.Fatal(err)
		}
		text := b.String()
		for _, part := range []string{"策略停用 1", "按当前策略重算", "核对原对象 [2]", "--collection-id", "batch", "pinned-2", "ntp.servers"} {
			if !strings.Contains(text, part) {
				t.Errorf("missing %q in %s", part, text)
			}
		}
		if strings.Contains(text, "pinned-3") != detail || strings.Contains(text, "baseline patrol") {
			t.Error(text)
		}
	}
}

func TestPatrolDetailsHiddenAlias(t *testing.T) {
	t.Parallel()
	cmd := Command("baseline", nil)
	if !cmd.Flags().Lookup("details").Hidden {
		t.Fatal("alias must be hidden")
	}
	if err := cmd.ParseFlags([]string{"--details"}); err != nil {
		t.Fatal(err)
	}
	if enabled, err := cmd.Flags().GetBool("detail"); !enabled || err != nil {
		t.Fatal(enabled, err)
	}
	props := operation("baseline", nil, "", false).InputSchema["properties"].(object)
	if props["details"] != nil || props["detail"] == nil {
		t.Fatal("alias changed API")
	}
}
