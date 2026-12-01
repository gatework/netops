package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	// RequireIdentity binds stored captures to this inventory device and view.
	RequireIdentity bool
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
	receipts := map[netip.Addr]cache.Receipt{}
	var mu sync.Mutex
	rep, err := batch.Run(ctx, r.Devices, pace(r.Pacing, batch.Options[capture.Capture]{
		Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, Now: now,
		Task: func(ctx context.Context, d device.Device) (capture.Capture, error) {
			c, receipt, err := task(ctx, d)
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

func collectOne(ctx context.Context, r CollectRequest, d device.Device, now func() time.Time, currentOnly bool) (capture.Capture, cache.Receipt, error) {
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
	key := cache.DeviceKey(d, d.Labels["view"])
	if r.RequireIdentity {
		fresh.DeviceKey = key
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	merged := fresh
	var hookErr, saveErr error
	if !fresh.Empty() {
		if r.OnCapture != nil {
			hookErr = r.OnCapture(ctx, d, fresh)
		}
		merged, saveErr = r.Snapshots.Merge(persistCtx, fresh)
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
		if st.Receipt != nil && st.Receipt.DeviceKey() != key {
			st = cache.Status{}
		}
		st = st.Attempted(started, err)
		st.Receipt = &receipt
		statusErr = r.Snapshots.SetStatus(persistCtx, d.Mgmt, st)
	}
	err = errors.Join(err, storageError(errors.Join(readErr, statusErr)))
	receipt.Failure = failure.Primary(err)
	if currentOnly || saveErr != nil {
		return fresh, receipt, err
	}
	return merged, receipt, err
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
	// RequireIdentity permits automatic reuse only for captures bound to the
	// selected device, platform and logical view. Offline replay supports legacy files.
	RequireIdentity bool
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

// Read delivers each bounded group of refreshed devices to consume in device order.
// The callback may discard raw captures after processing the group. If the
// context ends, later groups report cancelled receipts without opening sessions.
// Returning an error from consume stops delivery.
func Read(ctx context.Context, r RefreshRequest, consume func(Refreshed) error) error {
	if consume == nil || r.Probes == nil || r.Snapshots == nil {
		return fmt.Errorf("ops: read: missing dependency")
	}
	if err := r.Policy.Validate(); err != nil {
		return err
	}
	width := r.Workers
	if width == 0 {
		width = batch.DefaultWorkers
	}
	if width < 1 || width > batch.MaxWorkers || r.Timeout < 0 {
		return fmt.Errorf("%w: workers %d timeout %s", batch.ErrInvalid, width, r.Timeout)
	}
	devices, err := collectionTargets(r.Devices)
	if err != nil {
		return err
	}
	if r.OnPlan != nil && len(devices) > width {
		r.notifyReadPlan(ctx, devices)
		r.OnPlan = nil
	}
	var result error
	for group := range slices.Chunk(devices, width) {
		interrupted := ctx.Err() != nil
		r.Devices = group
		out, err := r.refresh(ctx)
		if !interrupted {
			result = errors.Join(result, err)
		}
		if err := consume(out); err != nil {
			return errors.Join(result, err, ctx.Err())
		}
		if err != nil && ctx.Err() == nil && (r.Policy.Mode != cache.ModeLive || len(out.Freshness) == 0) {
			break
		}
	}
	return errors.Join(result, ctx.Err())
}

// A progress observer needs the size of the initial plan before the first
// device starts. Auto mode inspects each snapshot independently and releases
// its body here. The bounded execution pass verifies the then-current evidence.
func (r RefreshRequest) notifyReadPlan(ctx context.Context, devices []device.Device) {
	if r.Policy.Mode == cache.ModeOffline || r.Dialer == nil || ctx.Err() != nil {
		return
	}
	total := len(devices)
	if r.Policy.Mode == cache.ModeAuto {
		at := clock(r.Now)()
		total = 0
		for _, d := range devices {
			if ctx.Err() != nil {
				return
			}
			if _, plan := r.planDevice(ctx, d, at); plan.Fetch {
				total++
			}
		}
	}
	if total > 0 && ctx.Err() == nil {
		r.OnPlan(total)
	}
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
	devices, err := collectionTargets(r.Devices)
	if err != nil {
		return Refreshed{}, err
	}
	r.Devices = devices
	return r.refresh(ctx)
}

func (r RefreshRequest) refresh(ctx context.Context) (Refreshed, error) {
	now := clock(r.Now)
	if r.Policy.Mode == cache.ModeLive {
		return r.live(ctx, now)
	}
	devices := r.Devices
	entries := make([]storedDevice, len(devices))
	decisions := make([]cache.Decision, len(devices))
	at := now()
	for i, d := range devices {
		entries[i], decisions[i] = r.planDevice(ctx, d, at)
	}
	var out Refreshed
	actual := map[netip.Addr]batch.Result[capture.Capture]{}
	receipts := map[netip.Addr]cache.Receipt{}
	groups := cache.Groups(decisions)
	notifyPlan(ctx, r.OnPlan, groups)
	index := make(map[string]int, len(devices))
	for i, d := range devices {
		index[d.ID] = i
	}
	for _, g := range groups {
		if ctx.Err() != nil {
			break
		}
		request := CollectRequest{
			Devices: g.Devices, Dimensions: g.Dimensions, Probes: r.Probes, Dialer: r.Dialer,
			Snapshots: r.Snapshots, Workers: r.Workers, Timeout: r.Timeout, Events: r.Events,
			OnCapture: r.OnCapture, RequireIdentity: r.RequireIdentity, Now: now, Notify: r.Notify,
			OnReceipt: func(receipt cache.Receipt) { receipts[receipt.Device.Mgmt] = receipt },
		}
		rep, err := runCollection(ctx, request, now, func(ctx context.Context, d device.Device) (capture.Capture, cache.Receipt, error) {
			i := index[d.ID]
			return r.refreshOne(ctx, request, d, now, &entries[i], &decisions[i])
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
			decisions[i].Skip = cache.SkipNone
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

func (r RefreshRequest) planDevice(ctx context.Context, d device.Device, at time.Time) (storedDevice, cache.Decision) {
	e := r.inspect(ctx, d, at)
	if r.Policy.Mode != cache.ModeOffline && r.Dialer != nil && ctx.Err() == nil && len(r.Policy.Stale(at, e.Recorded, r.Dimensions)) > 0 {
		e.CanConnect = r.Dialer.CanConnect(ctx, d)
	}
	return e, r.Policy.Decide(at, e.Entry, r.Dimensions)
}

func notifyPlan(ctx context.Context, notify func(int), groups []cache.Group) {
	if notify != nil && len(groups) > 0 && ctx.Err() == nil {
		total := 0
		for _, group := range groups {
			total += len(group.Devices)
		}
		notify(total)
	}
}

// refreshOne rechecks stale dimensions after acquiring the device refresh lock.
func (r RefreshRequest) refreshOne(ctx context.Context, request CollectRequest, d device.Device, now func() time.Time, old *storedDevice, plan *cache.Decision) (capture.Capture, cache.Receipt, error) {
	rr := request
	if locker, ok := r.Snapshots.(interface {
		LockRefresh(ctx context.Context, host netip.Addr) (io.Closer, error)
	}); ok {
		lock, err := locker.LockRefresh(ctx, d.Mgmt)
		if err != nil {
			return capture.Capture{}, Receipt(d, r.Probes, rr.Dimensions, capture.Capture{}, cache.SourceUnavailable, storageError(err)), storageError(err)
		}
		defer lock.Close()

		at := now()
		entry := r.inspect(ctx, d, at)
		entry.CanConnect = old.CanConnect
		decision := r.Policy.Decide(at, entry.Entry, r.Dimensions)
		*old, *plan = entry, decision
		if !decision.Fetch {
			return capture.Capture{}, cache.Receipt{}, nil
		}
		rr.Dimensions = decision.Stale
	}
	return collectOne(ctx, rr, d, now, true)
}

// selectEvidence copies only explicitly reusable, unattempted commands.
func selectEvidence(c capture.Capture, p Probes, d device.Device, dims, stale []evidence.Dimension) capture.Capture {
	out := capture.Capture{Host: d.Mgmt, Prompt: c.Prompt, DeviceKey: c.DeviceKey}
	var exclude []string
	if len(stale) > 0 {
		exclude = Commands(p, d, stale)
	}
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
	c, ok, err := r.Snapshots.Load(ctx, d.Mgmt)
	if err != nil || !ok {
		e.readErr = errors.Join(e.readErr, storageError(err))
		return e
	}
	if c.DeviceKey != "" && c.DeviceKey != key {
		if r.Policy.Mode == cache.ModeOffline {
			e.readErr = errors.Join(e.readErr, failure.New(failure.CodeDrifted, "ops: stored observation identity"))
		}
		return e
	}
	if c.DeviceKey == "" && r.Policy.Mode != cache.ModeOffline && (r.RequireIdentity || otherDevice) {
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
		if chosen.Empty() {
			chosen.DeviceKey = result.Value.DeviceKey
		}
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

// live reports only this invocation's outputs, including partial captures.
func (r RefreshRequest) live(ctx context.Context, now func() time.Time) (Refreshed, error) {
	if r.Dialer == nil {
		return Refreshed{}, failure.New(failure.CodeNoCreds, "ops: live")
	}
	if r.OnPlan != nil && len(r.Devices) > 0 && ctx.Err() == nil {
		r.OnPlan(len(r.Devices))
	}
	var receipts []cache.Receipt
	rep, err := collect(ctx, CollectRequest{OnReceipt: func(v cache.Receipt) { receipts = append(receipts, v) }, Notify: r.Notify, Devices: r.Devices, Dimensions: r.Dimensions, Probes: r.Probes, Dialer: r.Dialer, Snapshots: r.Snapshots, Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, OnCapture: r.OnCapture, RequireIdentity: r.RequireIdentity, Now: now}, true)
	out := Refreshed{Rounds: []batch.Summary{rep.Summary()}}
	out.Receipts = receipts
	for i, item := range rep.Results {
		c := item.Value
		if !c.Empty() {
			out.Captures = append(out.Captures, c)
		}
		entry := cache.Entry{Device: item.Device, Recorded: Recorded(r.Probes, item.Device, c, r.Dimensions)}
		fr := r.Policy.Fresh(now(), entry, r.Dimensions, cache.Decision{}, item.State == batch.StateSucceeded)
		fr.Receipt = &out.Receipts[i]
		fr.Failure = fr.Receipt.Failure
		if item.Err != nil {
			err = errors.Join(err, item.Err)
		}
		out.Freshness = append(out.Freshness, fr)
	}
	return out, err
}
