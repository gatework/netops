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

func TestObservationIdentitySkipsOnlyUnrequestedDimensions(t *testing.T) {
	t.Parallel()
	proof := cache.CommandReceipt{Command: "one", Source: cache.SourceCollected, ObservedAt: time.Unix(1, 0), Digest: evidence.DigestString("one"), CollectionID: "one", Identity: cache.IdentityMatched}
	good := cache.SummarizeCommands("version", []cache.CommandReceipt{proof})
	skipped := cache.SummarizeCommands("optional", nil)
	skipped.Status = evidence.StatusNotRequested
	conflict := skipped
	conflict.Identity = cache.IdentityMismatch
	missing := cache.SummarizeCommands("requested", []cache.CommandReceipt{{Command: "two", Source: cache.SourceUnavailable}})
	present := missing
	present.Status = evidence.StatusNotRequested
	commandConflict := skipped
	commandConflict.Commands = []cache.CommandReceipt{{Identity: cache.IdentityMismatch}}
	emptyClaim := cache.DimensionReceipt{Dimension: "missing", Status: evidence.StatusFailed, Identity: cache.IdentityMatched}
	for _, tc := range []struct {
		name string
		dims []cache.DimensionReceipt
		want cache.IdentityStatus
	}{
		{"none", nil, cache.IdentityUnavailable},
		{"only skipped", []cache.DimensionReceipt{skipped}, cache.IdentityUnavailable},
		{"requested and skipped", []cache.DimensionReceipt{good, skipped}, cache.IdentityMatched},
		{"skipped first", []cache.DimensionReceipt{skipped, good}, cache.IdentityMatched},
		{"missing requested command", []cache.DimensionReceipt{good, skipped, missing}, cache.IdentityUnavailable},
		{"command on skipped dimension", []cache.DimensionReceipt{good, present}, cache.IdentityUnavailable},
		{"empty requested dimension", []cache.DimensionReceipt{good, emptyClaim}, cache.IdentityUnavailable},
		{"missing evidence alone", []cache.DimensionReceipt{emptyClaim}, cache.IdentityUnavailable},
		{"command conflict on skipped dimension", []cache.DimensionReceipt{good, commandConflict}, cache.IdentityMismatch},
		{"unsupported", []cache.DimensionReceipt{good, cache.SummarizeCommands("absent", nil)}, cache.IdentityUnavailable},
		{"mismatch beats missing", []cache.DimensionReceipt{good, missing, conflict}, cache.IdentityMismatch},
	} {
		if got := cache.ObservationIdentity(tc.dims); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestAlignmentAcceptsOnlyConservativeLegacyIdentity(t *testing.T) {
	t.Parallel()
	proof := cache.CommandReceipt{Command: "one", Source: cache.SourceCollected, ObservedAt: time.Unix(1, 0), Digest: evidence.DigestString("one"), CollectionID: "one", Identity: cache.IdentityMatched}
	skipped := cache.SummarizeCommands("optional", nil)
	skipped.Status = evidence.StatusNotRequested
	observed := []cache.CommandReceipt{proof}
	r := cache.Receipt{Identity: cache.IdentityUnavailable, Dimensions: []cache.DimensionReceipt{cache.SummarizeCommands("version", observed), skipped}}
	if _, err := cache.AlignCommands(r, observed); err != nil || r.Identity != cache.IdentityUnavailable {
		t.Fatalf("legacy identity lost: %v", err)
	}
	r.Dimensions = r.Dimensions[:1]
	if _, err := cache.AlignCommands(r, observed); err == nil {
		t.Fatal("unexpected downgrade without a skipped dimension")
	}
	r.Dimensions = append(r.Dimensions, skipped)
	observed[0].Identity = cache.IdentityMismatch
	r.Dimensions[0] = cache.SummarizeCommands("version", observed)
	if _, err := cache.AlignCommands(r, observed); err == nil {
		t.Fatal("legacy summary hid a session mismatch")
	}
	r.Identity = cache.IdentityMatched
	r.Dimensions[0] = cache.SummarizeCommands("version", []cache.CommandReceipt{{Command: "one", Source: cache.SourceUnavailable}})
	if _, err := cache.AlignCommands(r, nil); err == nil {
		t.Fatal("skipped dimension converted missing evidence into a match")
	}
}
