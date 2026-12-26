package cache_test

import (
	"testing"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/evidence"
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
