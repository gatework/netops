package budget_test

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/failure"
)

func TestShared(t *testing.T) {
	b, err := budget.New(budget.Limits{Device: 5, Request: 8, Result: 4})
	if err != nil {
		t.Fatal(err)
	}
	ctx := budget.WithContext(t.Context(), b)
	h := netip.MustParseAddr("::ffff:192.0.2.1")
	inner, finish := budget.Track(ctx, h)
	if err := b.Charge(inner, h.Unmap(), 3); err != nil {
		t.Fatal(err)
	}
	if err := finish(4); err != nil || b.Remaining(h) != 1 {
		t.Fatal("double charged", err)
	}
	if failure.Primary(finish(2)) != failure.CodeLimit {
		t.Fatal("exceeded device budget")
	}
	other, _ := budget.New(budget.Limits{})
	if budget.FromContext(budget.WithContext(ctx, other)) != b {
		t.Fatal("nested budget reset")
	}
	if b.ChargeResult(4) != nil || failure.Primary(b.ChargeResult(1)) != failure.CodeLimit {
		t.Fatal("result budget")
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			if b.Charge(ctx, netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 2)}), 1) == nil {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 4 || b.Remaining(h) != 0 {
		t.Fatalf("request overspend: %d", accepted.Load())
	}
}

func TestDefaultAndInvalid(t *testing.T) {
	if _, err := budget.New(budget.Limits{Result: -1}); failure.Primary(err) != failure.CodeInvalid {
		t.Fatal(err)
	}
	b, err := budget.New(budget.Limits{})
	if err != nil || b.Remaining(netip.Addr{}) != 128<<20 || b.ResultRemaining() != 32<<20 {
		t.Fatal("defaults")
	}
}

func TestInFlightIsSeparateFromRetained(t *testing.T) {
	t.Parallel()
	b, err := budget.New(budget.Limits{Device: 20, Request: 16, InFlight: 8})
	if err != nil {
		t.Fatal(err)
	}
	h := netip.MustParseAddr("192.0.2.9")
	n, release, err := b.Acquire(t.Context(), h, 12)
	if err != nil || n != 8 || b.Remaining(h) != 16 {
		t.Fatalf("reserve %d, %v", n, err)
	}
	if _, _, err := b.TryAcquire(t.Context(), h, 1); failure.Primary(err) != failure.CodeBusy {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := b.Acquire(ctx, h, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := b.Charge(t.Context(), h, 13); err != nil {
		t.Fatal(err)
	}
	release()
	release()
	n, release, err = b.TryAcquire(t.Context(), h, 8)
	if err != nil || n != 3 {
		t.Fatalf("reserve after charge %d, %v", n, err)
	}
	release()
	if _, err := budget.New(budget.Limits{InFlight: -1}); failure.Primary(err) != failure.CodeInvalid {
		t.Fatal(err)
	}
}

func TestWaitingExchangeRechecksBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, err := budget.New(budget.Limits{Request: 8, InFlight: 8})
		if err != nil {
			t.Fatal(err)
		}
		h := netip.MustParseAddr("192.0.2.12")
		_, release, err := b.Acquire(t.Context(), h, 8)
		if err != nil {
			t.Fatal(err)
		}
		var next int64
		go func() {
			n, done, err := b.Acquire(t.Context(), h.Next(), 8)
			if err != nil {
				t.Error(err)
				return
			}
			defer done()
			next = n
		}()
		synctest.Wait()
		if next != 0 {
			t.Fatal("overcommitted")
		}
		if err := b.Charge(t.Context(), h, 5); err != nil {
			t.Fatal(err)
		}
		release()
		synctest.Wait()
		if next != 3 {
			t.Fatalf("admitted %d, want 3", next)
		}
	})
}
