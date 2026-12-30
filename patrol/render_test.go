package patrol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVerificationAndReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, module, prefix string }{
		{"overview", "netops", "'./suite lab' wireless"},
		{"native", "wireless", "'./suite lab'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := Options{FailuresOnly: true, Rule: "idle"}
			item := Item{Rule: "idle", Status: "fail", Change: "incomparable", Severity: "high", Confirmation: "needs_verification",
				NextAction: &NextAction{Operation: "wireless.ap.peers", Purpose: "核实主备", Route: []string{"inspect", "ap", "peers"}, Arguments: map[string]string{"collection_id": "day-1", "device_key": "ac1", "ap_key": "ap4"}}}
			p := Page{Environment: "lab"}
			p.Items = include(&p, Report{Module: "wireless", Items: []Item{item, {Rule: "other", Status: "fail", Confirmation: "needs_verification"}},
				Gaps: []string{"partial_inventory"}, ObservationCoverage: &Coverage{Selected: 10, Members: 1, Unit: "台 AC", Latest: &Attempt{Members: 1}, Reference: &Reference{ID: "historical", Members: 10, Objects: 818, Observations: 904, Unit: "AP"}}}, opts, nil)
			if p.Failures != 2 || p.NeedsVerification != 2 || p.Unknown != 0 || p.status() != "partial" || len(p.Items) != 1 {
				t.Fatal(p)
			}
			raw, err := json.Marshal(p.document(t.Context(), tc.module, true))
			if err != nil || strings.Contains(string(raw), "inspect") || strings.Contains(string(raw), `"arguments":{"ap_key":"ap4","collection_id":"day-1","device_key":"ac1","environment"`) {
				t.Fatal(string(raw), err)
			}
			var b strings.Builder
			if err := p.render(&b, opts, launcher{tc.module, []string{"./suite lab"}}); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"影响待核实 2", "1/10 台 AC", "10/10 台 AC", "归并 86", tc.prefix + " inspect ap peers --ap-key ap4 --collection-id day-1 --device-key ac1 --environment lab"} {
				if !strings.Contains(b.String(), want) {
					t.Fatalf("missing %s in %s", want, b.String())
				}
			}
		})
	}
}

func TestPatrolContinuationUsesResolvedEnvironment(t *testing.T) {
	t.Parallel()
	o := Options{Module: "fabric", Region: "west", Before: "a", After: "b", FailuresOnly: true,
		Rule: "rule", Change: []string{"new", "worse"}, Detail: true, Limit: 1}
	p := Page{Environment: "lab"}
	items := []Item{{Subject: "a"}, {Subject: "b"}}
	first, err := p.paginate(t.Context(), o, items)
	if err != nil || first.NextCursor == "" {
		t.Fatal(first, err)
	}
	var b strings.Builder
	if err := first.render(&b, o, launcher{"netops", []string{"./suite test"}}); err != nil {
		t.Fatal(err)
	}
	want := "下一页  './suite test' patrol --environment lab --module fabric --fabric west --before a --after b --failures-only --rule rule --change new,worse --detail --limit 1 --cursor " + first.NextCursor
	if !strings.Contains(b.String(), want) {
		t.Fatal(b.String())
	}
	o.Environment = "lab"
	o.Cursor = first.NextCursor
	last, err := p.paginate(t.Context(), o, items)
	if err != nil || last.NextCursor != "" || last.Items[0].Subject != "b" {
		t.Fatal(last, err)
	}
	p.Environment = "other"
	if _, err := p.paginate(t.Context(), o, items); err == nil {
		t.Fatal("changed environment reused cursor")
	}
}

// A mixed page must preserve pinned baseline checks and wireless follow-ups
// while keeping environment selection outside the managed payload.
func TestMixedFollowUpsKeepPinnedEvidence(t *testing.T) {
	t.Parallel()
	p := Page{Environment: "lab", Reports: []Report{
		{Module: "baseline", After: "saved", Coverage: map[string]int{"private_count": 5}},
		{Module: "wireless", ObservationCoverage: &Coverage{Selected: 2, Members: 1, NextAction: &NextAction{Operation: "wireless.coverage", Arguments: map[string]string{"environment": "wrong"}}}},
	}, Items: []Item{{Module: "baseline", Rule: "ntp.servers", DeviceKey: "key", PatrolRef: "check", Next: "baseline.findings"}}}
	for _, managed := range []bool{true, false} {
		d := p.document(t.Context(), "netops", managed)
		b, err := json.Marshal(d["next_actions"])
		if err != nil {
			t.Fatal(err)
		}
		var actions []struct {
			Operation string
			Arguments map[string]string
		}
		if err := json.Unmarshal(b, &actions); err != nil || len(actions) != 2 || actions[0].Arguments["collection_id"] != "saved" || actions[1].Operation != "wireless.coverage" {
			t.Fatalf("combined operations: %s", b)
		}
		for _, a := range actions {
			if env, ok := a.Arguments["environment"]; ok == managed || ok && env != "lab" {
				t.Fatal(string(b))
			}
		}
		body, err := json.Marshal(d)
		if err != nil || strings.Contains(string(body), "private_count") || !strings.Contains(string(body), `"selected":2`) {
			t.Fatal(string(body))
		}
	}
}
