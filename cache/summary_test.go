package cache_test

import (
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/evidence"
)

func TestSummaryUsesEverySuccessfulProof(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	newer := cache.CommandReceipt{Command: "one", Source: cache.SourceCollected, Digest: evidence.DigestString("one"), ObservedAt: now, Identity: cache.IdentityMatched, CollectionID: "a"}
	older := cache.CommandReceipt{Command: "two", Source: cache.SourceReused, Digest: evidence.DigestString("two"), ObservedAt: now.Add(-time.Minute), Identity: cache.IdentityMatched, CollectionID: "b"}
	for _, commands := range [][]cache.CommandReceipt{{newer, older}, {older, newer}} {
		d := cache.SummarizeCommands("both", commands)
		if d.Source != cache.SourceCollected || !d.Status.Complete() || d.Identity != cache.IdentityMatched || !d.ObservedAt.Equal(older.ObservedAt) {
			t.Fatalf("did not retain oldest timestamp: %+v", d)
		}
		r := cache.Receipt{Identity: d.Identity, Dimensions: []cache.DimensionReceipt{d}}
		if _, err := cache.AlignCommands(r, commands); err != nil {
			t.Fatal(err)
		}
		r.Dimensions[0].ObservedAt = newer.ObservedAt
		if _, err := cache.AlignCommands(r, commands); err == nil {
			t.Fatal("latest proof incorrectly extended validity")
		}
	}
	older.ObservedAt = time.Time{}
	d := cache.SummarizeCommands("both", []cache.CommandReceipt{newer, older})
	if d.Status != evidence.StatusPartial || d.Identity != cache.IdentityUnavailable {
		t.Fatalf("missing time: %+v", d)
	}
	d.Status = evidence.StatusComplete
	if _, err := cache.AlignCommands(cache.Receipt{Dimensions: []cache.DimensionReceipt{d}}, d.Commands); err == nil {
		t.Fatal("missing proof time became complete")
	}
}
