package batch

import (
	"context"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// A callback can run in a worker goroutine, outside the caller's recovery
// boundary. Never include its panic value in reports or replay a callback.
func callbackError(stage string) error {
	return failure.New(failure.CodeInternal, "batch: "+stage).Because("callback_panic")
}

func (r *runner[T]) stopCallback(err error) {
	r.stopOnce.Do(func() {
		r.callbackErr = err
		r.cancel()
	})
}

// A completed device operation keeps its real outcome even if its observer
// fails. Before an outcome exists, record an internal failure, not a retry.
func (r *runner[T]) guard(stage string, res *Result[T]) {
	if recover() == nil {
		return
	}
	err := callbackError(stage)
	r.stopCallback(err)
	if res != nil && res.State == "" {
		res.State, res.Codes = StateFailed, []failure.Code{failure.CodeInternal}
		res.Err = failure.Wrap(failure.CodeInternal, "batch: "+stage, res.Err).Because("callback_panic")
	}
}

func (r *runner[T]) prepare(ctx context.Context, ordered []device.Device) (work context.Context, targets []device.Device) {
	work, targets = ctx, ordered
	defer r.guard("setup", nil)
	if m, ok := ctx.Value(monitorKey{}).(Monitor); ok {
		if d := m.DeviceTimeout(); d > 0 && (r.o.Timeout == 0 || r.o.Timeout > d) {
			r.o.Timeout = d
		}
		if ctx.Value(taskKey{}) == nil {
			m.Plan(len(ordered))
			r.monitor = m
			work = context.WithValue(ctx, taskKey{}, true)
		}
	}
	r.o.Events = observeBatch(work, len(ordered), r.o.Events)
	if r.o.PartitionLimit > 0 {
		targets = r.partitions(ordered)
	}
	return work, targets
}

func (r *runner[T]) started(d device.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.monitor != nil {
		r.monitor.Start()
	}
	if r.o.Events.Started != nil {
		r.o.Events.Started(d.Clone())
	}
}

func (r *runner[T]) completed(state State) {
	if r.monitor != nil {
		defer r.guard("monitor", nil)
		r.monitor.Finish(state)
	}
}

func (r *runner[T]) persist(ctx context.Context, res Result[T]) (err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.o.SinkTimeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			err = callbackError("sink")
			r.stopCallback(err)
		}
	}()
	return r.o.Sink(ctx, r.callbackResult(res))
}

func callConsumer[T any](consume func(Report[T]) error, group Report[T]) (err error) {
	defer func() {
		if recover() != nil {
			err = callbackError("consumer")
		}
	}()
	return consume(group)
}
