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
	receipts := map[string]cache.Receipt{}
	var mu sync.Mutex
	rep, err := batch.Run(ctx, r.Devices, pace(r.Pacing, batch.Options[capture.Capture]{
		Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, Now: now,
		Task: func(ctx context.Context, d device.Device) (capture.Capture, error) {
			c, receipt, err := task(ctx, d)
			mu.Lock()
			receipts[d.ID] = receipt
			mu.Unlock()
			return c, err
		},
	}))
	for _, res := range rep.Results {
		if r.OnReceipt != nil {
			final, ok := receipts[res.Device.ID]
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
	if err := validateDevice(r.Snapshots, d); err != nil {
		return capture.Capture{}, Receipt(d, r.Probes, r.Dimensions, capture.Capture{}, cache.SourceUnavailable, err), err
	}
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
		if scoped, ok := r.Snapshots.(interface {
			MergeCommands(ctx context.Context, fresh capture.Capture) error
		}); ok && currentOnly {
			saveErr = scoped.MergeCommands(persistCtx, fresh)
		} else {
			merged, saveErr = r.Snapshots.Merge(persistCtx, fresh)
		}
	}
	source := cache.SourceCollected
	if fresh.Empty() {
		source = cache.SourceUnavailable
	}
	err := errors.Join(opErr, closeErr, hookErr, storageError(saveErr))
	receipt := Receipt(d, r.Probes, r.Dimensions, fresh, source, err)
	receipt.Stored = !fresh.Empty() && saveErr == nil
	receipt.CloseFailure = failure.Primary(closeErr)
	receipt.StorageFailure = failure.Primary(storageError(saveErr))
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
	receipt.StorageFailure = failure.Primary(storageError(errors.Join(saveErr, readErr, statusErr)))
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
	// ReadProbes defines the commands whose evidence may satisfy Dimensions.
	// Nil uses Probes. Only Probes may schedule commands on a device.
	ReadProbes Probes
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
	at := clock(r.Now)()
	total := 0
	for _, d := range devices {
		if ctx.Err() != nil {
			return
		}
		if validateDevice(r.Snapshots, d) != nil || len(r.activeDimensions(d)) == 0 {
			continue
		}
		if r.Policy.Mode == cache.ModeAuto {
			if _, plan := r.plan(ctx, d, at); !plan.Fetch {
				continue
			}
		}
		total++
	}
	if total > 0 && ctx.Err() == nil {
		r.OnPlan(total)
	}
}

// Refresh decides per device what is stale under the policy, collects the
// stale dimensions in groups and returns the stored captures with their
// freshness. Auto may fall back to verified historical evidence; live only
// returns the current attempt.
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
		return r.liveScoped(ctx, now)
	}
	devices := r.Devices
	entries := make([]storedDevice, len(devices))
	decisions := make([]cache.Decision, len(devices))
	at := now()
	for i, d := range devices {
		if err := validateDevice(r.Snapshots, d); err != nil {
			entries[i] = storedDevice{Entry: cache.Entry{Device: d}, readErr: err}
			continue
		}
		entries[i], decisions[i] = r.plan(ctx, d, at)
	}
	var out Refreshed
	actual := map[string]batch.Result[capture.Capture]{}
	receipts := map[string]cache.Receipt{}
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
			OnReceipt: func(receipt cache.Receipt) { receipts[receipt.Device.ID] = receipt },
		}
		rep, err := runCollection(ctx, request, now, func(ctx context.Context, d device.Device) (capture.Capture, cache.Receipt, error) {
			i := index[d.ID]
			return r.refreshOne(ctx, request, d, now, &entries[i], &decisions[i])
		})
		out.Rounds = append(out.Rounds, rep.Summary())
		for _, res := range rep.Results {
			actual[res.Device.ID] = res
		}
		if err != nil && ctx.Err() == nil {
			return out, err // invalid batch request
		}
	}
	for i, d := range devices {
		result := actual[d.ID]
		current := receipts[d.ID]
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

func (r RefreshRequest) plan(ctx context.Context, d device.Device, at time.Time) (storedDevice, cache.Decision) {
	entry := r.inspect(ctx, d, at)
	dims := r.activeDimensions(d)
	if r.Policy.Mode != cache.ModeOffline && r.Dialer != nil && ctx.Err() == nil && len(r.Policy.Stale(at, entry.Recorded, dims)) > 0 {
		entry.CanConnect = r.Dialer.CanConnect(ctx, d)
	}
	return entry, r.Policy.Decide(at, entry.Entry, dims)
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
		decision := r.Policy.Decide(at, entry.Entry, r.activeDimensions(d))
		*old, *plan = entry, decision
		if !decision.Fetch {
			return capture.Capture{}, cache.Receipt{}, nil
		}
		rr.Dimensions = decision.Stale
	}
	return collectOne(ctx, rr, d, now, true)
}

func validateDevice(st Snapshots, d device.Device) error {
	if scoped, ok := st.(interface{ ValidateDevice(d device.Device) error }); ok {
		if err := scoped.ValidateDevice(d); err != nil {
			return failure.Wrap(failure.CodeInvalid, "snapshot inventory identity", err)
		}
	}
	return nil
}

type storedDevice struct {
	cache.Entry
	capture capture.Capture
	readErr error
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
	r.Probes = r.evidenceProbes()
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

// chooseAuto prefers current answers. A stored command is eligible only if all
// required commands of its dimension were verified by inspect. In particular,
// a bad timestamp or a rejected semantic check cannot become a fallback.
func (r RefreshRequest) chooseAuto(e storedDevice, decision cache.Decision, result batch.Result[capture.Capture], current cache.Receipt) (capture.Capture, map[string]cache.Source, map[evidence.Dimension]cache.Source) {
	d := e.Device
	sources := make(map[string]cache.Source)
	stored := make(map[string]bool)
	allowed := make(map[evidence.Dimension]cache.Source)
	for _, dim := range r.Dimensions {
		if _, ok := e.Recorded[dim]; !ok {
			continue
		}
		source := cache.SourceReused
		if slices.Contains(decision.Stale, dim) {
			if current.Failure == failure.CodeCancelled || e.readErr != nil {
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
	return chosen, sources, allowed
}

func (r RefreshRequest) resolve(now time.Time, e storedDevice, decision cache.Decision, result batch.Result[capture.Capture], current cache.Receipt) (capture.Capture, cache.Freshness) {
	d := e.Device
	active := r.activeDimensions(d)
	if r.ReadProbes != nil {
		r.Probes = r.ReadProbes
		if r.Policy.Mode == cache.ModeAuto {
			if len(active) > 0 && len(active) < len(r.Dimensions) {
				r.Dimensions = slices.DeleteFunc(slices.Clone(r.Dimensions), func(dim evidence.Dimension) bool {
					return !slices.Contains(active, dim) && e.Recorded[dim].IsZero()
				})
			}
			decision.Stale = r.Policy.Stale(now, e.Recorded, r.Dimensions)
		}
	}
	attempted := current.Device.Mgmt.IsValid()
	chosen := e.capture
	var origins map[string]cache.Source
	var allowed map[evidence.Dimension]cache.Source
	if r.Policy.Mode == cache.ModeAuto {
		chosen, origins, allowed = r.chooseAuto(e, decision, result, current)
	}
	err := e.readErr
	if attempted {
		err = result.Err
	}
	recorded := recordedBy(r.Probes, d, chosen, r.Dimensions, now)
	receipt := Receipt(d, r.Probes, r.Dimensions, chosen, cache.SourceStored, err)
	receipt.Stored = !chosen.Empty()
	if r.Policy.Mode == cache.ModeAuto {
		applyOrigins(&receipt, origins, allowed, recorded)
		if attempted {
			receipt.Failure = current.Failure
			receipt.CloseFailure, receipt.StorageFailure = current.CloseFailure, current.StorageFailure
			if receipt.Source == cache.SourceCollected {
				receipt.Stored = current.Stored
			}
		} else if decision.Skip == cache.SkipNoCredentials {
			receipt.Failure = failure.CodeNoCreds
		} else if decision.Skip == cache.SkipBackoff {
			receipt.Failure = e.Status.Failure
		}
		if r.ReadProbes != nil && len(active) == 0 && receipt.Failure == "" && chosen.Empty() {
			reportUnavailable(&receipt, e.capture)
		}
	}
	if chosen.Empty() {
		receipt.Source = cache.SourceUnavailable
	}
	e.Recorded = recorded
	f := r.Policy.Fresh(now, e.Entry, r.Dimensions, decision, attempted && result.State == batch.StateSucceeded)
	f.Receipt, f.Failure = &receipt, receipt.Failure
	if attempted {
		f.Attempt = &current
	}
	return chosen, f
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
		dim.Source = cache.SourceUnavailable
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
				dim.Source = readSource(dim.Source, source)
			}
		}
		if excluded {
			summarizeCommands(dim)
			delete(recorded, dim.Dimension)
		}
		r.Source = readSource(r.Source, dim.Source)
	}
}

func readSource(a, b cache.Source) cache.Source {
	switch {
	case a == cache.SourceCollected || b == cache.SourceCollected:
		return cache.SourceCollected
	case a == cache.SourceFallback || b == cache.SourceFallback:
		return cache.SourceFallback
	case a == cache.SourceReused || b == cache.SourceReused:
		return cache.SourceReused
	default:
		return cache.SourceUnavailable
	}
}

// An explicitly live request still owes a receipt for each device when no
// credential provider was configured. No session is opened by this dialer.
type noCredentials struct{}

func (noCredentials) CanConnect(context.Context, device.Device) bool { return false }
func (noCredentials) Open(context.Context, device.Device, func(context.Context, Session) error) (error, error) {
	return failure.New(failure.CodeNoCreds, "ops: live"), nil
}

// liveScoped accounts for devices without any enabled command without opening
// a session or recording an attempt for them.
func (r RefreshRequest) liveScoped(ctx context.Context, now func() time.Time) (Refreshed, error) {
	if r.ReadProbes == nil {
		return r.live(ctx, now)
	}
	devices := r.Devices
	var active []device.Device
	var skipped []device.Device
	for _, d := range devices {
		if len(r.activeDimensions(d)) == 0 {
			skipped = append(skipped, d)
		} else {
			active = append(active, d)
		}
	}
	if len(skipped) == 0 {
		return r.live(ctx, now)
	}
	var out Refreshed
	var err error
	if len(active) > 0 {
		r.Devices = active
		out, err = r.live(ctx, now)
	}
	for _, d := range skipped {
		cause := failure.New(failure.CodeUnsupported, "ops: no enabled probe")
		rc := Receipt(d, r.ReadProbes, r.Dimensions, capture.Capture{}, cache.SourceUnavailable, cause)
		f := r.Policy.Fresh(now(), cache.Entry{Device: d}, r.Dimensions, cache.Decision{}, false)
		f.Receipt, f.Failure = &rc, rc.Failure
		out.Receipts = append(out.Receipts, rc)
		out.Freshness = append(out.Freshness, f)
		err = errors.Join(err, cause)
	}
	slices.SortFunc(out.Receipts, func(a, b cache.Receipt) int { return device.Compare(a.Device, b.Device) })
	slices.SortFunc(out.Freshness, func(a, b cache.Freshness) int { return device.Compare(a.Device, b.Device) })
	return out, errors.Join(err, ctx.Err())
}

// live reports only this invocation's outputs, including partial captures.
func (r RefreshRequest) live(ctx context.Context, now func() time.Time) (Refreshed, error) {
	if r.Dialer == nil {
		r.Dialer = noCredentials{}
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
		attempt := fr.Receipt.Clone()
		fr.Attempt = &attempt
		fr.Failure = fr.Receipt.Failure
		if item.Err != nil {
			err = errors.Join(err, item.Err)
		}
		out.Freshness = append(out.Freshness, fr)
	}
	return out, err
}
