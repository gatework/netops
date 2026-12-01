package ops_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/batch"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/internal/fake"
	"github.com/gatework/netops/ops"
	"github.com/gatework/netops/store/snapshot"
)

func TestCollectionRejectsDuplicateManagementAddressesBeforePlanning(t *testing.T) {
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	targets := devices(2)
	targets[1].Mgmt = netip.AddrFrom16(targets[0].Mgmt.As16())
	dialer, _ := lab(2)
	r := ops.RefreshRequest{Devices: targets, Probes: probes, Snapshots: store, Dialer: dialer, Workers: 1,
		Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Hour}, OnPlan: func(int) { t.Error("invalid plan was published") }}
	if _, err := ops.Collect(t.Context(), ops.CollectRequest{Devices: targets, Probes: probes, Snapshots: store, Dialer: dialer}); !errors.Is(err, batch.ErrInvalid) {
		t.Errorf("Collect: %v", err)
	}
	for _, mode := range []cache.Mode{cache.ModeLive, cache.ModeAuto, cache.ModeOffline} {
		r.Policy.Mode = mode
		if _, err := ops.Refresh(t.Context(), r); !errors.Is(err, batch.ErrInvalid) {
			t.Errorf("Refresh %s: %v", mode, err)
		}
		err := ops.Read(t.Context(), r, func(ops.Refreshed) error {
			t.Error("ambiguous receipts delivered")
			return nil
		})
		if !errors.Is(err, batch.ErrInvalid) {
			t.Errorf("Read %s: %v", mode, err)
		}
	}
	if dialer.Opens() != 0 {
		t.Errorf("opened %d device sessions", dialer.Opens())
	}
}

func TestReadPlansOnceAndDeliversEveryTarget(t *testing.T) {
	t.Parallel()
	for _, mode := range []cache.Mode{cache.ModeAuto, cache.ModeLive} {
		for _, scenario := range []string{"mixed result", "cancel between groups", "reuse first"} {
			if mode == cache.ModeLive && scenario == "reuse first" {
				continue
			}
			t.Run(string(mode)+"/"+scenario, func(t *testing.T) {
				t.Parallel()
				store, err := snapshot.Open(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				targets := devices(2)
				dialer, lab := lab(2)
				wantPlan := 2
				wantSources := []cache.Source{cache.SourceCollected, cache.SourceCollected}
				wantFailures := make([]failure.Code, 2)
				switch scenario {
				case "mixed result":
					lab[targets[0].ID].Unreachable = true
					wantSources[0], wantFailures[0] = cache.SourceUnavailable, failure.CodeUnreachable
				case "cancel between groups":
					wantSources[1], wantFailures[1] = cache.SourceUnavailable, failure.CodeCancelled
				case "reuse first":
					if err := store.Save(t.Context(), capture.Capture{Host: targets[0].Mgmt, Outputs: []capture.Output{{Command: "show clients", Raw: "stored", RecordedAt: t0}}}); err != nil {
						t.Fatal(err)
					}
					wantPlan, wantSources[0] = 1, cache.SourceReused
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var plans []int
				var received int
				err = ops.Read(ctx, ops.RefreshRequest{Devices: []device.Device{targets[1], targets[0]}, Dimensions: []evidence.Dimension{"clients"},
					Probes: probes, Snapshots: store, Dialer: dialer, Workers: 1, Now: func() time.Time { return t0 },
					Policy: cache.Policy{Mode: mode, DefaultTTL: time.Hour}, OnPlan: func(n int) {
						if dialer.Opens() != 0 {
							t.Error("plan delivered after opening a session")
						}
						plans = append(plans, n)
					},
				}, func(group ops.Refreshed) error {
					if len(group.Receipts) != 1 || len(group.Freshness) != 1 || received >= len(targets) {
						t.Fatalf("unexpected group: %+v", group)
					}
					r := group.Receipts[0]
					if r.Device.ID != targets[received].ID || r.Source != wantSources[received] || r.Failure != wantFailures[received] || group.Freshness[0].Failure != r.Failure {
						t.Errorf("receipt %d: %+v, freshness %+v", received, r, group.Freshness[0])
					}
					if r.Source == cache.SourceUnavailable && (r.Stored || len(group.Captures) != 0) {
						t.Errorf("unavailable result returned evidence: %+v", r)
					}
					received++
					if received == 1 {
						if dialer.Opens() > 1 {
							t.Errorf("next group already contacted: %d sessions", dialer.Opens())
						}
						if scenario == "cancel between groups" {
							cancel()
						}
					}
					return nil
				})
				if received != 2 || !slices.Equal(plans, []int{wantPlan}) {
					t.Fatalf("received %d, plans %v", received, plans)
				}
				switch {
				case scenario == "cancel between groups":
					if !errors.Is(err, context.Canceled) || dialer.Opens() != 1 {
						t.Errorf("cancelled read: %d sessions, %v", dialer.Opens(), err)
					}
				case mode == cache.ModeLive:
					if failure.Primary(err) != failure.CodeUnreachable {
						t.Errorf("live read: %v", err)
					}
				case err != nil:
					t.Error(err)
				}
			})
		}
	}
}

func TestRefreshValidatesEveryCommandTime(t *testing.T) {
	t.Parallel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	targets := devices(1)
	stored := capture.Capture{Host: targets[0].Mgmt, Outputs: []capture.Output{
		{Command: "show clients", Raw: "old clients", RecordedAt: t0.Add(-time.Minute)},
		{Command: fake.ShowConfig, Raw: "future config", RecordedAt: t0.Add(time.Hour)},
	}}
	if err := store.Save(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(1, "hostname lab")
	result, err := ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: targets, Dimensions: []evidence.Dimension{"both"}, Probes: ops.CommandSet{"both": {"show clients", fake.ShowConfig}},
		Snapshots: store, Dialer: dialer, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: 10 * time.Minute}, Now: func() time.Time { return t0 },
	})
	if err != nil || dialer.Opens() != 1 || result.Receipts[0].Source != cache.SourceCollected {
		t.Fatalf("future timestamp reused: opens %d, receipts %+v, error %v", dialer.Opens(), result.Receipts, err)
	}
}

func TestRefreshIsolatesUnreadableDevice(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := snapshot.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	targets := devices(2)
	for _, target := range targets {
		if err := store.Save(t.Context(), capture.Capture{Host: target.Mgmt, Outputs: []capture.Output{
			{Command: "show clients", Raw: "one", RecordedAt: t0},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(filepath.Join(root, targets[0].Mgmt.String(), "*.output"))
	if err != nil || len(files) != 1 {
		t.Fatalf("fixture outputs %v, error %v", files, err)
	}
	if err := os.WriteFile(files[0], []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(2)
	req := ops.RefreshRequest{Devices: targets, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Snapshots: store, Dialer: dialer,
		Policy: cache.Policy{Mode: cache.ModeOffline, DefaultTTL: time.Hour}, Now: func() time.Time { return t0 }}
	res, err := ops.Refresh(t.Context(), req)
	if err != nil || len(res.Receipts) != 2 || len(res.Captures) != 1 || dialer.Opens() != 0 || res.Receipts[0].Failure != failure.CodeStorage {
		t.Fatalf("stored: receipts %+v, opens %d, error %v", res.Receipts, dialer.Opens(), err)
	}
	req.Policy.Mode = cache.ModeAuto
	res, err = ops.Refresh(t.Context(), req)
	if err != nil || dialer.Opens() != 1 || len(res.Receipts) != 2 || res.Receipts[1].Source != cache.SourceReused || res.Receipts[1].Failure != "" {
		t.Fatalf("collect: receipts %+v, opens %d, error %v", res.Receipts, dialer.Opens(), err)
	}
}

func TestRefreshCancellationPreservesSelectedEvidence(t *testing.T) {
	t.Parallel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	targets := devices(2)
	if err := store.Save(t.Context(), capture.Capture{Host: targets[1].Mgmt, Outputs: []capture.Output{
		{Command: "show clients", Raw: "stored", RecordedAt: t0},
	}}); err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(2, "hostname lab")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res, err := ops.Refresh(ctx, ops.RefreshRequest{Devices: targets, Dimensions: []evidence.Dimension{"clients", "config"}, Probes: probes,
		Snapshots: store, Dialer: dialer, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour}, Now: func() time.Time { return t0 },
		Events: batch.Events[capture.Capture]{Finished: func(batch.Result[capture.Capture]) { cancel() }},
	})
	if !errors.Is(err, context.Canceled) || len(res.Captures) != 2 || len(res.Receipts) != 2 || dialer.Opens() != 1 {
		t.Fatalf("receipts %+v, captures %d, opens %d, err %v", res.Receipts, len(res.Captures), dialer.Opens(), err)
	}
	done, waiting := res.Receipts[0], res.Receipts[1]
	if done.Source != cache.SourceCollected || done.Failure != "" || waiting.Failure != failure.CodeCancelled ||
		waiting.Source != cache.SourceReused || !waiting.Stored || waiting.Dimensions[1].Source != cache.SourceUnavailable {
		t.Fatalf("finished %+v, waiting %+v", done, waiting)
	}
}

func TestAutoRefreshRechecksAfterConcurrentMiss(t *testing.T) {
	root := t.TempDir()
	dialer, _ := lab(1)
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	type outcome struct {
		result ops.Refreshed
		err    error
	}
	done := make(chan outcome, 2)
	for range 2 {
		st, err := snapshot.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			result, err := ops.Refresh(t.Context(), ops.RefreshRequest{
				Devices: devices(1), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
				Dialer: dialer, Snapshots: st, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour},
				Now: func() time.Time { return t0 }, OnPlan: func(int) { ready <- struct{}{}; <-start },
			})
			done <- outcome{result, err}
		}()
	}
	<-ready
	<-ready
	close(start)
	reused := 0
	for range 2 {
		out := <-done
		if out.err != nil || len(out.result.Captures) != 1 {
			t.Fatalf("refresh: %+v", out)
		}
		if out.result.Receipts[0].Source == cache.SourceReused {
			reused++
		}
	}
	if reused != 1 || dialer.Opens() != 1 {
		t.Fatalf("reused %d, opened %d", reused, dialer.Opens())
	}
}

func TestRefreshRequiresKnownInventoryIdentity(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ds := devices(2)
	ds[1].Mgmt = ds[0].Mgmt
	dialer, lab := lab(2)
	if err := st.Save(t.Context(), capture.Capture{Host: ds[0].Mgmt, Outputs: []capture.Output{{Command: "show clients", Raw: "legacy", RecordedAt: t0}}}); err != nil {
		t.Fatal(err)
	}
	req := ops.RefreshRequest{Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: dialer, Snapshots: st, RequireIdentity: true, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour}, Now: func() time.Time { return t0 }}
	req.Devices = ds[:1]
	req.Policy.Mode = cache.ModeOffline
	old, err := ops.Refresh(t.Context(), req)
	if err != nil || len(old.Captures) != 1 || old.Captures[0].Outputs[0].Raw != "legacy" {
		t.Fatalf("offline legacy: %+v, %v", old, err)
	}
	req.Policy.Mode = cache.ModeAuto
	targets := []device.Device{ds[0], ds[1], ds[1].Clone(), ds[1].Clone()}
	targets[2].Platform = "another"
	targets[3].Platform = "another"
	targets[3].Labels = map[string]string{"view": "other"}
	for i, d := range targets {
		want := "fresh " + d.ID + d.Platform + d.Labels["view"]
		lab[d.ID].Answer("show clients", want)
		req.Devices = []device.Device{d}
		for _, source := range []cache.Source{cache.SourceCollected, cache.SourceReused} {
			res, err := ops.Refresh(t.Context(), req)
			if err != nil || len(res.Captures) != 1 || len(res.Receipts) != 1 || res.Receipts[0].Source != source || dialer.Opens() != i+1 {
				t.Fatalf("%s: opens %d, result %+v, %v", want, dialer.Opens(), res, err)
			}
			c := res.Captures[0]
			if len(c.Outputs) != 1 || !strings.Contains(c.Outputs[0].Raw, want) || c.DeviceKey != cache.DeviceKey(d, d.Labels["view"]) {
				t.Fatalf("wrong capture: %+v", c)
			}
		}
	}
	req.Devices = ds[:1]
	req.Policy.Mode = cache.ModeOffline
	result, err := ops.Refresh(t.Context(), req)
	if err != nil || len(result.Captures) != 0 || len(result.Receipts) != 1 || result.Receipts[0].Failure != failure.CodeDrifted {
		t.Fatalf("mismatched offline capture: %+v, %v", result, err)
	}
}
