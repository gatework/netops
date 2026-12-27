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

func TestPlannedProbeReuseNeedsFrozenReadCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		mode      cache.Mode
		frozen    bool
		backoff   bool
		noDialer  bool
		wantCalls int
		source    cache.Source
		code      failure.Code
	}{
		{name: "auto rediscovers dependencies", mode: cache.ModeAuto, wantCalls: 2, source: cache.SourceCollected},
		{name: "offline prefix is diagnostic only", mode: cache.ModeOffline, source: cache.SourceStored, code: failure.CodeIncomplete},
		{name: "offline full profile", mode: cache.ModeOffline, frozen: true, source: cache.SourceStored},
		{name: "auto full profile", mode: cache.ModeAuto, frozen: true, source: cache.SourceReused},
		{name: "backoff protects device", mode: cache.ModeAuto, backoff: true, source: cache.SourceUnavailable, code: failure.CodeTimeout},
		{name: "no dialer no implicit fallback", mode: cache.ModeAuto, noDialer: true, source: cache.SourceUnavailable, code: failure.CodeNoCreds},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			d := devices(1)[0]
			d.Platform = "switch"
			st, err := snapshot.OpenDevice(t.TempDir(), d)
			if err != nil {
				t.Fatal(err)
			}
			peer := &identityPeer{identity: cache.IdentityMatched, now: t0}
			req := ops.RefreshRequest{
				Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"routes"}, Dialer: peer,
				Probes: &dependentPlan{commands: []string{"static"}}, Snapshots: st,
				Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute, Backoff: time.Minute},
				Now:    func() time.Time { return t0 },
			}
			initial, err := ops.Refresh(ctx, req)
			if err != nil || peer.calls != 2 || len(initial.Captures) != 1 || len(initial.Captures[0].Outputs) != 2 {
				t.Fatalf("seed: calls=%d err=%v", peer.calls, err)
			}
			if tc.backoff {
				status, ok, err := st.Status(ctx, d.Mgmt)
				if err != nil || !ok {
					t.Fatalf("read status: %v", err)
				}
				status.Failure = failure.CodeTimeout
				if err := st.SetStatus(ctx, d.Mgmt, status); err != nil {
					t.Fatal(err)
				}
			}
			req.Policy.Mode = tc.mode
			req.Probes = &dependentPlan{commands: []string{"static"}}
			if tc.frozen {
				req.ReadProbes = ops.CommandSet{"routes": {"static", "dependent"}}
			}
			if tc.noDialer {
				req.Dialer = nil
			}
			got, err := ops.Refresh(ctx, req)
			if err != nil || len(got.Receipts) != 1 || len(got.Receipts[0].Dimensions) != 1 || peer.calls != 2+tc.wantCalls {
				t.Fatalf("refresh: calls=%d receipts=%+v err=%v", peer.calls, got.Receipts, err)
			}
			receipt, f := got.Receipts[0], got.Freshness[0]
			dim := receipt.Dimensions[0]
			if receipt.Source != tc.source || receipt.Failure != tc.code || f.Failure != tc.code {
				t.Fatalf("receipt=%+v freshness=%+v", receipt, f)
			}
			if tc.code != "" {
				if dim.Status.Complete() || len(f.Stale) != 1 || !f.Oldest.IsZero() || f.Refreshed {
					t.Fatalf("incomplete plan treated as current: %+v %+v", receipt, f)
				}
				if tc.mode == cache.ModeOffline && (dim.Status != evidence.StatusPartial || len(got.Captures) != 1 || len(got.Captures[0].Outputs) != 1) {
					t.Fatal("offline must preserve the known prefix as partial")
				}
				return
			}
			if !dim.Status.Complete() || len(dim.Commands) != 2 || len(got.Captures) != 1 || len(got.Captures[0].Outputs) != 2 || len(f.Stale) != 0 {
				t.Fatalf("lost dependency: %+v", receipt)
			}
			if tc.frozen && dim.Commands[1].CollectionID != initial.Captures[0].Outputs[1].CollectionID {
				t.Fatal("lost stored proof")
			}
		})
	}
}

// Local round input was already acquired by another consumer. There is
// nothing for this plan to send, even when called in Live mode.
type coveredPlan struct{ ops.CommandSet }

func (coveredPlan) ReusedCommands(device.Device) (map[string]bool, bool) {
	return map[string]bool{"version": true}, true
}

func (coveredPlan) RunPlan(context.Context, ops.Session, device.Device, []string) (capture.Capture, error) {
	return capture.Capture{Outputs: []capture.Output{{
		Command: "version", Raw: "observed", RecordedAt: t0, Identity: cache.IdentityMatched, CollectionID: "earlier",
	}}}, nil
}

func TestPlannedReuseIsNotAnOnlineAttempt(t *testing.T) {
	t.Parallel()
	for _, mode := range []cache.Mode{cache.ModeLive, cache.ModeAuto} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			d := devices(1)[0]
			d.Platform = "switch"
			st, err := snapshot.OpenDevice(t.TempDir(), d)
			if err != nil {
				t.Fatal(err)
			}
			peer := &identityPeer{identity: cache.IdentityMatched, now: t0}
			result, err := ops.Refresh(t.Context(), ops.RefreshRequest{
				Devices: []device.Device{d}, Dialer: peer, Snapshots: st, Dimensions: []evidence.Dimension{"version"},
				Probes: coveredPlan{ops.CommandSet{"version": {"version"}}},
				Policy: cache.Policy{Mode: mode, DefaultTTL: time.Minute}, Now: func() time.Time { return t0.Add(time.Second) },
			})
			if err != nil || len(result.Freshness) != 1 || peer.calls != 0 {
				t.Fatalf("calls=%d err=%v", peer.calls, err)
			}
			f := result.Freshness[0]
			if f.Attempt != nil || f.Refreshed || f.Receipt.Source != cache.SourceReused || !f.Receipt.LastAttempt.IsZero() ||
				len(f.Receipt.Dimensions) != 1 || f.Receipt.Dimensions[0].Source != cache.SourceReused || !f.Oldest.Equal(t0) {
				t.Fatalf("local evidence claimed a new device attempt: %+v receipt=%+v", f, *f.Receipt)
			}
		})
	}
}
