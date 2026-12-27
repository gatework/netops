package governance_test

import (
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/governance"
)

func TestGateRejectsMalformedPolicy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	normal := governance.ClassNormal
	for name, p := range map[string]governance.Policy{
		"misspelled approval class": {Approvals: map[governance.Class]int{"normla": 2}},
		"unknown limit":             {MaxDevices: map[governance.Class]int{"ordinary": 1}},
		"reversed freeze":           {Freezes: []governance.Freeze{{From: now.Add(time.Minute), To: now}}},
		"missing freeze end":        {Freezes: []governance.Freeze{{From: now}}},
		"empty window":              {Windows: []governance.Window{{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := governance.Gate(p, governance.Request{Class: normal, Devices: 1, Now: now})
			if d.Allowed || !slices.Contains(d.Refusals, governance.ReasonInvalidPolicy) {
				t.Fatal(d)
			}
		})
	}
}

func TestGateRejectsUnboundApproval(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	p := governance.Policy{Approvals: map[governance.Class]int{governance.ClassNormal: 1}}
	for _, digest := range []evidence.Digest{"", "truncated", evidence.DigestString("plan")} {
		r := governance.Request{Class: governance.ClassNormal, Author: "alice", Now: now, Plan: digest,
			Approvals: []governance.Approval{{By: "bob", Plan: digest, At: now}}}
		if d := governance.Gate(p, r); d.Allowed != digest.Valid() || !digest.Valid() && len(d.Approvers) != 0 {
			t.Errorf("valid=%t: %+v", digest.Valid(), d)
		}
	}
}

func TestGateNeedsAClockToCheckFreeze(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	p := governance.Policy{Freezes: []governance.Freeze{{From: now, To: now.Add(time.Hour)}}}
	if d := governance.Gate(p, governance.Request{Class: governance.ClassNormal}); d.Allowed {
		t.Fatal("zero time bypassed freeze")
	}
}

func TestWindowDaySpelling(t *testing.T) {
	t.Parallel()
	for _, day := range []string{"Saturdax", "Monsoon", "Fri_", "Tuesday!", "Sun,Thurzzz"} {
		if _, err := governance.ParseWindow(day+" 00:00-01:00", nil); err == nil {
			t.Errorf("invalid day accepted: %q", day)
		}
	}
	for _, day := range []string{"Sat", "SATURDAY", "Sunday,Mon"} {
		if _, err := governance.ParseWindow(day+" 00:00-01:00", nil); err != nil {
			t.Error(err)
		}
	}
}
