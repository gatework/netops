package admission_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/admission"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/failure"
)

func TestDetachedJobCannotAcquire(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancelCause(t.Context())
		reason := errors.New("round interrupted")
		defer cancel(reason)
		ctx, finish, err := admission.Begin(parent, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer finish()
		p := take(ctx, t)
		p.Ready()
		done := p.CommandSent()
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		device, release := admission.DeviceContext(cleanup)
		defer release()
		waiter := make(chan error, 1)
		go func() {
			extra, err := admission.Acquire(cleanup)
			extra.Release()
			waiter <- err
		}()
		synctest.Wait()
		if s, _ := admission.Current(ctx); s.Waiting != 1 {
			t.Fatalf("no pending admission: %+v", s)
		}
		cancel(reason)
		synctest.Wait()
		if err := <-waiter; !errors.Is(err, context.Canceled) || !errors.Is(context.Cause(device), reason) {
			t.Fatalf("lost cancellation: waiter=%v device=%v", err, context.Cause(device))
		}
		done()
		p.Release()
		persist := batch.Persisting(cleanup)
		if cleanup.Err() != nil {
			t.Fatalf("detached cleanup interrupted: %v", cleanup.Err())
		}
		persist()
		rejectAdmission(cleanup, t, context.Canceled)
		finish()
		rejectAdmission(cleanup, t, context.Canceled)
		s, _ := admission.Current(ctx)
		if s.State != "cancelled" || s.Active+s.Online+s.Waiting+s.Persisting+s.InFlight != 0 {
			t.Fatalf("unfinished cleanup: %+v", s)
		}
	})
}

func rejectAdmission(ctx context.Context, t *testing.T, want error) {
	t.Helper()
	p, err := admission.Acquire(ctx)
	if p != nil || !errors.Is(err, want) {
		p.Release()
		t.Fatalf("permit=%v err=%v, want %v", p, err, want)
	}
}

func TestDetachedJobDeadline(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		ctx, finish, err := admission.Begin(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer finish()
		cleanup := context.WithoutCancel(ctx)
		p := take(ctx, t)
		defer p.Release()
		rejectAdmission(cleanup, t, context.DeadlineExceeded)
		p.Release()
		rejectAdmission(cleanup, t, context.DeadlineExceeded)
	})
}

func TestConcurrentPolicyRegistration(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	cfg.Publication = ""
	second := cfg
	second.MaxParallel++
	gate := make(chan struct{})
	replies := make(chan error, 2)
	var wg sync.WaitGroup
	for _, choice := range []admission.Config{cfg, second} {
		wg.Go(func() {
			_, finish, err := admission.Begin(t.Context(), choice)
			replies <- err
			if err == nil {
				<-gate
				finish()
			}
		})
	}
	one, two := <-replies, <-replies
	close(gate)
	wg.Wait()
	if (one == nil) == (two == nil) || failure.Reason(errors.Join(one, two)) != "environment_limit_conflict" {
		t.Fatalf("differing policies admitted together: %v and %v", one, two)
	}
	job, finish := start(t, cfg)
	next := cfg
	next.ModuleParallel++
	if _, _, err := admission.Begin(t.Context(), next); failure.Reason(err) != "module_limit_conflict" || failure.Primary(err) != failure.CodeBusy {
		t.Fatalf("inconsistent module threshold: %v", err)
	}
	finish()
	rejectAdmission(context.WithoutCancel(job), t, context.Canceled)
	start(t, next)
}
