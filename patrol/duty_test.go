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

func TestFocusBindsScopeAndCursor(t *testing.T) {
	t.Parallel()
	layout := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	source := Provider{"wireless", func(_ context.Context, q Query) (Report, error) {
		if q.Focus != "ap" {
			t.Errorf("focus dropped: %v", q.Focus)
		}
		return Report{After: "test", Checked: 1, Items: []Item{
			{Subject: "ap1", Topics: []string{"ap"}, Status: "fail", Confirmation: "needs_verification", Assessment: &History{Kind: "suspected_offline", Samples: 2}, HistoryDeviceKey: "private-controller", HistoryObjectKey: "private-object"},
			{Subject: "ap2", Topics: []string{"ap"}, Status: "fail"},
			{Subject: "other", Topics: []string{"redundancy"}, Status: "fail"},
		}}, nil
	}}
	o := Options{Module: "wireless", Focus: "ap", Limit: 1}
	p, err := run(t.Context(), "netops", []Provider{source}, layout, o, runMode{})
	if err != nil || p.Failures != 3 || p.NeedsVerification != 1 || p.Matched != 2 || len(p.Items) != 1 || p.NextCursor == "" {
		t.Fatal(p, err)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "private-") || !strings.Contains(string(data), "suspected_offline") {
		t.Fatal(string(data), err)
	}
	var b strings.Builder
	if err := p.render(&b, o, launcher{"netops", []string{"netops"}}); err != nil || !strings.Contains(b.String(), "--module wireless --focus ap --limit 1 --cursor ") {
		t.Fatal(b.String(), err)
	}
	o.Cursor = p.NextCursor
	second, err := run(t.Context(), "netops", []Provider{source}, layout, o, runMode{})
	if err != nil || second.NextCursor != "" || len(second.Items) != 1 || second.Items[0].Subject == p.Items[0].Subject {
		t.Fatal(second, err)
	}
	o.Focus = "redundancy"
	if _, err := p.paginate(t.Context(), o, second.Items); err == nil {
		t.Fatal("cross-focus continuation")
	}
	for _, bad := range []Options{{Focus: "ap"}, {Module: "fabric", Focus: "ap"}, {Module: "wireless", Focus: "all"}} {
		if bad.valid("netops") || bad.valid("fabric") {
			t.Fatal(bad)
		}
	}
}

func TestDutyHeadAndDrillDown(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	act := func(k string) *NextAction {
		return &NextAction{Operation: "wireless." + k, Route: []string{k}, Purpose: "查看", Arguments: map[string]string{}}
	}
	c := &Coverage{Unit: "台 AC", Selected: 10, Members: 1, Latest: &Attempt{Members: 1, At: at}, NextAction: act("coverage"), Reference: &Reference{ID: "past", Members: 10, Observations: 904, Objects: 818, First: at, Last: at, Unit: "AP", Checks: []CheckSummary{{Title: "AP 未运行", Count: 34, Severity: "high", NextAction: act("history")}}}}
	r := Report{Module: "wireless", Checked: 1, After: "now", Gaps: []string{"stale_evidence", "partial_inventory", "regular_pair_unverified"}, NextAction: act("controller"), ObservationCoverage: c, Items: []Item{{Status: "fail", Severity: "high", Subject: "AC1", Confirmation: "needs_verification", NextAction: act("item"), Assessment: &History{Kind: "suspected_offline", Samples: 2}}}}
	p := Page{Environment: "lab"}
	p.Items = include(&p, r, Options{}, nil)
	p.Matched = len(p.Items)
	text := func(o Options) string {
		var b strings.Builder
		if err := p.render(&b, o, launcher{"netops", []string{"netops"}}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	head := text(Options{})
	if strings.Count(head, "\n") > 15 || strings.Count(head, "netops wireless ") != 1 {
		t.Fatal(head)
	}
	for _, v := range []string{"已过期", "疑似离线", "1/10 台 AC", "历史待核实", "34 条", "netops wireless coverage --environment lab", "不能判断新增或恢复"} {
		if !strings.Contains(head, v) {
			t.Fatal(v, head)
		}
	}
	detail := text(Options{Detail: true})
	for _, name := range []string{"coverage", "history", "item", "controller"} {
		if !strings.Contains(detail, "netops wireless "+name) {
			t.Fatal(name, detail)
		}
	}
	_, actions := p.bindActions(true)
	if len(actions) != 4 || slices.ContainsFunc(actions, func(a *NextAction) bool { return a.Arguments["environment"] != "" }) {
		t.Fatal(actions)
	}
	p.Items, p.Matched = nil, 0
	if got := text(Options{Changes: true}); !strings.Contains(got, "不能判断新增或恢复") || strings.Contains(got, "没有命中") {
		t.Fatal(got)
	}
}

func TestDutyUnavailableInventory(t *testing.T) {
	t.Parallel()
	p := Page{Environment: "lab", Reports: []Report{{Module: "wireless", Gaps: []string{"inventory_unavailable", "regular_pair_unverified"}}}}
	for _, o := range []Options{{}, {Changes: true}} {
		var b strings.Builder
		if err := p.render(&b, o, launcher{"wireless", []string{"wireless"}}); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"不能判断健康", "证据缺口", "本地清单不可用", "下一步", "控制器清单"} {
			if !strings.Contains(b.String(), text) {
				t.Fatal(b.String())
			}
		}
		if strings.Contains(b.String(), "不能判断新增或恢复") != o.Changes || strings.Contains(b.String(), "没有命中") {
			t.Fatal(b.String())
		}
	}
}
