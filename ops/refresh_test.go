package ops_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/batch"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/internal/fake"
	"github.com/gatework/netops/ops"
	"github.com/gatework/netops/store/snapshot"
)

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
