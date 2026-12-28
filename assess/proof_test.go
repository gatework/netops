package assess_test

import (
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/assess"
)

func TestEveryDependencyMustAdvance(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	a := assess.Observation{Rule: "load", DeviceKey: "a", Subject: "ports", Policy: "p", Status: "fail", ObservedAt: now.Add(-time.Hour)}
	for _, d := range []string{"mac", "neighbor", "channel"} {
		a.Evidence = append(a.Evidence, assess.Proof{Dimension: d, ObservationID: "a" + d, ObservedAt: a.ObservedAt, Quality: "complete"})
	}
	for _, tc := range []struct {
		name, want string
		edit       func(*assess.Observation)
	}{
		{"complete", "resolved", func(b *assess.Observation) { slices.Reverse(b.Evidence) }},
		{"missing", "incomparable", func(b *assess.Observation) { b.Evidence = b.Evidence[1:] }},
		{"old", "incomparable", func(b *assess.Observation) { b.Evidence[1].ObservedAt = a.ObservedAt }},
		{"reused", "incomparable", func(b *assess.Observation) { b.Evidence[1].ObservationID = a.Evidence[1].ObservationID }},
		{"stale", "incomparable", func(b *assess.Observation) { b.Evidence[1].ObservedAt = now.Add(-30 * time.Minute) }},
		{"future", "incomparable", func(b *assess.Observation) { b.Evidence[0].ObservedAt = now.Add(time.Second) }},
		{"partial", "incomparable", func(b *assess.Observation) { b.Evidence[0].Quality = "partial" }},
		{"duplicate", "incomparable", func(b *assess.Observation) { b.Evidence[1] = b.Evidence[0] }},
		{"other device", "incomparable", func(b *assess.Observation) { b.DeviceKey = "b" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := a
			b.Status = "pass"
			b.ObservedAt = now
			b.Evidence = slices.Clone(a.Evidence)
			for i := range b.Evidence {
				b.Evidence[i].ObservedAt = now
				b.Evidence[i].ObservationID = "b" + b.Evidence[i].Dimension
			}
			tc.edit(&b)
			got := assess.ComparePair(&a, &b).Current(now, 15*time.Minute)
			if got.State != tc.want {
				t.Fatalf("%+v", got)
			}
		})
	}
}
