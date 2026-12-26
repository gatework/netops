package budget_test

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gatework/netops/budget"
	"github.com/gatework/netops/failure"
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
