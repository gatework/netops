package ops_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

type attributedSession struct{ response capture.Capture }

func (s attributedSession) Collect(context.Context, []string, *budget.Budget) (capture.Capture, error) {
	return s.response, nil
}
func (s attributedSession) CheckCredentials(context.Context, device.Device) error { return nil }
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

func TestUnrequestedOutputNeverReachesSnapshot(t *testing.T) {
	d := devices(1)[0]
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := attributedSession{capture.Capture{Outputs: []capture.Output{{Command: "show clients", Raw: "expected", RecordedAt: t0}, {Command: "unrequested", Raw: "private", RecordedAt: t0}}}}
	seen := false
	rep, err := ops.Collect(t.Context(), ops.CollectRequest{Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: s, Snapshots: st,
		OnCapture: func(_ context.Context, _ device.Device, c capture.Capture) error {
			seen = true
			if len(c.Outputs) != 1 || c.Outputs[0].Command != "show clients" {
				t.Error("unexpected response reached callback")
			}
			return nil
		}})
	if err != nil || !seen || !rep.Failed() {
		t.Fatal("missing partial failure", err)
	}
	c, ok, err := st.Load(t.Context(), d.Mgmt)
	if err != nil || !ok || len(c.Outputs) != 1 || c.Outputs[0].Raw != "expected" {
		t.Fatal("unexpected response persisted")
	}
}

type mutatingSession struct{}

func (mutatingSession) Collect(_ context.Context, commands []string, _ *budget.Budget) (capture.Capture, error) {
	commands[0] = "injected"
	return capture.Capture{Outputs: []capture.Output{{Command: "injected"}}}, context.Canceled
}

func TestProbeCommandOwnership(t *testing.T) {
	c, err := ops.RunProbes(t.Context(), mutatingSession{}, devices(1)[0], []ops.ProbeStage{{Commands: []string{"show clients"}}})
	if !c.Empty() || failure.Primary(err) != failure.CodeProtocol || !failure.Cancelled(err) {
		t.Fatal("probe admitted an unrequested response or lost cancellation", err)
	}
}

type optionalPlan struct{ ops.Probes }

func (optionalPlan) OptionalCommands(device.Device) []string {
	return []string{"", "show clients", "show peers", "show peers"}
}

type supplementalSession struct {
	attributedSession
	badHost bool
}

func (s supplementalSession) Open(ctx context.Context, _ device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	return fn(ctx, s), nil
}

func (s supplementalSession) Collect(_ context.Context, commands []string, _ *budget.Budget) (capture.Capture, error) {
	switch {
	case slices.Equal(commands, []string{"show clients"}):
		return capture.Capture{Outputs: []capture.Output{{Command: commands[0], RecordedAt: t0}}}, nil
	case slices.Equal(commands, []string{"show peers"}):
		c := capture.Capture{Outputs: []capture.Output{{Command: commands[0], Failure: failure.CodeRejected, RecordedAt: t0}}}
		if s.badHost {
			c.Host = netip.MustParseAddr("192.0.2.222")
		}
		return c, failure.New(failure.CodeRejected, "peer")
	}
	return capture.Capture{}, failure.New(failure.CodeProtocol, "wrong_request")
}

func TestOptionalCommandsAreSeparatelyBound(t *testing.T) {
	for _, bad := range []bool{true, false} {
		st, err := snapshot.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		rep, err := ops.Collect(t.Context(), ops.CollectRequest{Devices: devices(1), Probes: optionalPlan{probes},
			Dimensions: []evidence.Dimension{"clients"}, Snapshots: st, Dialer: supplementalSession{badHost: bad}})
		if err != nil || rep.Failed() != bad || len(rep.Results) != 1 {
			t.Fatal("unexpected outcome", bad, err)
		}
		out := rep.Results[0].Value
		if _, ok := out.Output("show clients"); !ok {
			t.Fatal("lost required evidence")
		}
		if o, ok := out.Output("show peers"); ok == bad || ok && o.Failure != failure.CodeRejected {
			t.Fatal("unverified optional result")
		}
	}
}
