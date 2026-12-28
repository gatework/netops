package cache

import (
	"slices"
	"time"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// DeviceKey identifies observations for an inventory device and logical view.
// Stable keys allow stores and collection requests to verify the same identity.
func DeviceKey(d device.Device, view string) string {
	d = d.Normalize()
	return string(evidence.DigestString(d.ID + "\x00" + d.Mgmt.String() + "\x00" + d.Platform + "\x00" + view))
}

// Source identifies the evidence actually used for a query.
type Source string

// Evidence sources in collection receipts.
const (
	SourceCollected   Source = "collected" // observed during this request
	SourceReused      Source = "reused"    // verified within an explicit age limit
	SourceFallback    Source = "fallback"  // verified historical evidence used after a refresh gap
	SourceStored      Source = "stored"    // a query of stored observations
	SourceUnavailable Source = "unavailable"
)

// Available reports whether the source describes existing evidence.
// Fallback evidence still carries a gap and is not a successful refresh.
func (s Source) Available() bool {
	return s == SourceCollected || s == SourceReused || s == SourceFallback || s == SourceStored
}

// CommandReceipt contains metadata only. Device responses stay in the private store.
type CommandReceipt struct {
	CollectionID string          `json:"collection_id,omitempty"`
	Identity     IdentityStatus  `json:"identity,omitempty"`
	Digest       evidence.Digest `json:"sha256,omitempty"`
	Source       Source          `json:"source"`
	Command      string          `json:"command"`
	ObservedAt   time.Time       `json:"observed_at,omitzero"`
	Failure      failure.Code    `json:"failure,omitempty"`
}

// DimensionReceipt records command coverage independently for each dimension.
type DimensionReceipt struct {
	Identity   IdentityStatus     `json:"identity,omitempty"`
	Dimension  evidence.Dimension `json:"dimension"`
	Status     evidence.Status    `json:"status"`
	Source     Source             `json:"source"`
	ObservedAt time.Time          `json:"observed_at,omitzero"`
	Commands   []CommandReceipt   `json:"commands,omitempty"`
}

// IdentityConflict reports an explicit contradiction in this dimension
// or any command it contains. Missing identity evidence alone is neutral.
func (d DimensionReceipt) IdentityConflict() bool {
	return d.Identity == IdentityMismatch || slices.ContainsFunc(d.Commands, func(c CommandReceipt) bool {
		return c.Identity == IdentityMismatch || c.Failure == failure.CodeDrifted
	})
}

// HasFallback reports any dependence on a fallback observation. A dimension
// may be summarized as collected even when only some commands were refreshed.
func (d DimensionReceipt) HasFallback() bool {
	return d.Source == SourceFallback || slices.ContainsFunc(d.Commands, func(c CommandReceipt) bool {
		return c.Source == SourceFallback
	})
}

// MatchesCommand checks the identity, source and timestamp of a single-command
// dimension. A matched receipt can still describe failure or partial coverage.
// The caller checks usability and verifies the bytes against the digest.
func (d DimensionReceipt) MatchesCommand(command string) bool {
	if command == "" || !d.Status.Valid() || !d.Source.Available() || d.ObservedAt.IsZero() || len(d.Commands) != 1 {
		return false
	}
	c := d.Commands[0]
	return c.Command == command && c.Digest.Valid() && c.Source == d.Source && c.ObservedAt.Equal(d.ObservedAt)
}

// IdentityStatus is the identity proof carried by a physical command observation.
type IdentityStatus = evidence.IdentityStatus

// Results of comparing the connected device and the selected inventory entry.
const (
	IdentityMatched     = evidence.IdentityMatched
	IdentityMismatch    = evidence.IdentityMismatch
	IdentityUnavailable = evidence.IdentityUnavailable
)

// Receipt reports the evidence and persistence outcome for one selected device.
type Receipt struct {
	// LastAttempt is the start of the last known collection attempt for this
	// device. Reusing or publishing an observation never advances it.
	LastAttempt    time.Time      `json:"last_attempt,omitzero"`
	Identity       IdentityStatus `json:"identity,omitempty"`
	CloseFailure   failure.Code   `json:"close_failure,omitempty"`
	StorageFailure failure.Code   `json:"storage_failure,omitempty"`
	Device         device.Device  `json:"device"`
	Source         Source         `json:"source"`
	Snapshot       MergeReport    `json:"snapshot,omitempty"`
	BatchStored    bool           `json:"batch_stored"`
	// Stored summarizes the current snapshot only. Use Snapshot for the
	// outcome of each attempted observation, BatchStored on a published copy.
	Stored     bool               `json:"stored"`
	Failure    failure.Code       `json:"failure,omitempty"`
	Dimensions []DimensionReceipt `json:"dimensions"`
}

// Clone makes an independent receipt so a decoder can refine its evidence
// without changing what was actually attempted.
func (r *Receipt) Clone() Receipt {
	out := *r
	out.Device = r.Device.Clone()
	out.Snapshot = slices.Clone(r.Snapshot)
	out.Dimensions = slices.Clone(r.Dimensions)
	for i := range out.Dimensions {
		out.Dimensions[i].Commands = slices.Clone(r.Dimensions[i].Commands)
	}
	return out
}

// DeviceKey returns the observation identity of the device named in this receipt.
func (r *Receipt) DeviceKey() string { return DeviceKey(r.Device, r.Device.Labels["view"]) }

// IdentityConflict reports an explicit contradiction anywhere in a device
// receipt. Missing identity proof and command-local failures are separate
// concerns. A conflict in one command also invalidates its sibling tables.
func (r *Receipt) IdentityConflict() bool {
	return r.Identity == IdentityMismatch || r.Failure == failure.CodeDrifted ||
		slices.ContainsFunc(r.Dimensions, DimensionReceipt.IdentityConflict)
}

// HasRequestedDimension distinguishes an attempted capability from a
// placeholder. A failure without any attempted dimension is device-wide.
func (r *Receipt) HasRequestedDimension() bool {
	return slices.ContainsFunc(r.Dimensions, func(d DimensionReceipt) bool {
		return d.Status != evidence.StatusNotRequested
	})
}

// ApplyAttempt marks selected observations as collected when attested by
// the same device's current attempt. Attempts can contain failed or newer
// responses. Never replace the bytes, time or status of a selected answer.
func (r *Receipt) ApplyAttempt(current Receipt) {
	if r.DeviceKey() != current.DeviceKey() || current.Source != SourceCollected {
		return
	}
	// Source is a claim about a particular occurrence. Counting only live
	// entries would shift a later live claim over an earlier historical one.
	type occurrence struct {
		key        physical
		collection string
		identity   IdentityStatus
		ordinal    int
	}
	witnessed := make(map[occurrence]Source)
	for _, dim := range current.Dimensions {
		used := make(map[physical]int)
		for _, cmd := range dim.Commands {
			if !cmd.Source.Available() || cmd.Command == "" || cmd.Failure != "" || !cmd.Digest.Valid() || cmd.ObservedAt.IsZero() {
				continue
			}
			key := cmd.physical()
			used[key]++
			pos := occurrence{key, cmd.CollectionID, cmd.Identity, used[key]}
			if prior := witnessed[pos]; prior != "" && (prior == SourceCollected) != (cmd.Source == SourceCollected) {
				return
			}
			witnessed[pos] = cmd.Source
		}
	}
	// Callers commonly refine a shallow copy of a freshness receipt.
	*r = r.Clone()
	for i, dim := range r.Dimensions {
		used := make(map[physical]int)
		for j, cmd := range dim.Commands {
			if !cmd.Source.Available() {
				continue
			}
			key := cmd.physical()
			used[key]++
			if witnessed[occurrence{key, cmd.CollectionID, cmd.Identity, used[key]}] == SourceCollected {
				r.Dimensions[i].Commands[j].Source = SourceCollected
				r.Dimensions[i].Source = SourceCollected
				r.Source = SourceCollected
			}
		}
	}
}
