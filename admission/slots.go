package admission

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/gatework/netops/v2/store/disk"
)

// A detached persistence context retains job values, but cannot extend the
// lifetime of new admissions. Keep the original cancellation and deadline for
// new work only. Existing permits can still finish and release during cleanup.
func bindLifetime(lifetime context.Context) func(context.Context) (context.Context, context.CancelFunc) {
	return func(ctx context.Context) (context.Context, context.CancelFunc) {
		if ctx.Done() == lifetime.Done() {
			return ctx, func() {}
		}
		var stopDeadline context.CancelFunc
		if d, ok := lifetime.Deadline(); ok {
			ctx, stopDeadline = context.WithDeadline(ctx, d)
		}
		ctx, cancel := context.WithCancelCause(ctx)
		end := func() {
			// Let the matching (or shorter) deadline fire itself. Racing it
			// with cancel would turn a timeout into context.Canceled.
			if stopDeadline == nil || !errors.Is(lifetime.Err(), context.DeadlineExceeded) {
				cancel(context.Cause(lifetime))
			}
		}
		var stop func() bool
		if lifetime.Err() != nil {
			end() // AfterFunc is asynchronous, even for an already closed job.
		} else {
			stop = context.AfterFunc(lifetime, end)
		}
		return ctx, func() {
			if stop != nil {
				stop()
			}
			cancel(nil)
			if stopDeadline != nil {
				stopDeadline()
			}
		}
	}
}

// DeviceContext applies the command's device timeout once, including queue
// admission and login. A shorter deadline set by the caller always wins.
func DeviceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	j := currentJob(ctx)
	if j == nil {
		return ctx, func() {}
	}
	ctx, stop := j.bind(ctx)
	if j.timeout == 0 {
		return ctx, stop
	}
	ctx, cancel := context.WithTimeout(ctx, j.timeout)
	return ctx, func() { cancel(); stop() }
}

// Permit belongs to one login attempt and its resulting terminal. Its lifetime
// ends with the terminal, not with the possibly shorter-lived Dial context.
type Permit struct {
	job                 *job
	module, environment io.Closer
	// Protected by job.mu.
	ready, released bool
	once            sync.Once
}

// Waiting marks time spent in a host or per-device limiter before Acquire.
// It returns a callback to end that interval, including on cancellation.
func Waiting(ctx context.Context) func() {
	if j := currentJob(ctx); j != nil {
		j.update(func(s *Snapshot) { s.Waiting++ })
		return func() { j.update(func(s *Snapshot) { s.Waiting-- }) }
	}
	return func() {}
}

// Acquire waits for a command, module and environment slot. Without a job the
// nil permit is intentional and its Ready and Release methods are safe.
func Acquire(ctx context.Context) (*Permit, error) {
	j := currentJob(ctx)
	if j == nil {
		return nil, nil //nolint:nilnil // unmanaged callers have no permit to release
	}
	ctx, cancel := j.bind(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	done := Waiting(ctx)
	defer done()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case j.slots <- struct{}{}:
	}
	p, err := j.reserve(ctx)
	if err != nil {
		<-j.slots
		return nil, err
	}
	j.update(func(s *Snapshot) {
		s.Active++
		s.Peak = max(s.Peak, s.Active)
	})
	return p, nil
}

// Ready marks a successfully logged-in terminal before handing it off.
func (p *Permit) Ready() {
	if p != nil {
		p.job.update(func(s *Snapshot) {
			if !p.ready && !p.released {
				p.ready = true
				s.Online++
			}
		})
	}
}

// Release relinquishes all three slots on failed login, disconnect or close.
func (p *Permit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		j := p.job
		j.update(func(s *Snapshot) {
			p.released = true
			s.Active--
			if p.ready {
				s.Online--
			}
		})
		_ = p.environment.Close()
		_ = p.module.Close()
		<-j.slots
		select {
		case j.wake <- struct{}{}:
		default:
		}
	})
}

// Only the head waiter scans file locks. A busy environment must never
// monopolize a module slot while waiting. Locally released sessions wake the
// head immediately. The timer covers another process exiting or releasing.
func (j *job) reserve(ctx context.Context) (*Permit, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case j.scan <- struct{}{}:
	}
	defer func() { <-j.scan }()
	s := j.snapshot()
	var retry *time.Timer
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, err := j.tryPermit(ctx, s)
		if p != nil || err != nil {
			return p, err
		}
		const delay = 80 * time.Millisecond
		if retry == nil {
			retry = time.NewTimer(delay)
			defer retry.Stop()
		} else {
			retry.Reset(delay)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-j.wake:
		case <-retry.C:
		}
	}
}

func (j *job) tryPermit(ctx context.Context, s Snapshot) (*Permit, error) {
	mod, ok, err := j.try(ctx, "module-"+s.Module+"-", max(s.Parallel, s.ModuleParallel), &j.nextModule)
	if !ok || err != nil {
		return nil, err
	}
	env, ok, err := j.try(ctx, "env-", s.MaxParallel, &j.nextEnv)
	if ok {
		// Recheck both sources after disk I/O. A detached context's
		// asynchronous cancellation callback may not have run yet.
		if err = ctx.Err(); err == nil {
			err = j.lifetimeErr()
		}
		if err == nil {
			return &Permit{job: j, module: mod, environment: env}, nil
		}
		_ = env.Close()
	}
	_ = mod.Close()
	return nil, err
}

// Reuse numbered files. Kernel locks disappear on process exit, even on a
// crash. An explicit increase widens the prefix visible to that command only.
func (j *job) try(ctx context.Context, prefix string, n int, next *int) (io.Closer, bool, error) {
	for range n {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		path := filepath.Join(j.dir, prefix+strconv.Itoa(*next)+".lock")
		*next = (*next + 1) % n
		lock, err := disk.TryLock(path)
		if lock != nil || err != nil {
			return lock, lock != nil, err
		}
	}
	return nil, false, nil
}

// CommandSent records the initial wire write and returns the callback that
// marks the end of the exchange, including timeout and disconnect.
func (p *Permit) CommandSent() func() {
	p.job.update(func(s *Snapshot) {
		s.Commands++
		s.InFlight++
		s.PeakInFlight = max(s.PeakInFlight, s.InFlight)
	})
	return func() { p.job.update(func(s *Snapshot) { s.InFlight-- }) }
}
