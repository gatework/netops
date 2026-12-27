package snapshot_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestCommandMergeDecisions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"full", "selective"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			d := device.Device{ID: "leaf", Mgmt: host, Platform: "h3c"}
			inv, _ := device.New([]device.Device{d})
			fleet := snapshot.NewFleet(t.TempDir(), inv)
			old := capture.Capture{Host: host, Outputs: []capture.Output{
				{Command: "same", Raw: "unchanged", RecordedAt: t0},
				{Command: "keep", Raw: "current", RecordedAt: t0},
				{Command: "late", Raw: "current", RecordedAt: t0},
			}}
			merge := func(ctx context.Context, c capture.Capture) (cache.MergeReport, error) {
				if mode == "selective" {
					return fleet.MergeCommandsReport(ctx, c)
				}
				_, r, err := fleet.MergeReport(ctx, c)
				return r, err
			}
			if r, err := merge(t.Context(), old); err != nil || !r.Stored() {
				t.Fatalf("first write %v: %v", r, err)
			}
			attempt := capture.Capture{Host: host, Outputs: []capture.Output{
				{Command: "same", Raw: "unchanged", RecordedAt: t0.In(time.FixedZone("offset", 3600))},
				{Command: "late", Raw: "delayed", RecordedAt: t0.Add(-time.Nanosecond)},
				{Command: "keep", Failure: failure.CodeTimeout, RecordedAt: t0.Add(time.Hour)},
				{Command: "new", Raw: "ok", RecordedAt: t0},
				{Command: "new", Raw: "ok", RecordedAt: t0},
			}}
			want := cache.MergeReport{
				{Command: "same", Outcome: cache.MergeIdentical},
				{Command: "late", Outcome: cache.MergeSuperseded},
				{Command: "keep", Outcome: cache.MergeRetainedSuccess},
				{Command: "new", Outcome: cache.MergeSuperseded},
				{Command: "new", Outcome: cache.MergePersisted},
			}
			report, err := merge(t.Context(), attempt)
			if err != nil || report.Stored() || !slices.Equal(report, want) {
				t.Fatalf("decisions %v: %v", report, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			report, err = merge(ctx, attempt)
			if !errors.Is(err, context.Canceled) || report.Stored() || len(report) != len(attempt.Outputs) {
				t.Fatalf("cancelled commit %v: %v", report, err)
			}
			for _, m := range report {
				if m.Outcome != cache.MergeFailed {
					t.Fatalf("false persisted claim %v", m)
				}
			}
		})
	}
}

func TestInitialMergeReportsStoredExecutions(t *testing.T) {
	t.Parallel()
	fresh := capture.Capture{Host: host, Outputs: []capture.Output{
		{Command: "repeat", Raw: "one", RecordedAt: t0},
		{Command: "repeat", Raw: "two", RecordedAt: t0.Add(time.Second)},
	}}
	for _, selective := range []bool{false, true} {
		d := device.Device{ID: "leaf", Mgmt: host, Platform: "h3c"}
		inv, _ := device.New([]device.Device{d})
		var err error
		fleet := snapshot.NewFleet(t.TempDir(), inv)
		want := cache.MergeReport{{Command: "repeat", Outcome: cache.MergePersisted}, {Command: "repeat", Outcome: cache.MergePersisted}}
		count := 2
		var got cache.MergeReport
		if selective {
			got, err = fleet.MergeCommandsReport(t.Context(), fresh)
			want[0].Outcome = cache.MergeSuperseded
			count = 1
		} else {
			_, got, err = fleet.MergeReport(t.Context(), fresh)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("selective %t got %v: %v", selective, got, err)
		}
		loaded, ok, err := fleet.Load(t.Context(), host)
		if err != nil || !ok || len(loaded.Outputs) != count || loaded.Outputs[count-1].Raw != "two" {
			t.Fatalf("selective %t, %d persisted outputs: %v", selective, len(loaded.Outputs), err)
		}
	}
}
