package ops_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/gatework/netops/budget"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/ops"
	"github.com/gatework/netops/store/snapshot"
)

type legacyCollector struct {
	host   netip.Addr
	nested bool
}

func (s legacyCollector) Collect(ctx context.Context, commands []string) (capture.Capture, error) {
	c := capture.Capture{Host: s.host}
	for _, name := range commands {
		if s.nested {
			if err := budget.FromContext(ctx).Charge(ctx, s.host, int64(len(name))); err != nil {
				return c, err
			}
		}
		c.Outputs = append(c.Outputs, capture.Output{Command: name, Raw: name, RecordedAt: t0})
	}
	return c, nil
}

type nativeCollector struct {
	legacyCollector
	called bool
}

func (s *nativeCollector) CollectBounded(ctx context.Context, commands []string, b *budget.Budget) (capture.Capture, error) {
	s.called = true
	if b != budget.FromContext(ctx) {
		return capture.Capture{}, failure.New(failure.CodeProtocol, "budget")
	}
	return s.Collect(ctx, commands)
}

func TestCollectorBudget(t *testing.T) {
	t.Parallel()
	d := devices(1)[0]
	for _, name := range []string{"legacy", "nested", "native", "unlimited"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := budget.New(budget.Limits{Device: 5})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			collector := &nativeCollector{legacyCollector: legacyCollector{host: d.Mgmt, nested: name == "nested" || name == "native"}}
			var s ops.Session = collector.legacyCollector
			if name == "native" || name == "unlimited" {
				s = collector
			}
			if name != "unlimited" {
				ctx = budget.WithContext(ctx, b)
			}
			got, err := ops.RunProbes(ctx, s, d, []ops.ProbeStage{{Commands: []string{"abc"}}, {Commands: []string{"de", "f"}}})
			if collector.called != (name == "native") {
				t.Error("wrong optional interface")
			}
			if name == "unlimited" {
				if err != nil || len(got.Outputs) != 3 {
					t.Fatalf("unlimited: %+v %v", got, err)
				}
				return
			}
			if failure.Primary(err) != failure.CodeLimit || len(got.Outputs) != 2 || got.Outputs[1].Raw != "de" || b.Remaining(d.Mgmt) != 0 {
				t.Fatalf("limit: %+v, %v, %d remaining", got, err, b.Remaining(d.Mgmt))
			}
		})
	}
}

type optionalBudgetSession struct{ attributedSession }

func (s optionalBudgetSession) Open(ctx context.Context, _ device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	return fn(ctx, s), nil
}
func (s optionalBudgetSession) Collect(_ context.Context, commands []string) (capture.Capture, error) {
	return capture.Capture{Outputs: []capture.Output{{Command: commands[0], Raw: "abc", RecordedAt: t0}}}, nil
}

func TestOptionalOutputBudget(t *testing.T) {
	t.Parallel()
	b, err := budget.New(budget.Limits{Request: 5})
	if err != nil {
		t.Fatal(err)
	}
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ds := devices(1)
	got, err := ops.Refresh(budget.WithContext(t.Context(), b), ops.RefreshRequest{
		Devices: ds, Probes: optionalPlan{probes}, Dimensions: []evidence.Dimension{"clients"}, Snapshots: st, Dialer: optionalBudgetSession{},
		Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute},
	})
	if failure.Primary(err) != failure.CodeLimit || len(got.Captures) != 1 || len(got.Captures[0].Outputs) != 1 || got.Receipts[0].Failure != failure.CodeLimit {
		t.Fatalf("supplementary budget: %+v %v", got.Receipts, err)
	}
	c, ok, err := st.Load(t.Context(), ds[0].Mgmt)
	if err != nil || !ok || len(c.Outputs) != 1 || c.Outputs[0].Command != "show clients" {
		t.Fatal("over-limit output persisted", err)
	}
}
