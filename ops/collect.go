package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// CollectRequest collects dimensions from devices into the snapshot store.
type CollectRequest struct {
	Devices    []device.Device
	Dimensions []evidence.Dimension
	Probes     Probes
	Dialer     Dialer
	Snapshots  Snapshots
	Workers    int
	Timeout    time.Duration
	Events     batch.Events[capture.Capture]
	// RequireIdentity is retained for callers sharing refresh options. All live captures are bound.
	RequireIdentity bool
	// OnCapture, when set, sees a copy of each fresh capture before it is
	// merged into the store, for derived records such as sighting logs.
	// Its error fails the device.
	OnCapture func(ctx context.Context, d device.Device, fresh capture.Capture) error
	// OnReceipt receives the terminal acquisition outcome for each selected device.
	OnReceipt func(cache.Receipt)
	// Pacing adds retries of transient failures and a per-site cap.
	Pacing Pacing
	// Notify publishes collect.failed for devices that failed.
	Notify Notify
	Now    func() time.Time
}

// Collect opens one session per device, runs the probe commands, merges
// the capture into the store (a partial capture is kept) and records the
// attempt status. Each result contains the merged snapshot. Receipts describe the current attempt.
func Collect(ctx context.Context, r CollectRequest) (batch.Report[capture.Capture], error) {
	devices, err := collectionTargets(r.Devices)
	if err != nil {
		return batch.Report[capture.Capture]{}, err
	}
	r.Devices = devices
	return collect(ctx, r, false)
}

// Collection storage and receipts are keyed by management address. Reject
// ambiguous requests before cache reads, progress notifications or device I/O.
func collectionTargets(input []device.Device) ([]device.Device, error) {
	devices := slices.Clone(input)
	for i := range devices {
		if err := devices[i].Validate(); err != nil {
			return nil, fmt.Errorf("%w: %w", batch.ErrInvalid, err)
		}
		devices[i] = devices[i].Clone()
		devices[i].Mgmt = devices[i].Mgmt.Unmap()
	}
	slices.SortFunc(devices, device.Compare)
	ids := make(map[string]struct{}, len(devices))
	for i, d := range devices {
		if _, ok := ids[d.ID]; ok {
			return nil, fmt.Errorf("%w: duplicate device %s", batch.ErrInvalid, d.ID)
		}
		if i > 0 && d.Mgmt == devices[i-1].Mgmt {
			return nil, fmt.Errorf("%w: duplicate management address %s", batch.ErrInvalid, d.Mgmt)
		}
		ids[d.ID] = struct{}{}
	}
	return devices, nil
}

func collect(ctx context.Context, r CollectRequest, currentOnly bool) (batch.Report[capture.Capture], error) {
	if r.Dialer == nil || r.Snapshots == nil || r.Probes == nil {
		return batch.Report[capture.Capture]{}, fmt.Errorf("ops: collect: missing dependency")
	}
	now := clock(r.Now)
	return runCollection(ctx, r, now, func(ctx context.Context, d device.Device) (capture.Capture, cache.Receipt, error) {
		return collectOne(ctx, r, d, now, currentOnly)
	})
}

func runCollection(ctx context.Context, r CollectRequest, now func() time.Time, task func(context.Context, device.Device) (capture.Capture, cache.Receipt, error)) (batch.Report[capture.Capture], error) {
	return executeCollection(ctx, r, now, task, nil)
}

func executeCollection(ctx context.Context, r CollectRequest, now func() time.Time, task func(context.Context, device.Device) (capture.Capture, cache.Receipt, error), consume func(batch.Report[capture.Capture]) error) (batch.Report[capture.Capture], error) {
	receipts := map[string]cache.Receipt{}
	var mu sync.Mutex
	options := pace(r.Pacing, batch.Options[capture.Capture]{
		Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, Now: now, CloneValue: cloneCapture,
		Task: func(ctx context.Context, d device.Device) (capture.Capture, error) {
			c, receipt, err := task(ctx, d)
			mu.Lock()
			receipts[d.ID] = receipt
			mu.Unlock()
			return c, err
		},
	})
	report := func(rep batch.Report[capture.Capture], err error) {
		for _, res := range rep.Results {
			if r.OnReceipt != nil {
				mu.Lock()
				final, ok := receipts[res.Device.ID]
				delete(receipts, res.Device.ID)
				mu.Unlock()
				if ok {
					// A device deadline can expire in backoff after the last
					// transient failure. The callback reports the terminal code.
					if final.Failure == "" || errors.Is(res.Err, context.DeadlineExceeded) {
						final.Failure = failure.Primary(res.Err)
					}
					r.OnReceipt(final.Clone())
				} else {
					r.OnReceipt(Receipt(res.Device, r.Probes, r.Dimensions, res.Value, cache.SourceUnavailable, errors.Join(res.Err, err)))
				}
			}
			if res.State == batch.StateFailed {
				r.Notify.emit(ctx, event.KindCollectFailed, assess.SeverityMedium, now(), res.Device,
					"collection of "+res.Device.Label()+" failed", event.Fields("code", string(failure.Primary(res.Err)))...)
			}
		}
	}
	if consume != nil {
		err := batch.Stream(ctx, r.Devices, options, func(group batch.Report[capture.Capture]) error {
			report(group, ctx.Err())
			return consume(group)
		})
		return batch.Report[capture.Capture]{}, err
	}
	rep, err := batch.Run(ctx, r.Devices, options)
	report(rep, err)
	if err != nil {
		return rep, fmt.Errorf("ops: collect: %w", err)
	}
	return rep, nil
}

func collectOne(ctx context.Context, r CollectRequest, d device.Device, now func() time.Time, currentOnly bool) (capture.Capture, cache.Receipt, error) {
	if err := validateDevice(r.Snapshots, d); err != nil {
		return capture.Capture{}, Receipt(d, r.Probes, r.Dimensions, capture.Capture{}, cache.SourceUnavailable, err), err
	}
	started := now().UTC()
	commands := Commands(r.Probes, d, r.Dimensions)
	fresh, opErr, closeErr := collectFresh(ctx, r, d, commands)
	key := cache.DeviceKey(d, d.Labels["view"])
	done := batch.Persisting(ctx)
	defer done()
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	merged := fresh
	var hookErr, saveErr error
	var report cache.MergeReport
	if !fresh.Empty() {
		if r.OnCapture != nil {
			hookErr = r.OnCapture(ctx, d.Clone(), cloneCapture(fresh))
		}
		if scoped, ok := r.Snapshots.(interface {
			MergeCommandsReport(ctx context.Context, fresh capture.Capture) (cache.MergeReport, error)
		}); ok && currentOnly {
			report, saveErr = scoped.MergeCommandsReport(persistCtx, fresh)
		} else {
			merged, report, saveErr = r.Snapshots.MergeReport(persistCtx, fresh)
		}
	}
	source := cache.SourceCollected
	if fresh.Empty() {
		source = cache.SourceUnavailable
	}
	// Prefer the operation or projection failure. Cleanup and persistence
	// have their own fields as well as entries in the batch codes.
	err := errors.Join(opErr, hookErr, closeErr, storageError(saveErr))
	receipt := Receipt(d, r.Probes, r.Dimensions, fresh, source, err)
	reuseOnly := applyProbeReuse(r.Probes, &receipt)
	if len(commands) > 0 && !reuseOnly {
		receipt.LastAttempt = started
	}
	receipt.Snapshot = report
	receipt.Stored = saveErr == nil && len(report) == len(fresh.Outputs) && report.Stored()
	receipt.CloseFailure = failure.Primary(closeErr)
	receipt.StorageFailure = failure.Primary(storageError(saveErr))
	st, _, readErr := r.Snapshots.Status(persistCtx, d.Mgmt)
	var statusErr error
	if readErr == nil {
		if st.Receipt != nil && st.Receipt.DeviceKey() != key {
			st = cache.Status{}
		}
		if reuseOnly {
			// The snapshot may advance without an attempt. Preserve the
			// device's last success and any failure driving its backoff.
			receipt.LastAttempt = st.LastAttempt
		} else {
			st = st.Attempted(started, err)
		}
		saved := receipt.Clone()
		st.Receipt = &saved
		statusErr = r.Snapshots.SetStatus(persistCtx, d.Mgmt, st)
	}
	receipt.StorageFailure = failure.Primary(storageError(errors.Join(saveErr, readErr, statusErr)))
	err = errors.Join(err, storageError(errors.Join(readErr, statusErr)))
	receipt.Failure = failure.Primary(err)
	if currentOnly || saveErr != nil {
		return fresh, receipt, err
	}
	return merged, receipt, err
}

// Reject identity conflicts before hooks, rolling snapshots or successful
// status updates. Only the failed attempt may cross this boundary.
func collectFresh(ctx context.Context, r CollectRequest, d device.Device, commands []string) (capture.Capture, error, error) {
	fresh := capture.Capture{Host: d.Mgmt}
	if len(commands) == 0 {
		return fresh, failure.New(failure.CodeUnsupported, "collect"), nil
	}
	opErr, closeErr := r.Dialer.Open(ctx, d.Clone(), func(ctx context.Context, s Session) error {
		if peer, ok := s.(IdentityReporter); ok && peer.Identity() == cache.IdentityMismatch {
			return failure.New(failure.CodeDrifted, "collect").Because("identity_mismatch")
		}
		var err error
		fresh, err = runPlan(ctx, s, d, r.Probes, r.Dimensions, commands)
		if err == nil && !conflictingCapture(fresh) {
			err = collectOptional(ctx, s, d, r.Probes, &fresh)
		}
		if conflictingCapture(fresh) {
			return errors.Join(failure.New(failure.CodeDrifted, "collect").Because("identity_mismatch"), err)
		}
		return err
	})
	if slices.Contains(failure.Classify(opErr), failure.CodeDrifted) || slices.Contains(failure.Classify(closeErr), failure.CodeDrifted) {
		if failure.Primary(opErr) != failure.CodeDrifted {
			opErr = errors.Join(failure.New(failure.CodeDrifted, "collect"), opErr)
		}
		fresh = capture.Capture{}
	}
	return fresh, opErr, closeErr
}

func conflictingCapture(c capture.Capture) bool {
	return slices.ContainsFunc(c.Outputs, func(o capture.Output) bool {
		return o.Identity == cache.IdentityMismatch || o.Failure == failure.CodeDrifted
	})
}

// Only the plan provider can attest reuse. Its explicit no-attempt flag
// distinguishes an entirely local plan from a failed dial or a plan that
// still needed a live configuration read. A session cannot opt out of history.
func applyProbeReuse(probes Probes, receipt *cache.Receipt) bool {
	plan, ok := probes.(interface {
		PlannedProbes
		ReusedCommands(d device.Device) (commands map[string]bool, noAttempt bool)
	})
	if !ok {
		return false
	}
	reused, noAttempt := plan.ReusedCommands(receipt.Device.Clone())
	if len(reused) == 0 {
		return false
	}
	var anyReused bool
	for i := range receipt.Dimensions {
		dim := &receipt.Dimensions[i]
		changed := false
		for j := range dim.Commands {
			cmd := &dim.Commands[j]
			if cmd.Source != cache.SourceCollected {
				continue
			}
			if !reused[cmd.Command] || cmd.Failure != "" {
				noAttempt = false
				continue
			}
			cmd.Source = cache.SourceReused
			changed = true
		}
		if changed {
			*dim = cache.SummarizeCommands(dim.Dimension, dim.Commands)
			anyReused = true
		}
	}
	if noAttempt && anyReused {
		receipt.Source = cache.SourceReused
		return true
	}
	return false
}

// Callbacks may retain or transform their inputs. Raw strings are immutable,
// but the output slice and recorded prompt pairs belong to the evidence.
func cloneCapture(c capture.Capture) capture.Capture {
	c.Outputs = slices.Clone(c.Outputs)
	for i, o := range c.Outputs {
		if o.RecordedPrompts != nil {
			pair := *o.RecordedPrompts
			c.Outputs[i].RecordedPrompts = &pair
		}
	}
	return c
}

func storageError(err error) error {
	if err != nil {
		return failure.Wrap(failure.CodeStorage, "collect", err)
	}
	return nil
}

func collectOptional(ctx context.Context, s Session, d device.Device, p Probes, fresh *capture.Capture) error {
	probes, ok := p.(OptionalProbes)
	if !ok || ctx.Err() != nil {
		return ctx.Err()
	}
	var commands []string
	for _, cmd := range probes.OptionalCommands(d.Clone()) {
		if _, seen := fresh.Output(cmd); !seen && cmd != "" && !slices.Contains(commands, cmd) {
			commands = append(commands, cmd)
		}
	}
	if len(commands) == 0 {
		return nil
	}
	part, err := CollectStage(ctx, s, d, commands)
	fresh.Outputs = append(fresh.Outputs, part.Outputs...)
	// Rejected or unavailable supplementary reads leave the required
	// evidence usable. Identity, contract, budget and cancellation errors are fatal.
	codes := failure.Classify(err)
	if slices.Contains(codes, failure.CodeDrifted) || slices.Contains(codes, failure.CodeProtocol) || slices.Contains(codes, failure.CodeLimit) || failure.Cancelled(err) {
		return err
	}
	return ctx.Err()
}
