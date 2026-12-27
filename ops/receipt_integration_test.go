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
	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestReceiptPublication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		probes ops.Probes
		dims   []evidence.Dimension
		want   []cache.Source
	}{
		{"duplicate in a dimension", portProbes{}, []evidence.Dimension{"ports"}, []cache.Source{cache.SourceReused, cache.SourceReused}},
		{"one command with different ages", ops.ProbeTable{"ports": "interfaces", "status": "interfaces"}, []evidence.Dimension{"ports", "status"}, []cache.Source{cache.SourceFallback}},
		{"reverse order", ops.ProbeTable{"ports": "interfaces", "status": "interfaces"}, []evidence.Dimension{"status", "ports"}, []cache.Source{cache.SourceFallback}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			d := devices(1)[0]
			st, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			old := t0.Add(-time.Hour)
			raw := capture.Capture{Host: d.Mgmt, DeviceKey: cache.DeviceKey(d, ""), Outputs: []capture.Output{
				{Command: "interfaces", Raw: "one", RecordedAt: old}, {Command: "counters", Raw: "two", RecordedAt: old},
			}}
			if err := st.Save(ctx, raw); err != nil {
				t.Fatal(err)
			}
			got, err := ops.Refresh(ctx, ops.RefreshRequest{
				Devices: []device.Device{d}, Probes: tc.probes, Dimensions: tc.dims, Snapshots: st,
				Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute, TTL: map[evidence.Dimension]time.Duration{"ports": 2 * time.Hour}},
				Now:    func() time.Time { return t0 },
			})
			if err != nil {
				t.Fatal(err)
			}
			checkReceiptPublication(t, got, tc.want)
		})
	}
}

func checkReceiptPublication(t *testing.T, got ops.Refreshed, want []cache.Source) {
	t.Helper()
	members, err := environment.ReceiptMembers(got.Receipts, got.Captures)
	if err != nil || len(members) != 1 {
		t.Fatalf("receipt members: %v", err)
	}
	ctx, root := t.Context(), t.TempDir()
	c := environment.NewCollection("test", t0)
	c.Devices = members
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := environment.PinnedMember(ctx, path, environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}, got.Receipts[0].DeviceKey())
	if err != nil || len(replayed.Proofs) != len(want) {
		t.Fatalf("replay %v, %v", replayed.Proofs, err)
	}
	for i, source := range want {
		if replayed.Proofs[i].Source != source {
			t.Fatalf("wrong proof %v", replayed.Proofs)
		}
	}
	for _, dim := range replayed.Receipt.Dimensions {
		if (dim.Dimension == "ports" && dim.Source != cache.SourceReused) || (dim.Dimension == "status" && dim.Source != cache.SourceFallback) {
			t.Fatalf("source lost: %v", dim)
		}
	}
}

func TestEventsAndProbePredicatesCannotChangeEvidence(t *testing.T) {
	t.Parallel()
	d := devices(1)[0]
	fresh := func() attributedSession {
		return attributedSession{capture.Capture{Outputs: []capture.Output{{Command: "show clients", RecordedAt: t0, Raw: "verified", RecordedPrompts: &capture.Prompts{Before: "original"}}}}}
	}
	mutate := func(c capture.Capture) {
		c.Outputs[0].Raw = "fake"
		c.Outputs[0].RecordedPrompts.Before = "fake"
	}
	check := func(c capture.Capture) {
		if c.Outputs[0].Raw != "verified" || c.Outputs[0].RecordedPrompts.Before != "original" {
			t.Error("observer changed evidence")
		}
	}
	c, err := ops.RunProbes(t.Context(), fresh(), d, []ops.ProbeStage{
		{Commands: []string{"show clients"}},
		{When: func(c capture.Capture) bool { mutate(c); return false }},
	})
	if err != nil {
		t.Fatal(err)
	}
	check(c)
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: fresh(), Snapshots: st,
		Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute},
		Events: batch.Events[capture.Capture]{Finished: func(r batch.Result[capture.Capture]) { mutate(r.Value) }},
	})
	if err != nil || len(got.Captures) != 1 {
		t.Fatal(err)
	}
	check(got.Captures[0])
	if _, err := environment.ReceiptMembers(got.Receipts, got.Captures); err != nil {
		t.Fatal(err)
	}
}

type failedMerge struct{ ops.Snapshots }

func (failedMerge) MergeReport(context.Context, capture.Capture) (capture.Capture, cache.MergeReport, error) {
	return capture.Capture{}, nil, errors.New("disk unavailable")
}

func TestCaptureHookAndStorageAndCloseFailure(t *testing.T) {
	t.Parallel()
	dial, _ := lab(1)
	dial.CloseErr = failure.New(failure.CodeClosed, "close")
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var rc cache.Receipt
	r, err := ops.Collect(t.Context(), ops.CollectRequest{
		Devices: devices(1), Probes: probes, Dimensions: []evidence.Dimension{"clients"}, Snapshots: failedMerge{st}, Dialer: dial,
		OnCapture: func(context.Context, device.Device, capture.Capture) error {
			return failure.New(failure.CodeInvalid, "projection")
		},
		OnReceipt: func(r cache.Receipt) { rc = r },
	})
	if err != nil || len(r.Results) != 1 {
		t.Fatal(err)
	}
	if rc.Failure != failure.CodeInvalid || rc.CloseFailure != failure.CodeClosed || rc.StorageFailure != failure.CodeStorage || rc.Stored {
		t.Fatalf("failure masked: %+v", rc)
	}
	for _, code := range []failure.Code{failure.CodeInvalid, failure.CodeClosed, failure.CodeStorage} {
		if !slices.Contains(r.Results[0].Codes, code) {
			t.Fatalf("missing %v", code)
		}
	}
}

func TestSkippedReceiptCannotChangeBatch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ds := devices(1)
	ds[0].Labels = map[string]string{"view": "inside"}
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := ops.Collect(ctx, ops.CollectRequest{
		Devices: ds, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: attributedSession{}, Snapshots: st,
		OnReceipt: func(r cache.Receipt) { r.Device.Labels["view"] = "other" },
	})
	if !errors.Is(err, context.Canceled) || len(got.Results) != 1 || got.Results[0].Device.Labels["view"] != "inside" {
		t.Fatalf("cancelled result rewritten: %+v %v", got, err)
	}
}

func TestBatchPreservesSupersededLiveObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := devices(1)[0]
	d.Platform = "example"
	st, err := snapshot.OpenDevice(t.TempDir(), d)
	if err != nil {
		t.Fatal(err)
	}
	winning := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "show clients", Raw: "winner", RecordedAt: t0.Add(time.Second)}}}
	if err := st.Save(ctx, winning); err != nil {
		t.Fatal(err)
	}
	attempt := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "show clients", Raw: "delayed", RecordedAt: t0}}}
	result, err := ops.Refresh(ctx, ops.RefreshRequest{
		Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Dialer: attributedSession{response: attempt}, Snapshots: st, Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute},
	})
	if err != nil || len(result.Receipts) != 1 {
		t.Fatal(err)
	}
	r := result.Receipts[0]
	if r.Stored || r.BatchStored || len(r.Snapshot) != 1 || r.Snapshot[0].Outcome != cache.MergeSuperseded {
		t.Fatalf("false storage claim %+v", r)
	}
	members, err := environment.ReceiptMembers(result.Receipts, result.Captures)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := environment.Publish(ctx, root, "lab", environment.Collection{ID: "delayed", Module: "sample", Devices: members}); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	m, err := environment.LoadMember(ctx, path, "delayed", r.DeviceKey())
	if err != nil || m.Receipt.Stored || !m.Receipt.BatchStored || members[0].Receipt.BatchStored || m.Capture.Outputs[0].Raw != attempt.Outputs[0].Raw || m.Capture.Outputs[0].CollectionID == "" || !m.Capture.Outputs[0].SameObservation(result.Captures[0].Outputs[0]) {
		t.Fatalf("batch claim or evidence lost: %v", err)
	}
	got, ok, err := st.Load(ctx, d.Mgmt)
	if err != nil || !ok || !got.Outputs[0].SameObservation(winning.Outputs[0]) {
		t.Fatalf("current snapshot changed: %v", err)
	}
}
