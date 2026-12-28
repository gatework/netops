package ops_test

import (
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestRefreshMixedFallbackIsAttemptOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := devices(1)
	d := target[0]
	old := t0.Add(-time.Hour)
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, capture.Capture{Host: d.Mgmt, DeviceKey: cache.DeviceKey(d, ""), Outputs: []capture.Output{
		{Command: "show clients", Raw: "old clients", RecordedAt: old},
		{Command: "show absent", Raw: "old peers", RecordedAt: old},
	}}); err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(1)
	result, err := ops.Refresh(ctx, ops.RefreshRequest{
		Devices: target, Dimensions: []evidence.Dimension{"scope"},
		Probes: ops.CommandSet{"scope": {"show clients", "show absent"}}, Dialer: dialer, Snapshots: st,
		Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute}, Now: func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	members, err := environment.ReceiptMembers(result.Receipts, result.Captures)
	if err != nil || len(members) != 1 {
		t.Fatal(err)
	}
	dim := members[0].Receipt.Dimensions[0]
	if len(dim.Commands) != 2 || dim.Source != cache.SourceCollected || dim.Commands[0].Source != cache.SourceCollected || !dim.HasFallback() {
		t.Fatal("expected one live and one fallback command")
	}
	root := t.TempDir()
	c := environment.Collection{ID: "mixed", Module: "unit", Started: t0, Finished: t0, Devices: members}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := environment.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	rows, err := environment.CurrentDimensions(ctx, path, "lab", "unit", nil, nil)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if rows[0].CollectionID != "" || rows[0].AttemptID != "mixed" || rows[0].Source != cache.SourceFallback {
		t.Errorf("current promoted coalesced fallback to valid observation: %+v", rows[0])
	}
}
