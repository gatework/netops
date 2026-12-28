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
// cancellation, a Sink failure or a callback panic. Per-device failures are
// in the report. A callback panic stops new work without exposing panic data.
func Run[T any](ctx context.Context, devices []device.Device, o Options[T]) (Report[T], error) {
	return run(ctx, devices, o, nil)
}

// Stream delivers one worker-width group at a time, in device order. For
// concurrent reads the scheduler can start the next group as soon as a
// worker is free. At most two groups of values are retained by Stream.
// A consumer error cancels outstanding work and stops delivery. Cancellation
// from ctx still delivers skipped devices. Partition interleaving is not
// compatible with ordered streaming.
func Stream[T any](ctx context.Context, devices []device.Device, o Options[T], consume func(Report[T]) error) error {
	if consume == nil || o.PartitionLimit != 0 {
		return fmt.Errorf("%w: stream requires a consumer and no partitions", ErrInvalid)
	}
	_, err := run(ctx, devices, o, consume)
	return err
}

func run[T any](ctx context.Context, devices []device.Device, o Options[T], consume func(Report[T]) error) (Report[T], error) {
	if err := validate(devices, &o); err != nil {
		return Report[T]{}, err
	}
	ordered := slices.Clone(devices)
	slices.SortStableFunc(ordered, device.Compare)
	runCtx, cancel := context.WithCancel(ctx)
	r := &runner[T]{o: o, cancel: cancel}
	runCtx, ordered = r.prepare(runCtx, ordered)

	var g errgroup.Group
	g.SetLimit(o.Workers)
	defer func() { cancel(); _ = g.Wait() }()
	var rep Report[T]
	var streamErr error
	if consume == nil {
		rep = r.submit(runCtx, &g, ordered)()
	} else if streamErr = r.stream(runCtx, &g, ordered, consume); streamErr != nil {
		cancel()
	}
	_ = g.Wait()
	if o.PartitionLimit > 0 {
		slices.SortStableFunc(rep.Results, func(a, b Result[T]) int { return device.Compare(a.Device, b.Device) })
	}
	rep.SinkErr = r.sinkErr
	rep.Interrupted = ctx.Err() != nil || r.callbackErr != nil
	switch {
	case r.callbackErr != nil:
		if errors.Is(r.sinkErr, r.callbackErr) {
			return rep, errors.Join(r.callbackErr, streamErr, ctx.Err())
		}
		return rep, errors.Join(r.callbackErr, r.sinkErr, streamErr, ctx.Err())
	case streamErr != nil:
		return rep, streamErr
	case r.sinkErr != nil:
		return rep, fmt.Errorf("batch: persist result: %w", r.sinkErr)
	case ctx.Err() != nil:
		return rep, ctx.Err()
	}
	return rep, nil
}

// Both execution modes share task deadlines, partition admission, progress
// observers and sink handling. The group completion signal protects only
// that group's results. Later work can still be in flight.
func (r *runner[T]) submit(ctx context.Context, g *errgroup.Group, group []device.Device) func() Report[T] {
	results := make([]Result[T], len(group))
	var ready sync.WaitGroup
	for i, d := range group {
		results[i] = Result[T]{Device: d.Clone(), State: StateSkipped}
		// Go blocks until a worker is free; a device not started before
		// cancellation stays skipped.
		if ctx.Err() != nil {
			r.completed(StateSkipped)
			continue
		}
		// Start the device deadline at submission. SetLimit can block
		// the submitting goroutine before this worker gets a turn.
		var deadline time.Time
		if r.o.Timeout > 0 {
			deadline = time.Now().Add(r.o.Timeout)
		}
		ready.Add(1)
		g.Go(func() error {
			defer ready.Done()
			// A device whose turn comes after cancellation stays skipped.
			if ctx.Err() == nil {
				results[i] = r.device(ctx, d, deadline)
			}
			r.completed(results[i].State)
			return nil
		})
	}

	return func() Report[T] {
		ready.Wait()
		return Report[T]{Results: results, Interrupted: ctx.Err() != nil}
	}
}

func (r *runner[T]) stream(ctx context.Context, g *errgroup.Group, ordered []device.Device, consume func(Report[T]) error) error {
	deliver := func(wait func() Report[T]) error {
		group := wait()
		// Preserve serialization with Started, Finished and Sink callbacks.
		r.mu.Lock()
		defer r.mu.Unlock()
		group.SinkErr = r.sinkErr
		return callConsumer(consume, group)
	}
	var previous func() Report[T]
	submitted := 0
	defer func() {
		if r.monitor != nil {
			for range len(ordered) - submitted {
				r.completed(StateSkipped)
			}
		}
	}()
	for group := range slices.Chunk(ordered, r.o.Workers) {
		current := r.submit(ctx, g, group)
		submitted += len(group)
		if previous != nil {
			if err := deliver(previous); err != nil {
				return errors.Join(err, ctx.Err())
			}
		}
		if r.o.Workers == 1 {
			if err := deliver(current); err != nil {
				return errors.Join(err, ctx.Err())
			}
		} else {
			previous = current
		}
	}
	if previous != nil {
		if err := deliver(previous); err != nil {
			return errors.Join(err, ctx.Err())
		}
	}
	return nil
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
	monitor Monitor
	o       Options[T]
	cancel  context.CancelFunc

	mu          sync.Mutex // serializes Sink and Events, guards sinkErr
	sinkErr     error
	stopOnce    sync.Once
	callbackErr error // read only after joining all workers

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

func (r *runner[T]) device(ctx context.Context, d device.Device, deadline time.Time) (res Result[T]) {
	res.Device = d.Clone()
	defer r.guard("worker callback", &res)
	res.Started = r.o.Now().UTC()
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
	r.started(d)
	r.attempts(work, &res)
	res.Duration = r.o.Now().Sub(res.Started)
	switch {
	case errors.Is(res.Err, ErrSkipped):
		res.State, res.Err = StateSkipped, nil
	case res.Err != nil:
		res.State, res.Codes = StateFailed, r.o.Classify(res.Err)
	default:
		res.State = StateSucceeded
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.o.Sink != nil {
		if err := r.persist(ctx, res); err != nil {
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
func (r *runner[T]) attempts(ctx context.Context, res *Result[T]) {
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
	for res.Attempts < limit {
		if res.Attempts > 0 {
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				res.Err = errors.Join(ctx.Err(), res.Err)
				return
			case <-t.C:
			}
			if backoff <= (1<<63-1)/2 {
				backoff *= 2
			}
		}
		if ctx.Err() != nil {
			if res.Attempts == 0 && errors.Is(ctx.Err(), context.Canceled) {
				res.Err = ErrSkipped
			} else {
				res.Err = errors.Join(ctx.Err(), res.Err)
			}
			return
		}
		// Commit the device result before calling a classifier or retry
		// policy. A faulty callback must not discard the previous attempt.
		res.Attempts++
		res.Value, res.Err = callTask(ctx, res.Device.Clone(), r.o.Task)
		if errors.Is(res.Err, errWorker) {
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(res.Err, context.DeadlineExceeded) {
			res.Err = errors.Join(ctx.Err(), res.Err)
			return
		}
		if res.Attempts == limit || res.Err == nil || errors.Is(res.Err, ErrSkipped) || ctx.Err() != nil ||
			!retryable(r.o.Classify(res.Err)) {
			return
		}
	}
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
