// Package budget limits the output retained by one operation and its nested reads.
// A service shares one Budget through the request context, never across requests.
package budget

import (
	"context"
	"net/netip"
	"sync"

	"golang.org/x/sync/semaphore"

	"github.com/gatework/netops/v2/failure"
)

// Limits are byte counts. Zero selects the service default for that field.
type Limits struct {
	Device  int64
	Request int64
	Result  int64
	// InFlight bounds the combined maximum of active exchanges. It is
	// independent of cumulative retained bytes and defaults to Request.
	InFlight int64
}

// Budget accounts for raw captures separately from encoded operator results.
// It is safe for concurrent use. Construct it with New.
type Budget struct {
	mu          sync.Mutex
	limits      Limits
	used        map[netip.Addr]int64
	raw, result int64
	inFlight    *semaphore.Weighted
}

// New creates a request budget. The defaults are 128 MiB per device,
// 256 MiB of raw output across the request and 32 MiB of encoded results.
func New(l Limits) (*Budget, error) {
	if l.Device < 0 || l.Request < 0 || l.Result < 0 || l.InFlight < 0 {
		return nil, failure.New(failure.CodeInvalid, "budget")
	}
	if l.Device == 0 {
		l.Device = 128 << 20
	}
	if l.Request == 0 {
		l.Request = 256 << 20
	}
	if l.Result == 0 {
		l.Result = 32 << 20
	}
	if l.InFlight == 0 {
		l.InFlight = l.Request
	}
	return &Budget{limits: l, used: make(map[netip.Addr]int64), inFlight: semaphore.NewWeighted(l.InFlight)}, nil
}

type key struct{}

// WithContext installs b unless the caller already supplied a budget.
// Nested work cannot reset its outer allowance.
func WithContext(ctx context.Context, b *Budget) context.Context {
	if b == nil || FromContext(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, b)
}

// FromContext returns nil if the application did not enable limits.
func FromContext(ctx context.Context) *Budget {
	b, _ := ctx.Value(key{}).(*Budget)
	return b
}

// Remaining reports the most that one command may read now. Charge atomically
// checks again before admitting the output, as other devices may have progressed.
func (b *Budget) Remaining(host netip.Addr) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return min(b.limits.Request-b.raw, b.limits.Device-b.used[host.Unmap()])
}

// Acquire reserves capacity for one exchange, waiting until enough space is
// available or ctx ends. Use the returned limit for both pending input and
// output. Charge retained bytes before releasing. Do not acquire recursively.
func (b *Budget) Acquire(ctx context.Context, host netip.Addr, maximum int64) (limit int64, release func(), err error) {
	return b.reserve(ctx, host, maximum, true)
}

// TryAcquire reserves without waiting. Use it for a second connection made
// while another resource is held, such as an SFTP transfer on a CLI session.
func (b *Budget) TryAcquire(ctx context.Context, host netip.Addr, maximum int64) (limit int64, release func(), err error) {
	return b.reserve(ctx, host, maximum, false)
}

// Charge admits one response. Rejected bytes must not be published.
func (b *Budget) Charge(ctx context.Context, host netip.Addr, n int64) error {
	if n < 0 {
		return failure.New(failure.CodeInvalid, "budget")
	}
	host = host.Unmap()
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.limits.Request-b.raw || n > b.limits.Device-b.used[host] {
		return failure.New(failure.CodeLimit, "capture").Because("output_budget")
	}
	b.used[host] += n
	b.raw += n
	for t, _ := ctx.Value(trackKey{}).(*tracker); t != nil; t = t.parent {
		if t.b == b && t.host == host {
			t.paid += n
		}
	}
	return nil
}

// ResultRemaining reports the remaining encoded result allowance.
func (b *Budget) ResultRemaining() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limits.Result - b.result
}

// ChargeResult counts each operator response once, including nested invocations.
func (b *Budget) ChargeResult(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || n > b.limits.Result-b.result {
		return failure.New(failure.CodeLimit, "operator").Because("result_budget")
	}
	b.result += n
	return nil
}

func (b *Budget) reserve(ctx context.Context, host netip.Addr, maximum int64, wait bool) (int64, func(), error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if maximum <= 0 {
		return 0, nil, failure.New(failure.CodeInvalid, "budget: exchange limit")
	}
	n := min(maximum, b.limits.InFlight, b.Remaining(host))
	if n == 0 {
		return 0, nil, failure.New(failure.CodeLimit, "capture").Because("output_budget")
	}
	if wait {
		if err := b.inFlight.Acquire(ctx, n); err != nil {
			return 0, nil, err
		}
	} else if !b.inFlight.TryAcquire(n) {
		return 0, nil, failure.New(failure.CodeBusy, "capture").Because("in_flight_budget")
	}
	// Another device may have finished and charged output while we waited.
	limit := min(n, b.Remaining(host))
	if limit == 0 {
		b.inFlight.Release(n)
		return 0, nil, failure.New(failure.CodeLimit, "capture").Because("output_budget")
	}
	if n > limit {
		b.inFlight.Release(n - limit)
	}
	return limit, sync.OnceFunc(func() { b.inFlight.Release(limit) }), nil
}

type trackKey struct{}
type tracker struct {
	parent *tracker
	b      *Budget
	host   netip.Addr
	paid   int64
}

// Track verifies a collector’s charges. Pass the returned context to the collector,
// then submit each response size to the returned function in capture order.
// Bytes already charged by a nested connector count only once.
func Track(ctx context.Context, host netip.Addr) (context.Context, func(int64) error) {
	b := FromContext(ctx)
	if b == nil {
		return ctx, func(int64) error { return nil }
	}
	parent, _ := ctx.Value(trackKey{}).(*tracker)
	t := &tracker{parent: parent, b: b, host: host.Unmap()}
	return context.WithValue(ctx, trackKey{}, t), func(n int64) error {
		if n < 0 {
			return failure.New(failure.CodeInvalid, "budget")
		}
		b.mu.Lock()
		paid := min(n, t.paid)
		t.paid -= paid
		b.mu.Unlock()
		return b.Charge(ctx, host, n-paid)
	}
}
