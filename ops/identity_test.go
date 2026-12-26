package ops_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/config"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/ops"
	"github.com/gatework/netops/store/snapshot"
)

type attributedSession struct{ response capture.Capture }

func (s attributedSession) Collect(context.Context, []string) (capture.Capture, error) {
	return s.response, nil
}
func (s attributedSession) CanConnect(context.Context, device.Device) bool { return true }
func (s attributedSession) Open(ctx context.Context, _ device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	return fn(ctx, s), nil
}

func TestIdentityConflictDiscardsCurrentAndFallback(t *testing.T) {
	t.Parallel()
	dev := devices(1)[0]
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := capture.Capture{Host: dev.Mgmt, DeviceKey: cache.DeviceKey(dev, ""), Outputs: []capture.Output{{Command: "show clients", Raw: "older", RecordedAt: t0.Add(-time.Hour)}}}
	if err := st.Save(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	for _, c := range []capture.Capture{{Host: netip.MustParseAddr("192.0.2.200")}, {DeviceKey: cache.DeviceKey(dev, "other")}} {
		c.Outputs = []capture.Output{{Command: "show clients", Raw: "foreign", RecordedAt: t0}}
		d := attributedSession{c}
		v, e := ops.RunProbes(t.Context(), d, dev, []ops.ProbeStage{{Commands: []string{"show clients"}}})
		if !v.Empty() || failure.Primary(e) != failure.CodeProtocol {
			t.Fatal("unexpected probe result", v, e)
		}
		r, e := ops.Refresh(t.Context(), ops.RefreshRequest{Devices: []device.Device{dev}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: d, Snapshots: st, RequireIdentity: true, Now: func() time.Time { return t0 }, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Minute}, OnCapture: func(context.Context, device.Device, capture.Capture) error {
			t.Error("foreign capture reached hook")
			return nil
		}})
		if len(r.Captures) != 0 || len(r.Receipts) != 1 || r.Receipts[0].Failure != failure.CodeProtocol {
			t.Fatalf("foreign or fallback evidence: %+v %v", r, e)
		}
		got, ok, err := st.Load(t.Context(), dev.Mgmt)
		if err != nil || !ok || got.Outputs[0].Raw != "older" {
			t.Fatal("polluted snapshot")
		}
	}
}

func TestCompareMasksEnclosingBlocks(t *testing.T) {
	t.Parallel()
	d := config.Dialect{Sensitive: []*regexp.Regexp{regexp.MustCompile("password (.+)")}}
	c, err := ops.Compare(t.Context(), "password PRIVATE_MARKER\n old\n", "password PRIVATE_MARKER\n new\n", "one", "two", d)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c)
	if err != nil || len(c.Changes) == 0 || len(c.Changes[0].Path) == 0 || strings.Contains(string(b), "PRIVATE_MARKER") {
		t.Fatal("unmasked path or invalid comparison")
	}
}

func BenchmarkSnapshotRoundTrip(b *testing.B) {
	st, err := snapshot.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	dev := devices(1)[0]
	c := capture.Capture{Host: dev.Mgmt, DeviceKey: cache.DeviceKey(dev, ""), Outputs: []capture.Output{{Command: "show clients", Raw: strings.Repeat("line\n", 4096), RecordedAt: t0}}}
	b.ReportAllocs()
	for b.Loop() {
		if err := st.Save(b.Context(), c); err != nil {
			b.Fatal(err)
		}
		if _, ok, err := st.Load(b.Context(), dev.Mgmt); err != nil || !ok {
			b.Fatal("load", err)
		}
	}
}

type unverifiedConfig struct{ attributedSession }

func (s unverifiedConfig) ConfigCapture(context.Context) (string, capture.Capture, error) {
	return "claimed complete", s.response, nil
}

func TestConfigCaptureRejectsIncompleteEvidence(t *testing.T) {
	t.Parallel()
	ok := capture.Output{Command: "config", RecordedAt: t0, Raw: "verified"}
	for _, outputs := range [][]capture.Output{
		nil,
		{{Command: "config", RecordedAt: t0}},
		{ok, {Command: "part", Raw: "partial"}},
		{ok, {Command: "part", RecordedAt: t0, Failure: failure.CodeRejected}},
	} {
		s := unverifiedConfig{attributedSession{capture.Capture{Outputs: outputs}}}
		text, raw, err := ops.CaptureConfig(t.Context(), s)
		if text != "" || failure.Primary(err) != failure.CodeIncomplete || len(raw.Outputs) != len(outputs) {
			t.Fatal("partial configuration accepted or evidence lost")
		}
	}
}

func TestCollectionHookCannotRewriteEvidence(t *testing.T) {
	t.Parallel()
	d := devices(1)[0]
	d.Labels = map[string]string{"view": "lab"}
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dial := attributedSession{capture.Capture{Outputs: []capture.Output{{Command: "show clients", Raw: "original", RecordedAt: t0}}}}
	seen := false
	rep, err := ops.Collect(t.Context(), ops.CollectRequest{
		Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: dial, Snapshots: st,
		OnCapture: func(_ context.Context, who device.Device, c capture.Capture) error {
			seen = true
			who.Labels["view"] = "other"
			c.Outputs[0].Raw = "altered"
			return nil
		},
	})
	if err != nil || rep.Failed() || !seen {
		t.Fatal("collection failed", err)
	}
	c, ok, err := st.Load(t.Context(), d.Mgmt)
	if err != nil || !ok || len(c.Outputs) != 1 || c.Outputs[0].Raw != "original" || c.DeviceKey != cache.DeviceKey(d, "lab") || d.Labels["view"] != "lab" {
		t.Fatal("hook changed persisted evidence", err)
	}
}
