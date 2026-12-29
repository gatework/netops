package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// RefreshRequest returns captures fresh enough for a query, collecting
// only what is stale.
type RefreshRequest struct {
	Notify     Notify
	Devices    []device.Device
	Dimensions []evidence.Dimension
	Probes     Probes
	// ReadProbes defines the commands whose evidence may satisfy Dimensions.
	// Nil uses Probes. Only Probes may schedule commands on a device.
	// A PlannedProbes provider discovers dependencies during a live read.
	// For cache reuse, supply a separate, fully expanded static read profile.
	// Otherwise Auto must rediscover dependencies and Offline can return
	// only partial evidence.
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
	// selected device, platform and logical view, including offline replay.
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
// Live reads with a uniform profile may start the next group while the
// previous one completes. Returning an error cancels any outstanding work
// and stops delivery.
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
	if r.Policy.Mode == cache.ModeLive && r.ReadProbes == nil && width > 1 && len(devices) > width {
		r.Devices = devices
		return r.streamLive(ctx, consume)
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
			entries[i] = storedDevice{Device: d, readErr: err}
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
	// Decide freshness and backoff first. Neither a cache hit nor a skipped
	// refresh should load a credential file or call a provider.
	entry.CanConnect = r.Dialer != nil
	plan := r.Policy.Decide(at, entry.Entry, dims)
	if plan.Fetch && ctx.Err() == nil {
		entry.credentialErr = r.Dialer.CheckCredentials(ctx, d.Clone())
		if entry.credentialErr != nil {
			plan.Fetch = false
			if failure.Primary(entry.credentialErr) == failure.CodeNoCreds {
				plan.Skip = cache.SkipNoCredentials
			}
		}
	}
	return entry, plan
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
		if err := scoped.ValidateDevice(d.Clone()); err != nil {
			return failure.Wrap(failure.CodeInvalid, "snapshot inventory identity", err)
		}
	}
	return nil
}

// An explicitly live request still owes a receipt for each device when no
// credential provider was configured. No session is opened by this dialer.
type noCredentials struct{}

func (noCredentials) CheckCredentials(context.Context, device.Device) error {
	return failure.New(failure.CodeNoCreds, "ops: live")
}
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
	req := r.liveRequest(now, func(v cache.Receipt) { receipts = append(receipts, v) })
	rep, err := collect(ctx, req, true)
	return r.liveResults(now, rep, receipts, err)
}

func (r RefreshRequest) liveRequest(now func() time.Time, onReceipt func(cache.Receipt)) CollectRequest {
	return CollectRequest{OnReceipt: onReceipt, Notify: r.Notify, Devices: r.Devices, Dimensions: r.Dimensions, Probes: r.Probes, Dialer: r.Dialer, Snapshots: r.Snapshots, Workers: r.Workers, Timeout: r.Timeout, Events: r.Events, OnCapture: r.OnCapture, RequireIdentity: r.RequireIdentity, Now: now}
}

func (r RefreshRequest) streamLive(ctx context.Context, consume func(Refreshed) error) error {
	if r.Dialer == nil {
		r.Dialer = noCredentials{}
	}
	now := clock(r.Now)
	var receipts []cache.Receipt
	req := r.liveRequest(now, func(v cache.Receipt) { receipts = append(receipts, v) })
	var result error
	_, err := executeCollection(ctx, req, now, func(ctx context.Context, d device.Device) (capture.Capture, cache.Receipt, error) {
		return collectOne(ctx, req, d, now, true)
	}, func(rep batch.Report[capture.Capture]) error {
		out, err := r.liveResults(now, rep, receipts, nil)
		receipts = nil
		result = errors.Join(result, err)
		return consume(out)
	})
	return errors.Join(result, err)
}

func (r RefreshRequest) liveResults(now func() time.Time, rep batch.Report[capture.Capture], receipts []cache.Receipt, err error) (Refreshed, error) {
	out := Refreshed{Rounds: []batch.Summary{rep.Summary()}}
	out.Receipts = receipts
	for i, item := range rep.Results {
		c := item.Value
		if !c.Empty() {
			out.Captures = append(out.Captures, c)
		}
		at := now()
		entry := cache.Entry{Device: item.Device, Recorded: recordedBy(r.Probes, item.Device, c, r.Dimensions, at)}
		online := out.Receipts[i].Source != cache.SourceReused
		if online {
			entry.Status.LastAttempt = out.Receipts[i].LastAttempt
			entry.Status.Failure = out.Receipts[i].Failure
		}
		fr := r.Policy.Fresh(at, entry, r.Dimensions, cache.Decision{}, online && item.State == batch.StateSucceeded)
		fr.Receipt = &out.Receipts[i]
		if online {
			attempt := fr.Receipt.Clone()
			fr.Attempt = &attempt
		}
		fr.Failure = fr.Receipt.Failure
		if item.Err != nil {
			err = errors.Join(err, item.Err)
		}
		out.Freshness = append(out.Freshness, fr)
	}
	return out, err
}
