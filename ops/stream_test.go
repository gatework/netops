package ops_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

type slowFirst struct {
	ops.Dialer
	third chan struct{}
}

func (s slowFirst) Open(ctx context.Context, d device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	switch d.ID {
	case "sw1":
		select {
		case <-s.third:
		case <-ctx.Done():
			return ctx.Err(), nil
		}
	case "sw3":
		close(s.third)
	}
	return s.Dialer.Open(ctx, d, fn)
}

func TestReadLiveRollingWindow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dialer, peers := lab(5)
	peers["sw4"].Unreachable = true
	targets := devices(5)
	var plans, progress []int
	var order []string
	var started, finished int
	ctx = batch.Observe(ctx, func(done, total int) {
		if total != len(targets) {
			t.Errorf("total=%d", total)
		}
		progress = append(progress, done)
	})
	req := ops.RefreshRequest{
		Devices: targets, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Snapshots: store,
		Workers: 2, Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Hour}, Dialer: slowFirst{dialer, make(chan struct{})},
		OnPlan: func(n int) { plans = append(plans, n) },
		Events: batch.Events[capture.Capture]{Started: func(device.Device) { started++ }, Finished: func(batch.Result[capture.Capture]) { finished++ }},
	}
	err = ops.Read(ctx, req, func(group ops.Refreshed) error {
		if len(group.Receipts) > 2 || len(group.Freshness) != len(group.Receipts) {
			t.Fatalf("unbounded or incomplete delivery: %+v", group)
		}
		if len(order) == 0 && started > 4 {
			t.Errorf("third group started before first delivery: %d", started)
		}
		for i, receipt := range group.Receipts {
			order = append(order, receipt.Device.ID)
			if receipt.Device.ID != group.Freshness[i].Device.ID {
				t.Fatal("out-of-order freshness")
			}
			if (receipt.Device.ID == "sw4") != (receipt.Failure == failure.CodeUnreachable) {
				t.Errorf("receipt=%+v", receipt)
			}
		}
		return nil
	})
	if failure.Primary(err) != failure.CodeUnreachable || ctx.Err() != nil || !slices.Equal(plans, []int{5}) || !slices.Equal(progress, []int{0, 1, 2, 3, 4, 5}) || !slices.Equal(order, []string{"sw1", "sw2", "sw3", "sw4", "sw5"}) || started != 5 || finished != 5 {
		t.Errorf("err=%v plans=%v progress=%v delivery=%v started=%d finished=%d", err, plans, progress, order, started, finished)
	}
}

func TestReadLiveStopsAfterConsumerError(t *testing.T) {
	t.Parallel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(8)
	req := ops.RefreshRequest{Devices: devices(8), Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Snapshots: store, Workers: 2, Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Hour}, Dialer: dialer}
	calls := 0
	stop := errors.New("consumer failed")
	err = ops.Read(t.Context(), req, func(ops.Refreshed) error { calls++; return stop })
	if !errors.Is(err, stop) || calls != 1 || dialer.Opens() > 4 {
		t.Fatalf("continued after consumer error: %v, calls=%d opens=%d", err, calls, dialer.Opens())
	}
}
