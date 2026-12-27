package assess_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/gatework/netops/v2/assess"
)

func TestCompare(t *testing.T) {
	t.Parallel()
	a := assess.Observation{DeviceKey: "leaf", Rule: "nac", Subject: "port/1", Policy: "p", Status: "fail", ObservedAt: time.Unix(1, 0)}
	b := a
	b.ObservedAt = b.ObservedAt.Add(time.Second)
	first := []assess.Observation{a}
	check := func(state string, n int, after ...assess.Observation) {
		t.Helper()
		got := assess.Compare(first, after)
		if len(got) != n {
			t.Fatalf("%s: %v", state, got)
		}
		for _, v := range got {
			if v.State != state {
				t.Fatalf("want %s, got %#v", state, v)
			}
		}
	}
	check("persistent", 1, b)
	check("incomparable", 1, b, b)
	check("incomparable", 1)
	for _, state := range []string{"unsupported", "disabled", "waived", "partial", "not_requested"} {
		b.Status = state
		check("incomparable", 1, b)
	}
	b.Status = "pass"
	check("resolved", 1, b)
	b.Policy = "other"
	check("incomparable", 1, b)
	b.Policy = "p"
	b.DeviceKey = "replacement"
	check("incomparable", 2, b)
	b.DeviceKey = "leaf"
	b.Subject = "port/2"
	check("incomparable", 2, b)
	b.Subject = a.Subject
	first[0].Status = "pass"
	check("", 0, b)
	b.Status = "fail"
	check("new", 1, b)
	b.ObservedAt = a.ObservedAt
	check("incomparable", 1, b)
}

func TestObjectKey(t *testing.T) {
	t.Parallel()
	s := assess.NewSubject("device", "display name")
	if s.ObjectKey("device") != "device" {
		t.Fatal(s)
	}
	child := s.Child("interface", "Ethernet1/1").Child("vlan", "1")
	var decoded assess.Subject
	if err := decoded.UnmarshalText([]byte(child.ObjectKey("device"))); err != nil || decoded.Parts()[0].Key != "Ethernet1/1" || decoded.Key() != "1" {
		t.Fatal(decoded, err)
	}
}

func BenchmarkCompare(b *testing.B) {
	const size = 10000
	before := make([]assess.Observation, size)
	after := make([]assess.Observation, size)
	for i := range before {
		before[i] = assess.Observation{DeviceKey: "edge", Rule: "access", Subject: strconv.Itoa(i), Status: "fail", Policy: "revision-a", ObservedAt: time.Unix(1000, 0)}
		after[i] = before[i]
		after[i].Status = "pass"
		after[i].ObservedAt = time.Unix(2000, 0)
	}
	b.ReportAllocs()
	for b.Loop() {
		if n := len(assess.Compare(before, after)); n != size {
			b.Fatalf("compared %d of %d", n, size)
		}
	}
}

func TestCompareSecondaryClock(t *testing.T) {
	t.Parallel()
	base := time.Unix(900, 0)
	before := assess.Observation{DeviceKey: "leaf", Rule: "joint", Subject: "vpc", Policy: "v1", Status: "fail", ObservedAt: base, SupportingAt: base}
	after := before
	after.Status = "pass"
	after.ObservedAt = base.Add(time.Minute)
	for _, at := range []time.Time{{}, base.Add(-time.Minute), base, base.Add(time.Minute)} {
		after.SupportingAt = at
		got := assess.ComparePair(&before, &after)
		if at.After(base) && got.State != "resolved" || !at.After(base) && (got.State != "incomparable" || got.Reason != "support_not_newer") {
			t.Fatal(got)
		}
	}
}

func TestHistoricalAndCurrentResolution(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000000, 0)
	start := now.Add(-72 * time.Hour)
	before := assess.Observation{DeviceKey: "leaf", Rule: "joint", Subject: "test", Policy: "v1", Status: "fail", ObservedAt: start, SupportingAt: start}
	for _, tc := range []struct {
		primary, secondary time.Time
		reason             string
	}{
		{now, now.Add(-15 * time.Minute), ""},
		{start.Add(time.Minute), now, "stale_evidence"},
		{now, now.Add(-16 * time.Minute), "stale_evidence"},
		{now.Add(time.Second), now, "future_evidence"},
		{now, now.Add(time.Second), "future_evidence"},
	} {
		after := before
		after.Status, after.ObservedAt, after.SupportingAt = "pass", tc.primary, tc.secondary
		history := assess.ComparePair(&before, &after)
		current := history.Current(now, 15*time.Minute)
		if history.State != "resolved" || current.Reason != tc.reason || (current.State == "resolved") != (tc.reason == "") {
			t.Fatal(history, current)
		}
		if history.Current(now, 0).State == "resolved" {
			t.Fatal("unbounded closure")
		}
	}
}
