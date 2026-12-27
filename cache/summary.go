package cache

import (
	"slices"
	"time"

	"github.com/gatework/netops/v2/evidence"
)

// MergeSource combines the contributing observations in priority order.
// Individual command receipts retain their exact origin.
func MergeSource(a, b Source) Source {
	for _, source := range [...]Source{SourceCollected, SourceFallback, SourceReused, SourceStored} {
		if a == source || b == source {
			return source
		}
	}
	return SourceUnavailable
}

func combineIdentity(a, b IdentityStatus) IdentityStatus {
	if a == IdentityMismatch || b == IdentityMismatch {
		return IdentityMismatch
	}
	if a != IdentityMatched || b != IdentityMatched {
		return IdentityUnavailable
	}
	return IdentityMatched
}

// SummarizeCommands derives the source, coverage, oldest successful observation
// and identity of one logical dimension. It retains commands in their given order.
// A decoder may lower this coverage after inspecting the body.
func SummarizeCommands(dim evidence.Dimension, commands []CommandReceipt) DimensionReceipt {
	d := DimensionReceipt{Dimension: dim, Commands: commands, Status: evidence.StatusUnsupported, Identity: IdentityUnavailable, Source: SourceUnavailable}
	if len(commands) == 0 {
		return d
	}
	d.Identity = IdentityMatched
	var oldest time.Time
	var successes int
	for _, cmd := range commands {
		d.Source = MergeSource(d.Source, cmd.Source)
		identity := cmd.Identity
		ok := cmd.Source.Available() && cmd.Failure == "" && !cmd.ObservedAt.IsZero() && cmd.Digest.Valid() && cmd.Command != ""
		if identity == IdentityMatched && (!ok || cmd.CollectionID == "") {
			identity = IdentityUnavailable
		}
		d.Identity = combineIdentity(d.Identity, identity)
		if !ok {
			continue
		}
		successes++
		if oldest.IsZero() || cmd.ObservedAt.Before(oldest) {
			oldest = cmd.ObservedAt
		}
	}
	d.ObservedAt = oldest
	switch {
	case successes == 0:
		d.Status = evidence.StatusFailed
	case successes < len(commands):
		d.Status = evidence.StatusPartial
	default:
		d.Status = evidence.StatusComplete
	}
	return d
}

// ObservationIdentity evaluates only the selected dimensions. A conditional
// probe skipped by the plan is neutral, but cannot attest identity by itself.
// Last-attempt metadata is intentionally excluded.
func ObservationIdentity(dims []DimensionReceipt) IdentityStatus {
	status := IdentityMatched
	selected := false
	for _, dim := range dims {
		if dim.Identity == IdentityMismatch || slices.ContainsFunc(dim.Commands, func(cmd CommandReceipt) bool {
			return cmd.Identity == IdentityMismatch
		}) {
			return IdentityMismatch
		}
		if len(dim.Commands) == 0 {
			if dim.Status != evidence.StatusNotRequested {
				status = IdentityUnavailable
			}
			continue
		}
		selected = true
		status = combineIdentity(status, dim.Identity)
	}
	if !selected {
		return IdentityUnavailable
	}
	return status
}
