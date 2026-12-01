package ops

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/gatework/netops/assess"
	"github.com/gatework/netops/batch"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/event"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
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
	// OnCapture, when set, sees each device's fresh capture before it is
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
// attempt status. Each result contains only this attempt’s evidence.
func Collect(ctx context.Context, r CollectRequest) (batch.Report[capture.Capture], error) {
	if r.Dialer == nil || r.Snapshots == nil || r.Probes == nil {
		return batch.Report[capture.Capture]{}, fmt.Errorf("ops: collect: missing dependency")
	}
	now := clock(r.Now)
	receipts := map[netip.Addr]cache.Receipt{}
	var mu sync.Mutex
	rep, err := batch.Run(ctx, r.Devices, pace(r.Pacing, batch.Options[capture.Capture]{
		Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, Now: now,
		Task: func(ctx context.Context, d device.Device) (capture.Capture, error) {
			c, receipt, err := collectOne(ctx, r, d, now)
			mu.Lock()
			receipts[d.Mgmt] = receipt
			mu.Unlock()
			return c, err
		},
	}))
	for _, res := range rep.Results {
		if r.OnReceipt != nil {
			final, ok := receipts[res.Device.Mgmt]
			if ok {
				if final.Failure == "" {
					final.Failure = failure.Primary(res.Err)
				}
				r.OnReceipt(final)
			} else {
				r.OnReceipt(Receipt(res.Device, r.Probes, r.Dimensions, res.Value, cache.SourceUnavailable, errors.Join(res.Err, err)))
			}
		}
		if res.State == batch.StateFailed {
			r.Notify.emit(ctx, event.KindCollectFailed, assess.SeverityMedium, now(), res.Device,
				"collection of "+res.Device.Label()+" failed", event.Fields("code", string(failure.Primary(res.Err)))...)
		}
	}
	if err != nil {
		return rep, fmt.Errorf("ops: collect: %w", err)
	}
	return rep, nil
}

func collectOne(ctx context.Context, r CollectRequest, d device.Device, now func() time.Time) (capture.Capture, cache.Receipt, error) {
	started := now().UTC()
	commands := Commands(r.Probes, d, r.Dimensions)
	fresh := capture.Capture{Host: d.Mgmt}
	var opErr, closeErr error
	if len(commands) == 0 {
		opErr = failure.New(failure.CodeUnsupported, "collect")
	} else {
		opErr, closeErr = r.Dialer.Open(ctx, d, func(ctx context.Context, s Session) error {
			c, err := s.Collect(ctx, commands)
			fresh = c
			return errors.Join(err, checkCommands(c, commands))
		})
	}
	fresh.Host = d.Mgmt
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var hookErr, saveErr error
	if !fresh.Empty() {
		if r.OnCapture != nil {
			hookErr = r.OnCapture(ctx, d, fresh)
		}
		_, saveErr = r.Snapshots.Merge(persistCtx, fresh)
	}
	source := cache.SourceCollected
	if fresh.Empty() {
		source = cache.SourceUnavailable
	}
	err := errors.Join(opErr, closeErr, hookErr, storageError(saveErr))
	receipt := Receipt(d, r.Probes, r.Dimensions, fresh, source, err)
	receipt.Stored = !fresh.Empty() && saveErr == nil
	st, _, readErr := r.Snapshots.Status(persistCtx, d.Mgmt)
	var statusErr error
	if readErr == nil {
		st = st.Attempted(started, err)
		st.Receipt = &receipt
		statusErr = r.Snapshots.SetStatus(persistCtx, d.Mgmt, st)
	}
	err = errors.Join(err, storageError(errors.Join(readErr, statusErr)))
	receipt.Failure = failure.Primary(err)
	return fresh, receipt, err
}

func storageError(err error) error {
	if err != nil {
		return failure.Wrap(failure.CodeStorage, "collect", err)
	}
	return nil
}

// RefreshRequest returns captures fresh enough for a query, collecting
// only what is stale.
type RefreshRequest struct {
	Notify     Notify
	Devices    []device.Device
	Dimensions []evidence.Dimension
	Probes     Probes
	// Dialer may be nil in offline use; devices then report
	// SkipNoCredentials when stale.
	Dialer    Dialer
	Snapshots Snapshots
	Policy    cache.Policy
	Workers   int
	Timeout   time.Duration
	Events    batch.Events[capture.Capture]
	// OnPlan, when set, receives the number of devices that actually need
	// collection. It runs once before the first group, only for a nonempty plan.
	OnPlan func(devices int)
	// Eligible checks decoded completeness before a stored dimension may be reused.
	Eligible  func(context.Context, device.Device, capture.Capture) (map[evidence.Dimension]bool, error)
	OnCapture func(ctx context.Context, d device.Device, fresh capture.Capture) error
	Now       func() time.Time
}

// Refreshed is the result of Refresh.
type Refreshed struct {
	Receipts []CollectionReceipt
	// Captures contain the evidence chosen for this invocation, in device order.
	Captures  []capture.Capture
	Freshness []cache.Freshness
	// Rounds are the collection summaries, one per dimension group.
	Rounds []batch.Summary
}

// Refresh decides per device what is stale under the policy, collects the
// stale dimensions in groups and returns the stored captures with their
// freshness. A failed or skipped acquisition never substitutes a stale answer.
func Refresh(ctx context.Context, r RefreshRequest) (Refreshed, error) {
	if r.Snapshots == nil || r.Probes == nil {
		return Refreshed{}, fmt.Errorf("ops: refresh: missing dependency")
	}
	if err := r.Policy.Validate(); err != nil {
		return Refreshed{}, err
	}
	now := clock(r.Now)
	devices := slices.Clone(r.Devices)
	slices.SortFunc(devices, device.Compare)
	entries := make([]storedDevice, len(devices))
	decisions := make([]cache.Decision, len(devices))
	at := now()
	for i, d := range devices {
		entries[i] = r.inspect(ctx, d, at)
		decisions[i] = r.Policy.Decide(at, entries[i].Entry, r.Dimensions)
	}
	var out Refreshed
	actual := map[netip.Addr]batch.Result[capture.Capture]{}
	receipts := map[netip.Addr]cache.Receipt{}
	groups := cache.Groups(decisions)
	if r.OnPlan != nil && len(groups) > 0 && ctx.Err() == nil {
		total := 0
		for _, group := range groups {
			total += len(group.Devices)
		}
		r.OnPlan(total)
	}
	for _, g := range groups {
		if ctx.Err() != nil {
			break
		}
		rep, err := Collect(ctx, CollectRequest{
			Devices: g.Devices, Dimensions: g.Dimensions, Probes: r.Probes, Dialer: r.Dialer,
			Snapshots: r.Snapshots, Workers: r.Workers, Timeout: r.Timeout, Events: r.Events,
			OnCapture: r.OnCapture, Now: now, Notify: r.Notify,
			OnReceipt: func(receipt cache.Receipt) { receipts[receipt.Device.Mgmt] = receipt },
		})
		out.Rounds = append(out.Rounds, rep.Summary())
		for _, res := range rep.Results {
			actual[res.Device.Mgmt] = res
		}
		if err != nil && ctx.Err() == nil {
			return out, err // invalid batch request
		}
	}
	for i, d := range devices {
		result := actual[d.Mgmt]
		current := receipts[d.Mgmt]
		if ctx.Err() != nil && !current.Device.Mgmt.IsValid() && (decisions[i].Fetch || entries[i].readErr != nil) {
			result = batch.Result[capture.Capture]{Device: d, State: batch.StateSkipped, Err: ctx.Err()}
			current = Receipt(d, r.Probes, decisions[i].Stale, result.Value, cache.SourceUnavailable, ctx.Err())
		}
		chosen, f := r.resolve(now(), entries[i], decisions[i], result, current)
		if !chosen.Empty() {
			out.Captures = append(out.Captures, chosen)
		}
		out.Freshness = append(out.Freshness, f)
		out.Receipts = append(out.Receipts, *f.Receipt)
	}
	return out, ctx.Err()
}

// selectEvidence copies only explicitly reusable, unattempted commands.
func selectEvidence(c capture.Capture, p Probes, d device.Device, dims, stale []evidence.Dimension) capture.Capture {
	out := capture.Capture{Host: d.Mgmt, Prompt: c.Prompt}
	exclude := Commands(p, d, stale)
	for _, cmd := range Commands(p, d, dims) {
		if slices.Contains(exclude, cmd) {
			continue
		}
		if o, ok := c.Answer(cmd); ok {
			out.Outputs = append(out.Outputs, o)
		}
	}
	return out
}

type storedDevice struct {
	cache.Entry
	capture capture.Capture
	readErr error
}

func (r RefreshRequest) inspect(ctx context.Context, d device.Device, now time.Time) storedDevice {
	e := storedDevice{Entry: cache.Entry{Device: d}}
	if err := ctx.Err(); err != nil {
		e.readErr = err
		return e
	}
	e.CanConnect = r.Policy.Mode != cache.ModeOffline && r.Dialer != nil && r.Dialer.CanConnect(ctx, d)
	st, _, err := r.Snapshots.Status(ctx, d.Mgmt)
	e.Status, e.readErr = st, storageError(err)
	if r.Policy.Mode == cache.ModeLive {
		return e
	}
	c, ok, err := r.Snapshots.Load(ctx, d.Mgmt)
	if err != nil || !ok {
		e.readErr = errors.Join(e.readErr, storageError(err))
		return e
	}
	e.capture = c
	e.Recorded = recordedBy(r.Probes, d, c, r.Dimensions, now)
	if r.Eligible != nil && r.Policy.Mode == cache.ModeAuto {
		eligible, err := r.Eligible(ctx, d, c)
		if err != nil {
			e.readErr = errors.Join(e.readErr, err)
			clear(e.Recorded)
		} else {
			for dim := range e.Recorded {
				if !eligible[dim] {
					delete(e.Recorded, dim)
				}
			}
		}
	}
	return e
}

func (r RefreshRequest) resolve(now time.Time, e storedDevice, decision cache.Decision, result batch.Result[capture.Capture], current cache.Receipt) (capture.Capture, cache.Freshness) {
	d := e.Device
	attempted := current.Device.Mgmt.IsValid()
	chosen := e.capture
	source := cache.SourceStored
	if r.Policy.Mode != cache.ModeOffline {
		source = cache.SourceReused
		chosen = selectEvidence(e.capture, r.Probes, d, r.Dimensions, decision.Stale)
		// An attempted command also wins when two dimensions share it.
		chosen.Outputs = append(chosen.Outputs, result.Value.Outputs...)
		if result.Value.Prompt != "" {
			chosen.Prompt = result.Value.Prompt
		}
	}

	e.Recorded = recordedBy(r.Probes, d, chosen, r.Dimensions, now)
	receipt := Receipt(d, r.Probes, r.Dimensions, chosen, source, e.readErr)
	receipt.Stored = !chosen.Empty()
	if attempted {
		receipt.Failure = current.Failure
		if current.Source != cache.SourceUnavailable || chosen.Empty() {
			receipt.Source, receipt.Stored = current.Source, current.Stored
		}
		e.Status = e.Status.Attempted(now, result.Err)
		receipt.ApplyAttempt(current)
	} else if decision.Skip != cache.SkipNone && r.Policy.Mode != cache.ModeOffline {
		if decision.Skip == cache.SkipNoCredentials {
			receipt.Failure = failure.CodeNoCreds
		} else {
			receipt.Failure = e.Status.Failure
		}
		for j, dim := range receipt.Dimensions {
			if slices.Contains(decision.Stale, dim.Dimension) {
				receipt.Dimensions[j].Source = cache.SourceUnavailable
			}
		}
	}
	if chosen.Empty() {
		receipt.Source = cache.SourceUnavailable
	}
	f := r.Policy.Fresh(now, e.Entry, r.Dimensions, decision, attempted && result.State == batch.StateSucceeded)
	f.Receipt = &receipt
	f.Failure = receipt.Failure
	return chosen, f
}
