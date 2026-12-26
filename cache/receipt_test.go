package cache_test

import (
	"net/netip"
	"testing"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
)

func TestDimensionMatchesCommand(t *testing.T) {
	t.Parallel()
	command := cache.CommandReceipt{Command: "read", Source: cache.SourceReused, ObservedAt: now, Digest: evidence.DigestString("sample")}
	dim := cache.DimensionReceipt{Status: evidence.StatusPartial, Source: command.Source, ObservedAt: now.In(time.FixedZone("offset", 3600)), Commands: []cache.CommandReceipt{command}}
	if !dim.MatchesCommand("read") || dim.MatchesCommand("another") {
		t.Fatal("mismatched command identity")
	}
	for _, change := range []func(*cache.DimensionReceipt){
		func(d *cache.DimensionReceipt) { d.ObservedAt = d.ObservedAt.Add(time.Nanosecond) },
		func(d *cache.DimensionReceipt) { d.Source = cache.SourceCollected },
		func(d *cache.DimensionReceipt) { d.Commands = nil },
		func(d *cache.DimensionReceipt) { d.Commands = []cache.CommandReceipt{command, command} },
		func(d *cache.DimensionReceipt) { d.Commands[0].Digest = "invalid" },
		func(d *cache.DimensionReceipt) { d.Source = cache.SourceUnavailable; d.Commands[0].Source = d.Source },
	} {
		candidate := dim
		candidate.Commands = []cache.CommandReceipt{command}
		change(&candidate)
		if candidate.MatchesCommand("read") {
			t.Fatalf("matched inconsistent proof %+v", candidate)
		}
	}
}

func TestApplyAttemptKeepsHistoricalEvidence(t *testing.T) {
	t.Parallel()
	d := device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}
	old := cache.CommandReceipt{Source: cache.SourceFallback, Command: "read", Digest: evidence.DigestString("previous"), ObservedAt: now.Add(-time.Hour)}
	selected := cache.Receipt{Device: d, Source: old.Source, Dimensions: []cache.DimensionReceipt{{Dimension: "dim", Status: evidence.StatusComplete, Source: old.Source, ObservedAt: old.ObservedAt, Commands: []cache.CommandReceipt{old}}}}
	failed := cache.CommandReceipt{Source: cache.SourceCollected, Command: "read", Digest: evidence.DigestString("failed"), ObservedAt: now, Failure: failure.CodeTimeout}
	attempt := cache.Receipt{Device: d, Source: failed.Source, Dimensions: []cache.DimensionReceipt{{Dimension: "dim", Status: evidence.StatusFailed, Source: failed.Source, Commands: []cache.CommandReceipt{failed}}}}
	other := selected
	other.ApplyAttempt(attempt)
	if selected.Dimensions[0].Commands[0] != old || other.Dimensions[0].Commands[0] != old {
		t.Fatal("failed attempt replaced selected historical evidence")
	}
}

func TestApplyAttemptIsolatesDeviceAndCommand(t *testing.T) {
	t.Parallel()
	d := device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1"), Labels: map[string]string{"view": "a"}}
	old := cache.CommandReceipt{Source: cache.SourceReused, Command: "shared", Digest: evidence.DigestString("same"), ObservedAt: now}
	r := cache.Receipt{Device: d, Source: old.Source, Dimensions: []cache.DimensionReceipt{{Dimension: "dim", Status: evidence.StatusComplete, Source: old.Source, ObservedAt: now, Commands: []cache.CommandReceipt{old}}}}
	attempt := r.Clone()
	attempt.Device.Labels["view"] = "b"
	attempt.Source = cache.SourceCollected
	attempt.Dimensions[0].Source = cache.SourceCollected
	attempt.Dimensions[0].Commands[0].Source = cache.SourceCollected
	n := r
	n.ApplyAttempt(attempt)
	if n.Dimensions[0].Source != cache.SourceReused {
		t.Fatal("foreign view changed source")
	}
	attempt.Device.Labels["view"] = "a"
	n.ApplyAttempt(attempt)
	if n.Dimensions[0].Source != cache.SourceCollected || r.Dimensions[0].Source != cache.SourceReused {
		t.Fatal("shared command not isolated")
	}
	n.Dimensions[0].Commands[0].Command = "mutated"
	if attempt.Dimensions[0].Commands[0].Command != "shared" {
		t.Fatal("attempt commands alias merged receipt")
	}
}
