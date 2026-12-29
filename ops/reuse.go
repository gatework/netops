package ops

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

type storedDevice struct {
	cache.Entry
	capture       capture.Capture
	readErr       error
	credentialErr error
}

// activeDimensions is the collection profile. Read-only dimensions never
// participate in credential checks, refresh grouping, or the locked recheck.
func (r RefreshRequest) activeDimensions(d device.Device) []evidence.Dimension {
	if r.ReadProbes == nil {
		return r.Dimensions
	}
	var active []evidence.Dimension
	for _, dim := range r.Dimensions {
		if len(dimensionCommands(r.Probes, d, dim)) != 0 {
			active = append(active, dim)
		}
	}
	return active
}

func (r RefreshRequest) evidenceProbes() Probes {
	if r.ReadProbes != nil {
		return r.ReadProbes
	}
	return r.Probes
}

// loadCommands uses a selective store when available and otherwise filters the full capture.
func loadCommands(ctx context.Context, snapshots Snapshots, host netip.Addr, commands []string) (capture.Capture, bool, error) {
	if scoped, ok := snapshots.(interface {
		LoadCommands(ctx context.Context, host netip.Addr, commands []string) (capture.Capture, bool, error)
	}); ok {
		return scoped.LoadCommands(ctx, host, commands)
	}
	c, ok, err := snapshots.Load(ctx, host)
	if err != nil || !ok {
		return c, ok, err
	}
	outputs := commandOutputs(c)
	c.Outputs = nil
	for _, cmd := range commands {
		if o, present := outputs[cmd]; present {
			c.Outputs = append(c.Outputs, o)
		}
	}
	return c, true, nil
}

func (r RefreshRequest) inspect(ctx context.Context, d device.Device, now time.Time) storedDevice {
	e := storedDevice{Device: d}
	if err := ctx.Err(); err != nil {
		e.readErr = err
		return e
	}
	st, _, err := r.Snapshots.Status(ctx, d.Mgmt)
	e.Status, e.readErr = st, storageError(err)
	key := cache.DeviceKey(d, d.Labels["view"])
	otherDevice := st.Receipt != nil && st.Receipt.DeviceKey() != key
	if otherDevice || st.Receipt == nil && r.RequireIdentity {
		e.Status = cache.Status{}
	}
	if r.Policy.Mode == cache.ModeLive {
		return e
	}
	r.Probes = r.evidenceProbes()
	// A new planned probe knows only its initial commands. Without a
	// frozen read profile neither a cache hit nor a fallback can prove
	// completeness. Keep Status so normal backoff still applies.
	if _, dynamic := r.Probes.(PlannedProbes); dynamic && r.Policy.Mode == cache.ModeAuto {
		return e
	}
	commands := Commands(r.Probes, d, r.Dimensions)
	if len(commands) == 0 {
		return e
	}
	c, ok, err := loadCommands(ctx, r.Snapshots, d.Mgmt, commands)
	if err != nil || !ok {
		e.readErr = errors.Join(e.readErr, storageError(err))
		return e
	}
	if c.Host.Unmap() != d.Mgmt.Unmap() {
		e.readErr = failure.New(failure.CodeStorage, "snapshot identity mismatch")
		return e
	}
	if c.DeviceKey != "" && c.DeviceKey != key {
		if r.Policy.Mode == cache.ModeOffline {
			e.readErr = errors.Join(e.readErr, failure.New(failure.CodeDrifted, "ops: stored observation identity"))
		}
		return e
	}
	if c.DeviceKey == "" && (r.RequireIdentity || otherDevice) {
		return e
	}
	if conflictingCapture(c) {
		e.readErr = errors.Join(e.readErr, failure.New(failure.CodeDrifted, "ops: stored session identity"))
		return e
	}
	e.capture = c
	e.Recorded = recordedBy(r.Probes, d, c, r.Dimensions, now)
	if r.Eligible != nil && r.Policy.Mode == cache.ModeAuto {
		eligible, err := r.Eligible(ctx, d.Clone(), cloneCapture(c))
		if err != nil {
			e.readErr = errors.Join(e.readErr, err)
			clear(e.Recorded)
		} else {
			maps.DeleteFunc(e.Recorded, func(dim evidence.Dimension, _ time.Time) bool {
				return !eligible[dim]
			})
		}
	}
	return e
}

// chooseAuto prefers current answers. A stored command is eligible only if all
// required commands of its dimension were verified by inspect. In particular,
// a bad timestamp or a rejected semantic check cannot become a fallback.
func (r RefreshRequest) chooseAuto(e storedDevice, decision cache.Decision, result batch.Result[capture.Capture], current cache.Receipt) (capture.Capture, map[string]cache.Source, map[evidence.Dimension]cache.Source) {
	if current.IdentityConflict() {
		return capture.Capture{}, nil, nil
	}
	d := e.Device
	sources := make(map[string]cache.Source)
	stored := make(map[string]bool)
	allowed := make(map[evidence.Dimension]cache.Source)
	for _, dim := range r.Dimensions {
		if _, ok := e.Recorded[dim]; !ok || current.Failure == failure.CodeProtocol {
			continue
		}
		source := cache.SourceReused
		if slices.Contains(decision.Stale, dim) {
			if current.Failure == failure.CodeCancelled || failure.Primary(e.credentialErr) == failure.CodeCancelled || e.readErr != nil {
				continue
			}
			source = cache.SourceFallback
		}
		allowed[dim] = source
		for _, cmd := range dimensionCommands(r.Probes, d, dim) {
			stored[cmd] = true
		}
	}
	chosen := capture.Capture{Host: d.Mgmt, Prompt: e.capture.Prompt, DeviceKey: e.capture.DeviceKey}
	if result.Value.DeviceKey != "" {
		chosen.DeviceKey = result.Value.DeviceKey
	}
	if result.Value.Prompt != "" {
		chosen.Prompt = result.Value.Prompt
	}
	live, old := commandOutputs(result.Value), commandOutputs(e.capture)
	for _, cmd := range Commands(r.Probes, d, r.Dimensions) {
		o, observed := live[cmd]
		source := cache.SourceCollected
		if (!observed || !o.OK()) && stored[cmd] {
			o, observed = old[cmd]
			observed = observed && o.OK()
			source = cache.SourceStored
		}
		if observed {
			chosen.Outputs = append(chosen.Outputs, o)
			sources[cmd] = source
		}
	}
	// A plan can consume observations already gathered in this round.
	// Only apply its attestation to the selected current output, never
	// to an older command selected as fallback.
	for _, dim := range current.Dimensions {
		for _, cmd := range dim.Commands {
			if cmd.Source == cache.SourceReused && sources[cmd.Command] == cache.SourceCollected {
				sources[cmd.Command] = cache.SourceReused
			}
		}
	}
	return chosen, sources, allowed
}

// projectRead narrows this device's local request to evidence that the
// read profile can supply. It reports whether all probes are read-only.
func (r RefreshRequest) projectRead(now time.Time, e storedDevice, decision *cache.Decision) (RefreshRequest, bool) {
	if r.ReadProbes == nil {
		return r, false
	}
	active := r.activeDimensions(e.Device)
	r.Probes = r.ReadProbes
	if r.Policy.Mode == cache.ModeAuto {
		if len(active) > 0 && len(active) < len(r.Dimensions) {
			r.Dimensions = slices.DeleteFunc(slices.Clone(r.Dimensions), func(dim evidence.Dimension) bool {
				return !slices.Contains(active, dim) && e.Recorded[dim].IsZero()
			})
		}
		decision.Stale = r.Policy.Stale(now, e.Recorded, r.Dimensions)
	}
	return r, len(active) == 0
}

func (r RefreshRequest) resolve(now time.Time, e storedDevice, decision cache.Decision, result batch.Result[capture.Capture], current cache.Receipt) (capture.Capture, cache.Freshness) {
	d := e.Device
	r, readOnly := r.projectRead(now, e, &decision)
	attempted := current.Device.Mgmt.IsValid()
	chosen := e.capture
	var origins map[string]cache.Source
	var allowed map[evidence.Dimension]cache.Source
	if r.Policy.Mode == cache.ModeAuto {
		chosen, origins, allowed = r.chooseAuto(e, decision, result, current)
	}
	err := errors.Join(e.readErr, e.credentialErr)
	if attempted {
		err = result.Err
	}
	recorded := recordedBy(r.Probes, d, chosen, r.Dimensions, now)
	receipt := Receipt(d, r.Probes, r.Dimensions, chosen, cache.SourceStored, err)
	if r.Policy.Mode == cache.ModeOffline {
		limitOfflinePlan(r.Probes, &receipt, recorded)
	}
	recordAttemptTime(&receipt, current, e)
	receipt.Stored = !chosen.Empty()
	if !attempted && receipt.Failure == failure.CodeStorage {
		receipt.StorageFailure = failure.CodeStorage
	}
	if r.Policy.Mode == cache.ModeAuto {
		applyOrigins(&receipt, origins, allowed, recorded)
		if attempted {
			receipt.Snapshot = slices.Clone(current.Snapshot)
			receipt.Failure = current.Failure
			receipt.CloseFailure, receipt.StorageFailure = current.CloseFailure, current.StorageFailure
			if receipt.Source == cache.SourceCollected || current.Source == cache.SourceReused {
				receipt.Stored = current.Stored
			}
		} else if e.readErr == nil && decision.Skip == cache.SkipNoCredentials {
			receipt.Failure = failure.CodeNoCreds
		} else if e.readErr == nil && decision.Skip == cache.SkipBackoff {
			receipt.Failure = e.Status.Failure
		}
		if readOnly && receipt.Failure == "" && chosen.Empty() {
			reportUnavailable(&receipt, e.capture)
		}
	}
	if chosen.Empty() {
		receipt.Source = cache.SourceUnavailable
	}
	e.Recorded = recorded
	online := attempted && current.Source != cache.SourceReused
	if online {
		e.Status.LastAttempt = current.LastAttempt
		e.Status.Failure = current.Failure
		if current.Failure == "" && result.State == batch.StateSucceeded {
			e.Status.LastSuccess = current.LastAttempt
		}
	}
	f := r.Policy.Fresh(now, e.Entry, r.Dimensions, decision, online && result.State == batch.StateSucceeded)
	f.Receipt, f.Failure = &receipt, receipt.Failure
	if online {
		f.Attempt = &current
	}
	return chosen, f
}

// Without an expanded read profile the known prefix is diagnostic only.
// Its timestamp cannot establish freshness for the entire dimension.
func limitOfflinePlan(p Probes, receipt *cache.Receipt, recorded map[evidence.Dimension]time.Time) {
	if _, dynamic := p.(PlannedProbes); !dynamic {
		return
	}
	clear(recorded)
	for i := range receipt.Dimensions {
		if receipt.Dimensions[i].Status.Complete() {
			receipt.Dimensions[i].Status = evidence.StatusPartial
		}
	}
	if receipt.Failure == failure.CodeUnset {
		receipt.Failure = failure.CodeIncomplete
	}
}

func recordAttemptTime(receipt *cache.Receipt, current cache.Receipt, e storedDevice) {
	if !current.LastAttempt.IsZero() {
		receipt.LastAttempt = current.LastAttempt
	} else if e.Status.Receipt != nil && e.Status.Receipt.DeviceKey() == receipt.DeviceKey() {
		receipt.LastAttempt = e.Status.LastAttempt
	}
}

func reportUnavailable(receipt *cache.Receipt, stored capture.Capture) {
	old := commandOutputs(stored)
	for i := range receipt.Dimensions {
		dim := &receipt.Dimensions[i]
		for j := range dim.Commands {
			cmd := &dim.Commands[j]
			if o, ok := old[cmd.Command]; !ok {
				cmd.Failure = failure.CodeUnsupported
			} else if o.Failure != "" {
				cmd.Failure = o.Failure
			}
			if receipt.Failure == "" {
				receipt.Failure = cmd.Failure
			}
		}
	}
}

// applyOrigins distinguishes two decoders using the same bytes with different
// completeness rules or TTLs. Only the receipt of the accepting dimension may
// use the stored command.
func applyOrigins(r *cache.Receipt, origins map[string]cache.Source, allowed map[evidence.Dimension]cache.Source, recorded map[evidence.Dimension]time.Time) {
	r.Source = cache.SourceUnavailable
	for i := range r.Dimensions {
		dim := &r.Dimensions[i]
		var excluded bool
		for j := range dim.Commands {
			cmd := &dim.Commands[j]
			source := origins[cmd.Command]
			if source == cache.SourceStored {
				source = allowed[dim.Dimension]
				if source == "" {
					*cmd = cache.CommandReceipt{Command: cmd.Command, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}
					excluded = true
					continue
				}
			}
			if source != "" {
				cmd.Source = source
			}
		}
		*dim = cache.SummarizeCommands(dim.Dimension, dim.Commands)
		if excluded {
			delete(recorded, dim.Dimension)
		}
		r.Source = cache.MergeSource(r.Source, dim.Source)
	}
	r.Identity = cache.ObservationIdentity(r.Dimensions)
}
