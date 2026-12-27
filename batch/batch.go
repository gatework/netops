package batch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// SchemaVersion is the version of the Summary document.
const SchemaVersion = 1

// DefaultWorkers is the concurrency used when Workers is zero.
const DefaultWorkers = 8

// MaxWorkers bounds concurrency.
const MaxWorkers = 500

// DefaultSinkTimeout bounds one result write, including after cancellation.
const DefaultSinkTimeout = 10 * time.Second

// ErrInvalid reports invalid options or devices.
var ErrInvalid = errors.New("batch: invalid")

// ErrSkipped may be returned by a Task that declined to start the device
// operation. Its value is retained and reported to Sink and Finished.
var ErrSkipped = errors.New("batch: skipped")

// State is the end state of one device.
type State string

// Device end states.
const (
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateSkipped   State = "skipped"
)

// Result is the outcome of one device. Value is kept even when the task
// failed, so a partial collection is not lost.
type Result[T any] struct {
	Device   device.Device  `json:"device"`
	State    State          `json:"state"`
	Value    T              `json:"-"`
	Err      error          `json:"-"`
	Codes    []failure.Code `json:"codes,omitempty"`
	Started  time.Time      `json:"started,omitzero"`
	Duration time.Duration  `json:"duration"`
	// Attempts is how many times the task ran (more than one with Retry).
	Attempts int `json:"attempts,omitempty"`
	// Persisted reports whether the Sink accepted the result.
	Persisted bool `json:"persisted"`
}

// Events observe progress. Callbacks are invoked serially, never
// concurrently, so they may write to a terminal without locking.
type Events[T any] struct {
	Started  func(device.Device)
	Finished func(Result[T])
}

// Options configure Run.
type Options[T any] struct {
	// Task does the work for one device. It must honor ctx.
	Task func(ctx context.Context, d device.Device) (T, error)
	// Workers bounds concurrency: 0 means 8, at most MaxWorkers.
	Workers int
	// Timeout bounds one device from worker admission through partition
	// waiting, all attempts and backoff. Zero means no device deadline.
	// The sink has a separate deadline so it can record a timed-out read.
	Timeout time.Duration
	// Sink persists each finished result; it is called serially. A Sink
	// error cancels the devices not yet started.
	Sink func(ctx context.Context, r Result[T]) error
	// CloneValue isolates mutable task data for Sink and Events.Finished.
	// Without it, callbacks must treat Value as read-only. Device labels
	// and failure codes are always copied.
	CloneValue func(T) T
	// SinkTimeout bounds each Sink call. Zero uses DefaultSinkTimeout.
	SinkTimeout time.Duration
	// Classify maps task errors to codes; nil uses failure.Classify.
	Classify func(error) []failure.Code
	Events   Events[T]
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// Retry re-runs a failed task, for read-only tasks only: a write must
	// never be replayed. Nil runs each task once.
	Retry *Retry
	// Partition groups devices, such as by site; PartitionLimit bounds how
	// many devices of one group run at once (0 means no bound), so one
	// site's WAN link or controller cluster is not overloaded.
	Partition      func(device.Device) string
	PartitionLimit int
}

// Report accounts for every requested device, ordered by device.
type Report[T any] struct {
	Results     []Result[T]
	Interrupted bool
	// SinkErr is the first Sink failure.
	SinkErr error
}

// Run executes o.Task for every device. The error reports invalid input,
// cancellation or a Sink failure; per-device failures are in the report.
func Run[T any](ctx context.Context, devices []device.Device, o Options[T]) (Report[T], error) {
	if err := validate(devices, &o); err != nil {
		return Report[T]{}, err
	}
	o.Events = observeBatch(ctx, len(devices), o.Events)
	ordered := slices.Clone(devices)
	slices.SortStableFunc(ordered, device.Compare)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &runner[T]{o: o, cancel: cancel}
	if o.PartitionLimit > 0 {
		ordered = r.partitions(ordered)
	}
	rep := Report[T]{Results: make([]Result[T], len(ordered))}
	var g errgroup.Group
	g.SetLimit(o.Workers)
	for i, d := range ordered {
		rep.Results[i] = Result[T]{Device: d.Clone(), State: StateSkipped}
		// Go blocks until a worker is free; a device not started before
		// cancellation stays skipped.
		if runCtx.Err() != nil {
			continue
		}
		// Start the device deadline at submission. SetLimit can block
		// the submitting goroutine before this worker gets a turn.
		var deadline time.Time
		if o.Timeout > 0 {
			deadline = time.Now().Add(o.Timeout)
		}
		g.Go(func() error {
			// A device whose turn comes after cancellation stays skipped.
			if runCtx.Err() == nil {
				rep.Results[i] = r.device(runCtx, d, deadline)
			}
			return nil
		})
	}
	_ = g.Wait() // workers never return errors; failures are per device
	if o.PartitionLimit > 0 {
		slices.SortStableFunc(rep.Results, func(a, b Result[T]) int { return device.Compare(a.Device, b.Device) })
	}
	rep.SinkErr = r.sinkErr
	rep.Interrupted = ctx.Err() != nil
	switch {
	case r.sinkErr != nil:
		return rep, fmt.Errorf("batch: persist result: %w", r.sinkErr)
	case ctx.Err() != nil:
		return rep, ctx.Err()
	}
	return rep, nil
}

func validate[T any](devices []device.Device, o *Options[T]) error {
	if o.Task == nil {
		return fmt.Errorf("%w: nil task", ErrInvalid)
	}
	if o.Workers == 0 {
		o.Workers = DefaultWorkers
	}
	if o.Workers < 1 || o.Workers > MaxWorkers || o.Timeout < 0 {
		return fmt.Errorf("%w: workers %d timeout %s", ErrInvalid, o.Workers, o.Timeout)
	}
	if o.SinkTimeout < 0 {
		return fmt.Errorf("%w: negative sink timeout", ErrInvalid)
	}
	if o.SinkTimeout == 0 {
		o.SinkTimeout = DefaultSinkTimeout
	}
	if o.Classify == nil {
		o.Classify = failure.Classify
	}
	if o.PartitionLimit < 0 || (o.PartitionLimit > 0 && o.Partition == nil) {
		return fmt.Errorf("%w: partition limit %d needs a partition function", ErrInvalid, o.PartitionLimit)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	ids := make(map[string]bool, len(devices))
	for _, d := range devices {
		if err := d.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if ids[d.ID] {
			return fmt.Errorf("%w: duplicate device %s", ErrInvalid, d.ID)
		}
		ids[d.ID] = true
	}
	return nil
}

// interleave orders devices round-robin across partitions, so that workers
// rarely wait on a full partition while others are idle. Order within a
// partition is kept.
func interleave(ds []device.Device, key func(device.Device) string) []device.Device {
	var keys []string
	groups := map[string][]device.Device{}
	for _, d := range ds {
		k := key(d)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], d)
	}
	out := make([]device.Device, 0, len(ds))
	for len(out) < len(ds) {
		for _, k := range keys {
			if g := groups[k]; len(g) > 0 {
				out = append(out, g[0])
				groups[k] = g[1:]
			}
		}
	}
	return out
}

// Retry is a bounded retry policy.
type Retry struct {
	// Attempts is the total number of runs, at least 2 to retry at all.
	Attempts int
	// Backoff is the wait before the second run, doubled for each further
	// run; zero means 2s.
	Backoff time.Duration
	// Retryable decides from the failure codes; nil retries only timeouts,
	// unreachable devices and busy or closed sessions.
	Retryable func([]failure.Code) bool
}

// Transient reports codes that a later attempt may not see: timeouts,
// unreachable devices, busy or closed sessions. Authentication failures,
// locked accounts and rejected commands are never transient.
func Transient(codes []failure.Code) bool {
	if len(codes) == 0 {
		return false
	}
	transient := []failure.Code{failure.CodeTimeout, failure.CodeUnreachable, failure.CodeBusy, failure.CodeClosed}
	for _, c := range codes {
		if !slices.Contains(transient, c) {
			return false
		}
	}
	return true
}

type runner[T any] struct {
	o      Options[T]
	cancel context.CancelFunc

	mu      sync.Mutex // serializes Sink and Events, guards sinkErr
	sinkErr error

	slots map[string]chan struct{} // device ID to its partition semaphore
}

// Freeze the grouping once before workers start. Partition receives a copy
// and cannot change another callback's labels or the admission key.
func (r *runner[T]) partitions(ordered []device.Device) []device.Device {
	byName := make(map[string]chan struct{})
	keys := make(map[string]string, len(ordered))
	r.slots = make(map[string]chan struct{}, len(ordered))
	for _, d := range ordered {
		key := r.o.Partition(d.Clone())
		if byName[key] == nil {
			byName[key] = make(chan struct{}, r.o.PartitionLimit)
		}
		keys[d.ID], r.slots[d.ID] = key, byName[key]
	}
	return interleave(ordered, func(d device.Device) string { return keys[d.ID] })
}

func (r *runner[T]) callbackResult(res Result[T]) Result[T] {
	res.Device = res.Device.Clone()
	res.Codes = slices.Clone(res.Codes)
	if r.o.CloneValue != nil {
		res.Value = r.o.CloneValue(res.Value)
	}
	return res
}

func (r *runner[T]) device(ctx context.Context, d device.Device, deadline time.Time) Result[T] {
	res := Result[T]{Device: d.Clone(), Started: r.o.Now().UTC()}
	work := ctx
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		work, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	release, acquired := r.acquire(work, d)
	if acquired {
		defer release()
	} else if ctx.Err() != nil {
		return Result[T]{Device: d.Clone(), State: StateSkipped}
	}
	r.mu.Lock()
	if r.o.Events.Started != nil {
		r.o.Events.Started(d.Clone())
	}
	r.mu.Unlock()
	res.Value, res.Attempts, res.Err = r.attempts(work, d)
	res.Duration = r.o.Now().Sub(res.Started)
	res.State = StateSucceeded
	switch {
	case errors.Is(res.Err, ErrSkipped):
		res.State, res.Err = StateSkipped, nil
	case res.Err != nil:
		res.State, res.Codes = StateFailed, r.o.Classify(res.Err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.o.Sink != nil {
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.o.SinkTimeout)
		err := r.o.Sink(persist, r.callbackResult(res))
		cancel()
		if err != nil {
			if r.sinkErr == nil {
				r.sinkErr = err
			}
			r.cancel()
		} else {
			res.Persisted = true
		}
	}
	if r.o.Events.Finished != nil {
		r.o.Events.Finished(r.callbackResult(res))
	}
	return res
}

// attempts runs the task, retrying under the policy.
func (r *runner[T]) attempts(ctx context.Context, d device.Device) (T, int, error) {
	limit, backoff, retryable := 1, 2*time.Second, Transient
	if p := r.o.Retry; p != nil {
		limit = max(p.Attempts, 1)
		if p.Backoff > 0 {
			backoff = p.Backoff
		}
		if p.Retryable != nil {
			retryable = p.Retryable
		}
	}
	var v T
	var err error
	n := 0
	for n < limit {
		if n > 0 {
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return v, n, errors.Join(ctx.Err(), err)
			case <-t.C:
			}
			if backoff <= (1<<63-1)/2 {
				backoff *= 2
			}
		}
		if ctx.Err() != nil {
			if n == 0 && errors.Is(ctx.Err(), context.Canceled) {
				return v, n, ErrSkipped
			}
			return v, n, errors.Join(ctx.Err(), err)
		}
		n++
		v, err = callTask(ctx, d.Clone(), r.o.Task)
		if errors.Is(err, errWorker) {
			return v, n, err
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
			return v, n, errors.Join(ctx.Err(), err)
		}
		if err == nil || errors.Is(err, ErrSkipped) || ctx.Err() != nil || !retryable(r.o.Classify(err)) {
			break
		}
	}
	return v, n, err
}

// acquire takes the device's partition slot, or returns false when ctx
// ends first. release must be called after a true result.
func (r *runner[T]) acquire(ctx context.Context, d device.Device) (release func(), ok bool) {
	if r.slots == nil {
		return func() {}, true
	}
	slot := r.slots[d.ID]
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	case <-ctx.Done():
		return nil, false
	}
}

// DeviceSummary is the serializable outcome of one device.
type DeviceSummary struct {
	Device     device.Device  `json:"device"`
	State      State          `json:"state"`
	Codes      []failure.Code `json:"codes,omitempty"`
	DurationMS int64          `json:"duration_ms"`
	Persisted  bool           `json:"persisted"`
}

// Summary is the serializable account of a run.
type Summary struct {
	Schema      int             `json:"schema"`
	Requested   int             `json:"requested"`
	Counts      map[State]int   `json:"counts"`
	Interrupted bool            `json:"interrupted"`
	Devices     []DeviceSummary `json:"devices"`
}

// Summary returns the serializable account of the report.
func (r Report[T]) Summary() Summary {
	s := Summary{Schema: SchemaVersion, Requested: len(r.Results), Counts: map[State]int{}, Interrupted: r.Interrupted}
	s.Devices = make([]DeviceSummary, len(r.Results))
	for i, res := range r.Results {
		s.Counts[res.State]++
		s.Devices[i] = DeviceSummary{
			Device: res.Device, State: res.State, Codes: slices.Clone(res.Codes),
			DurationMS: res.Duration.Milliseconds(), Persisted: res.Persisted,
		}
	}
	return s
}

// SuccessfulResults returns successful results in report order.
func (r Report[T]) SuccessfulResults() []Result[T] {
	return slices.DeleteFunc(slices.Clone(r.Results), func(x Result[T]) bool { return x.State != StateSucceeded })
}

// Succeeded returns the results that succeeded.
//
// Deprecated: use [Report.SuccessfulResults].
func (r Report[T]) Succeeded() []Result[T] { return r.SuccessfulResults() }

// Failed reports whether any device failed or was skipped.
func (r Report[T]) Failed() bool {
	return slices.ContainsFunc(r.Results, func(x Result[T]) bool { return x.State != StateSucceeded })
}

var errWorker = failure.New(failure.CodeInternal, "batch")

// Treat a panic as an internal failure, never as a transient device error.
func callTask[T any](ctx context.Context, d device.Device, task func(context.Context, device.Device) (T, error)) (value T, err error) {
	defer func() {
		if recover() != nil {
			err = errWorker
		}
	}()
	return task(ctx, d)
}
