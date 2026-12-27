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

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

type credentialChecks struct {
	*fake.Dialer
	checks int
}

func TestRefreshAttemptTimeSurvivesCacheHitAndBackoff(t *testing.T) {
	t.Parallel()
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dialer, devs := lab(2)
	devs["sw2"].Unreachable = true
	now := t0
	req := ops.RefreshRequest{Devices: devices(2), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Dialer: dialer, Snapshots: store, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute, Backoff: time.Minute},
		Now: func() time.Time { return now }}
	for i := range 2 {
		res, err := ops.Refresh(t.Context(), req)
		if err != nil || len(res.Freshness) != 2 {
			t.Fatalf("round %d: %+v, %v", i, res, err)
		}
		for _, f := range res.Freshness {
			if !f.Receipt.LastAttempt.Equal(t0) || (f.Attempt != nil) != (i == 0) {
				t.Fatalf("round %d: attempt=%+v receipt=%+v", i, f.Attempt, f.Receipt)
			}
		}
		if i == 1 && (res.Receipts[0].Source != cache.SourceReused || res.Freshness[1].Skipped != cache.SkipBackoff) {
			t.Fatalf("unexpected refresh decision: %+v", res.Freshness)
		}
		now = now.Add(30 * time.Second)
	}
}

func (d *credentialChecks) CheckCredentials(ctx context.Context, target device.Device) error {
	d.checks++
	return d.Dialer.CheckCredentials(ctx, target)
}

func TestReadProbes(t *testing.T) {
	t.Parallel()
	const clients, version = "show clients", "show version"
	target := devices(1)
	read := ops.ProbeTable{"clients": clients, "version": version}
	old := t0.Add(-time.Hour)
	for _, tc := range []struct {
		name      string
		mode      cache.Mode
		at        time.Time
		rawErr    failure.Code
		reject    bool
		source    cache.Source
		wantErr   failure.Code
		wantStale bool
	}{
		{name: "fresh", mode: cache.ModeAuto, at: t0, source: cache.SourceReused},
		{name: "stale", mode: cache.ModeAuto, at: old, source: cache.SourceFallback, wantStale: true},
		{name: "absent", mode: cache.ModeAuto, source: cache.SourceUnavailable, wantErr: failure.CodeUnsupported, wantStale: true},
		{name: "stored failure", mode: cache.ModeAuto, at: t0, rawErr: failure.CodeTimeout, source: cache.SourceUnavailable, wantErr: failure.CodeTimeout, wantStale: true},
		{name: "future", mode: cache.ModeAuto, at: t0.Add(time.Hour), source: cache.SourceUnavailable, wantErr: failure.CodeIncomplete, wantStale: true},
		{name: "decoder rejected", mode: cache.ModeAuto, at: old, reject: true, source: cache.SourceUnavailable, wantErr: failure.CodeIncomplete, wantStale: true},
		{name: "offline", mode: cache.ModeOffline, at: old, source: cache.SourceStored, wantStale: true},
		{name: "live", mode: cache.ModeLive, at: t0, source: cache.SourceUnavailable, wantErr: failure.CodeUnsupported, wantStale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if !tc.at.IsZero() {
				if err := store.Save(t.Context(), capture.Capture{Host: target[0].Mgmt, Outputs: []capture.Output{
					{Command: version, Raw: "cached", RecordedAt: tc.at, Failure: tc.rawErr},
					{Command: clients, Raw: "another dimension", RecordedAt: t0},
				}}); err != nil {
					t.Fatal(err)
				}
			}
			fakeDialer, _ := lab(1)
			dialer := &credentialChecks{Dialer: fakeDialer}
			req := ops.RefreshRequest{Devices: target, Dimensions: []evidence.Dimension{"version"}, Probes: probes, ReadProbes: read,
				Snapshots: store, Dialer: dialer, Policy: cache.Policy{Mode: tc.mode, DefaultTTL: time.Minute}, Now: func() time.Time { return t0 },
				Eligible: func(_ context.Context, d device.Device, c capture.Capture) (map[evidence.Dimension]bool, error) {
					if d.ID != target[0].ID || len(c.Outputs) != 1 || c.Outputs[0].Command != version {
						t.Fatal("eligibility saw evidence outside the read")
					}
					return map[evidence.Dimension]bool{"version": !tc.reject}, nil
				},
			}
			var got ops.Refreshed
			err = ops.Read(t.Context(), req, func(r ops.Refreshed) error { got = r; return nil })
			if (err != nil && tc.mode != cache.ModeLive) || len(got.Freshness) != 1 || len(got.Receipts) != 1 || dialer.checks != 0 || dialer.Opens() != 0 || len(got.Rounds) != 0 {
				t.Fatalf("checks %d opens %d rounds %d receipts %+v err %v", dialer.checks, dialer.Opens(), len(got.Rounds), got.Receipts, err)
			}
			f := got.Freshness[0]
			if f.Attempt != nil || f.Skipped == cache.SkipNoCredentials || f.Failure != tc.wantErr || f.Receipt.Source != tc.source ||
				slices.Contains(f.Stale, "version") != tc.wantStale || len(f.Receipt.Dimensions) != 1 || len(f.Receipt.Dimensions[0].Commands) != 1 {
				t.Fatalf("freshness %+v receipt %+v", f, f.Receipt)
			}
			cmd := f.Receipt.Dimensions[0].Commands[0]
			if cmd.Command != version || cmd.Source != tc.source || cmd.Failure != tc.wantErr ||
				(len(got.Captures) == 1) != (tc.wantErr == "") || (tc.wantErr == "" && !f.Oldest.Equal(tc.at)) {
				t.Fatalf("command %+v, captures %d, oldest %v", cmd, len(got.Captures), f.Oldest)
			}
			if _, ok, err := store.Status(t.Context(), target[0].Mgmt); err != nil || ok {
				t.Fatalf("unexpected persisted attempt: %t, %v", ok, err)
			}
		})
	}
}

func TestReadProbesMixedAndLockedRecheck(t *testing.T) {
	t.Parallel()
	const clients, version = "show clients", "show version"
	for _, tc := range []struct {
		name      string
		versionAt time.Time
		underLock bool
	}{
		{name: "refresh clients and reuse version", versionAt: t0},
		{name: "missing version is optional"},
		{name: "another reader refreshed clients", versionAt: t0.Add(-time.Hour), underLock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			target := devices(1)
			c := capture.Capture{Host: target[0].Mgmt, Outputs: []capture.Output{{Command: clients, RecordedAt: t0.Add(-time.Hour)}}}
			if !tc.versionAt.IsZero() {
				c.Outputs = append(c.Outputs, capture.Output{Command: version, Raw: "cached", RecordedAt: tc.versionAt})
			}
			if err := store.Save(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			dialer, _ := lab(1)
			req := ops.RefreshRequest{Devices: target, Dimensions: []evidence.Dimension{"clients", "version"}, Probes: probes,
				ReadProbes: ops.ProbeTable{"clients": clients, "version": version}, Dialer: dialer, Snapshots: store,
				Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute}, Now: func() time.Time { return t0 }}
			if tc.underLock {
				req.OnPlan = func(int) {
					c.Outputs[0].RecordedAt = t0
					if err := store.Save(t.Context(), c); err != nil {
						t.Fatal(err)
					}
				}
			}
			var got ops.Refreshed
			if err := ops.Read(t.Context(), req, func(r ops.Refreshed) error { got = r; return nil }); err != nil || len(got.Freshness) != 1 {
				t.Fatalf("read: %v, %+v", err, got.Freshness)
			}
			f := got.Freshness[0]
			dims := f.Receipt.Dimensions
			if f.Failure != "" || f.Skipped != "" || len(dims) == 0 || dims[0].Dimension != "clients" || !dims[0].Status.Complete() {
				t.Fatalf("freshness %+v, dimensions %+v", f, dims)
			}
			if tc.underLock {
				if f.Attempt != nil || dialer.Opens() != 0 || dims[0].Source != cache.SourceReused || len(dims) != 2 ||
					dims[1].Source != cache.SourceFallback || !slices.Equal(f.Stale, []evidence.Dimension{"version"}) {
					t.Fatalf("recheck: opens %d freshness %+v dimensions %+v", dialer.Opens(), f, dims)
				}
			} else {
				if f.Attempt == nil || dialer.Opens() != 1 || len(f.Attempt.Dimensions) != 1 || f.Attempt.Dimensions[0].Dimension != "clients" ||
					len(f.Attempt.Dimensions[0].Commands) != 1 || f.Attempt.Dimensions[0].Commands[0].Command != clients || len(f.Stale) != 0 ||
					dims[0].Source != cache.SourceCollected || f.Oldest.IsZero() {
					t.Fatalf("mixed: opens %d freshness %+v attempt %+v", dialer.Opens(), f, f.Attempt)
				}
				if tc.versionAt.IsZero() && len(dims) != 1 || !tc.versionAt.IsZero() && (len(dims) != 2 || dims[1].Source != cache.SourceReused) {
					t.Fatalf("optional dimension: %+v", dims)
				}
			}
		})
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
	files, err := filepath.Glob(filepath.Join(root, targets[0].Mgmt.String(), "*.txt"))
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

func TestAutoReturnsVerifiedFallbackAndActualAttempt(t *testing.T) {
	t.Parallel()
	target := devices(1)
	d := target[0]
	old := t0.Add(-time.Hour)
	store, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(t.Context(), capture.Capture{Host: d.Mgmt, DeviceKey: cache.DeviceKey(d, ""), Outputs: []capture.Output{
		{Command: "show absent", Raw: "historical", RecordedAt: old},
		{Command: "show others", Raw: "irrelevant", RecordedAt: old},
	}}); err != nil {
		t.Fatal(err)
	}
	dialer, _ := lab(1)
	req := ops.RefreshRequest{Devices: target, Dimensions: []evidence.Dimension{"clients", "absent"},
		Probes: ops.ProbeTable{"clients": "show clients", "absent": "show absent"},
		Dialer: dialer, Snapshots: store, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute}, Now: func() time.Time { return t0 }}
	res, err := ops.Refresh(t.Context(), req)
	if err != nil || len(res.Captures) != 1 || len(res.Freshness) != 1 {
		t.Fatalf("refresh: %+v, %v", res, err)
	}
	f := res.Freshness[0]
	actual := f.Attempt
	if f.Receipt == nil || actual == nil || actual.Failure != failure.CodeRejected || f.Failure != actual.Failure || f.Refreshed || !f.Oldest.Equal(old) {
		t.Fatalf("incorrect mixed evidence: %+v", f)
	}
	used := f.Receipt.Dimensions[1].Commands[0]
	rejected := actual.Dimensions[1].Commands[0]
	if used.Source != cache.SourceFallback || used.Failure != "" || used.Digest != evidence.DigestString("historical") || !used.ObservedAt.Equal(old) ||
		rejected.Source != cache.SourceCollected || rejected.Failure != failure.CodeRejected || f.Receipt.Dimensions[0].Source != cache.SourceCollected {
		t.Fatalf("used %+v, attempted %+v", used, rejected)
	}
	if o, ok := res.Captures[0].Answer("show absent"); !ok || o.Raw != "historical" || len(res.Captures[0].Outputs) != 2 {
		t.Fatal("wrong chosen bytes")
	}
	req.Dialer = nil
	req.Eligible = func(context.Context, device.Device, capture.Capture) (map[evidence.Dimension]bool, error) {
		return map[evidence.Dimension]bool{"clients": true}, nil
	}
	res, err = ops.Refresh(t.Context(), req)
	if err != nil || len(res.Captures) != 1 || res.Freshness[0].Attempt != nil {
		t.Fatalf("skipped: %v, %+v", err, res.Freshness)
	}
	if _, ok := res.Captures[0].Answer("show absent"); ok {
		t.Fatal("semantically ineligible evidence used as fallback")
	}
	// Two decoders share exactly one command. Only one accepts the stored bytes.
	req.Probes = ops.ProbeTable{"clients": "show clients", "absent": "show clients"}
	res, err = ops.Refresh(t.Context(), req)
	if err != nil || len(res.Freshness) != 1 || len(res.Receipts) != 1 {
		t.Fatalf("overlapping dimensions: %+v, %v", res, err)
	}
	shared := res.Receipts[0].Dimensions
	if !shared[0].Status.Complete() || shared[1].Status != evidence.StatusFailed || shared[1].Source != cache.SourceUnavailable ||
		shared[1].Commands[0].Digest != "" || !res.Freshness[0].Oldest.IsZero() {
		t.Fatalf("shared command concealed a rejected dimension: %+v", shared)
	}
	req.Eligible = nil
	req.Probes = ops.ProbeTable{"clients": "show absent", "absent": "show absent"}
	req.Policy.TTL = map[evidence.Dimension]time.Duration{"clients": 2 * time.Hour, "absent": time.Minute}
	res, err = ops.Refresh(t.Context(), req)
	if err != nil || len(res.Receipts) != 1 {
		t.Fatalf("independent TTLs: %v", err)
	}
	shared = res.Receipts[0].Dimensions
	if shared[0].Source != cache.SourceReused || shared[1].Source != cache.SourceFallback ||
		shared[1].Commands[0].Source != cache.SourceFallback || shared[0].Commands[0].Digest != shared[1].Commands[0].Digest {
		t.Fatalf("shared command concealed an expired dimension: %+v", shared)
	}
	req.Probes = ops.ProbeTable{"clients": "show clients", "absent": "show absent"}
	// A damaged unrequested body must not invalidate the requested evidence.
	extra, err := filepath.Glob(filepath.Join(store.Root(), d.Mgmt.String(), "*show-others.txt"))
	if err != nil || len(extra) != 1 {
		t.Fatalf("unrelated file %v: %v", extra, err)
	}
	if err := os.WriteFile(extra[0], []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	req.Policy.Mode, req.Eligible = cache.ModeOffline, nil
	res, err = ops.Refresh(t.Context(), req)
	if err != nil || len(res.Captures) != 1 || len(res.Captures[0].Outputs) != 2 || res.Receipts[0].Failure != "" {
		t.Fatalf("scoped offline evidence: %v, %+v", err, res.Receipts)
	}
}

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
	if err != nil || len(old.Captures) != 0 {
		t.Fatalf("unbound evidence used offline: %+v, %v", old, err)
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

func TestRefreshObserversCannotRewriteEvidence(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := devices(1)[0]
	d.Labels = map[string]string{"view": "inside"}
	dial := attributedSession{capture.Capture{Outputs: []capture.Output{{
		Command: "show clients", Raw: "original", RecordedAt: t0, RecordedPrompts: &capture.Prompts{Before: "before", After: "after"},
	}}}}
	req := ops.RefreshRequest{
		Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Snapshots: st, Dialer: dial, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour},
		Now: func() time.Time { return t0 },
		OnCapture: func(_ context.Context, _ device.Device, c capture.Capture) error {
			c.Outputs[0].RecordedPrompts.Before = "changed during collection"
			return nil
		},
	}
	live, err := ops.Refresh(t.Context(), req)
	if err != nil || len(live.Captures) != 1 {
		t.Fatalf("collect: %v", err)
	}
	if live.Captures[0].Outputs[0].RecordedPrompts.Before != "before" {
		t.Error("capture callback rewrote source prompts")
	}
	req.Dialer = nil
	req.Eligible = func(_ context.Context, who device.Device, c capture.Capture) (map[evidence.Dimension]bool, error) {
		who.Labels["view"] = "outside"
		c.Outputs[0].Raw = "changed"
		c.Outputs[0].RecordedPrompts.After = "changed"
		return map[evidence.Dimension]bool{"clients": true}, nil
	}
	got, err := ops.Refresh(t.Context(), req)
	if err != nil || len(got.Captures) != 1 || len(got.Receipts) != 1 {
		t.Fatalf("reuse: %v", err)
	}
	o := got.Captures[0].Outputs[0]
	if o.Raw != "original" || o.RecordedPrompts.Before != "before" || o.RecordedPrompts.After != "after" ||
		d.Labels["view"] != "inside" || got.Receipts[0].DeviceKey() != got.Captures[0].DeviceKey {
		t.Error("eligibility callback rewrote stored evidence or its view")
	}
}

func TestLiveValidatesEveryCommandTime(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dial := attributedSession{capture.Capture{Outputs: []capture.Output{
		{Command: "one", Raw: "first", RecordedAt: t0},
		{Command: "two", Raw: "second", RecordedAt: t0.Add(time.Hour)},
	}}}
	got, err := ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: devices(1), Dimensions: []evidence.Dimension{"both"}, Probes: ops.CommandSet{"both": {"one", "two"}},
		Snapshots: st, Dialer: dial, Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute},
		Now: func() time.Time { return t0 },
	})
	if err != nil || len(got.Freshness) != 1 {
		t.Fatalf("live: %v", err)
	}
	if f := got.Freshness[0]; !f.Oldest.IsZero() || !slices.Equal(f.Stale, []evidence.Dimension{"both"}) {
		t.Fatalf("a valid first timestamp hid a future second answer: %+v", f)
	}
}

type brokenSnapshotRead struct{ ops.Snapshots }

func (brokenSnapshotRead) Load(context.Context, netip.Addr) (capture.Capture, bool, error) {
	return capture.Capture{}, false, snapshot.ErrCorrupt
}

func TestAutoPreservesReadErrorWhenCollectionSkipped(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	req := ops.RefreshRequest{
		Devices: devices(1), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Snapshots: brokenSnapshotRead{st}, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour},
	}
	got, err := ops.Refresh(t.Context(), req)
	if err != nil || len(got.Freshness) != 1 {
		t.Fatalf("refresh: %v", err)
	}
	f := got.Freshness[0]
	if f.Skipped != cache.SkipNoCredentials || f.Failure != failure.CodeStorage || f.Receipt.StorageFailure != failure.CodeStorage || len(got.Captures) != 0 {
		t.Error("missing credentials obscured snapshot corruption")
	}
}

type failingCredentials struct {
	*credentialChecks
	err error
}

func (d *failingCredentials) CheckCredentials(context.Context, device.Device) error {
	d.checks++
	return d.err
}

func TestRefreshPreservesCredentialFailure(t *testing.T) {
	t.Parallel()
	for _, want := range []failure.Code{failure.CodeAuth, failure.CodeInvalid, failure.CodeNoCreds, failure.CodeTimeout, failure.CodeCancelled} {
		t.Run(string(want), func(t *testing.T) {
			t.Parallel()
			st, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dial, _ := lab(1)
			d := &failingCredentials{credentialChecks: &credentialChecks{Dialer: dial}, err: failure.New(want, "provider")}
			targets := devices(1)
			req := ops.RefreshRequest{Devices: targets, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Snapshots: st, Dialer: d,
				Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour}, Now: func() time.Time { return t0 }}
			got, err := ops.Refresh(t.Context(), req)
			if err != nil || len(got.Receipts) != 1 || got.Receipts[0].Failure != want || got.Freshness[0].Failure != want ||
				(got.Freshness[0].Skipped == cache.SkipNoCredentials) != (want == failure.CodeNoCreds) || d.checks != 1 || dial.Opens() != 0 {
				t.Fatalf("preflight changed %s: %+v, err=%v checks=%d", want, got, err, d.checks)
			}
			if err := st.Save(t.Context(), capture.Capture{Host: targets[0].Mgmt, Outputs: []capture.Output{{Command: "show clients", Raw: "cached", RecordedAt: t0}}}); err != nil {
				t.Fatal(err)
			}
			got, err = ops.Refresh(t.Context(), req)
			if err != nil || len(got.Captures) != 1 || got.Receipts[0].Failure != "" || d.checks != 1 || dial.Opens() != 0 {
				t.Fatalf("fresh cache queried credentials: %+v, %v", got, err)
			}
		})
	}
}
