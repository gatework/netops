package ops_test

import (
	"context"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestConflictingAttemptCannotReplaceOrReuseTrustedEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []cache.Mode{cache.ModeLive, cache.ModeAuto} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			d := devices(1)[0]
			st, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s := &identityPeer{identity: cache.IdentityMatched, now: t0}
			req := ops.RefreshRequest{
				Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
				Snapshots: st, Dialer: s, Now: func() time.Time { return s.now },
				Policy: cache.Policy{Mode: mode, DefaultTTL: time.Minute},
			}
			first, err := ops.Refresh(t.Context(), req)
			if err != nil || len(first.Captures) != 1 {
				t.Fatalf("initial capture: %+v %v", first, err)
			}
			s.identity, s.now = cache.IdentityMismatch, t0.Add(time.Hour)
			req.OnCapture = func(context.Context, device.Device, capture.Capture) error {
				t.Error("conflicting evidence reached capture callback")
				return nil
			}
			got, err := ops.Refresh(t.Context(), req)
			if len(got.Captures) != 0 || len(got.Receipts) != 1 || !got.Receipts[0].IdentityConflict() ||
				got.Receipts[0].Failure != failure.CodeDrifted || got.Receipts[0].Source != cache.SourceUnavailable || got.Receipts[0].Stored {
				t.Fatalf("conflicting attempt: %+v %v", got, err)
			}
			if _, err := cache.AlignCommands(got.Receipts[0], nil); err != nil || got.Receipts[0].Identity != cache.IdentityMismatch {
				t.Fatalf("conflict proof not replayable: %+v %v", got.Receipts[0], err)
			}
			status, ok, err := st.Status(t.Context(), d.Mgmt)
			if err != nil || !ok || !status.LastSuccess.Equal(t0) || !status.LastAttempt.Equal(s.now) ||
				status.Failure != failure.CodeDrifted || status.Receipt == nil || !status.Receipt.IdentityConflict() {
				t.Fatalf("status: %+v %v", status, err)
			}
			req.Policy.Mode = cache.ModeOffline
			replay, err := ops.Refresh(t.Context(), req)
			if err != nil || len(replay.Captures) != 1 || replay.Captures[0].Outputs[0].CollectionID != first.Captures[0].Outputs[0].CollectionID || s.calls != 1 {
				t.Fatalf("old evidence lost: %+v %v", replay, err)
			}
		})
	}
}

func TestPartialConflictCannotReachSnapshotOrProjection(t *testing.T) {
	t.Parallel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dev := devices(1)[0]
	// Only one probe reports the mismatch. The complete-looking sibling
	// came from the same exchange and must not be credited either.
	dial := attributedSession{capture.Capture{Outputs: []capture.Output{
		{Command: "show clients", RecordedAt: t0, Raw: "clients"},
		{Command: "show aps", RecordedAt: t0, Raw: "aps", Identity: cache.IdentityMismatch},
	}}}
	report, err := ops.Collect(t.Context(), ops.CollectRequest{
		Devices: []device.Device{dev}, Dimensions: []evidence.Dimension{"clients", "aps"},
		Probes: ops.ProbeTable{"clients": "show clients", "aps": "show aps"}, Dialer: dial, Snapshots: store,
		OnCapture: func(context.Context, device.Device, capture.Capture) error {
			t.Error("conflicting response reached projections")
			return nil
		},
	})
	if err != nil || !report.Failed() || len(report.Results) != 1 || !report.Results[0].Value.Empty() || failure.Primary(report.Results[0].Err) != failure.CodeDrifted {
		t.Fatalf("conflicting collection: %+v %v", report, err)
	}
	if _, ok, err := store.Load(t.Context(), dev.Mgmt); err != nil || ok {
		t.Fatalf("snapshot overwritten, present %t, err %v", ok, err)
	}
}
