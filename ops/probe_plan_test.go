package ops_test

import (
	"context"
	"testing"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

type dependentPlan struct {
	commands []string
	mutate   func(*dependentPlan, *capture.Capture)
}

func (p *dependentPlan) ProbeCommands(device.Device, []evidence.Dimension) []string {
	return p.commands
}
func (p *dependentPlan) RunPlan(ctx context.Context, s ops.Session, d device.Device, commands []string) (capture.Capture, error) {
	p.commands = append(p.commands, "dependent")
	c, err := ops.RunProbes(ctx, s, d, []ops.ProbeStage{{Commands: commands}, {Commands: []string{"dependent"}}})
	commands[0] = "changed"
	if p.mutate != nil {
		p.mutate(p, &c)
	}
	return c, err
}

func TestPlannedProbesPreservePhysicalReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*dependentPlan, *capture.Capture)
		count  int
	}{
		{"valid", nil, 2},
		{"replaced static", func(p *dependentPlan, _ *capture.Capture) { p.commands[0] = "changed" }, 0},
		{"wrong key", func(_ *dependentPlan, c *capture.Capture) { c.DeviceKey = "different" }, 0},
		{"extra", func(_ *dependentPlan, c *capture.Capture) {
			c.Outputs = append(c.Outputs, capture.Output{Command: "other"})
		}, 2},
		{"duplicate", func(_ *dependentPlan, c *capture.Capture) { c.Outputs = append(c.Outputs, c.Outputs[0]) }, 1},
		{"unbound match", func(_ *dependentPlan, c *capture.Capture) { c.Outputs[0].CollectionID = "" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := devices(1)[0]
			d.Platform = "switch"
			st, err := snapshot.OpenDevice(t.TempDir(), d)
			if err != nil {
				t.Fatal(err)
			}
			peer := &identityPeer{identity: cache.IdentityMatched, now: t0}
			p := &dependentPlan{commands: []string{"static"}, mutate: tc.mutate}
			b, err := budget.New(budget.Limits{Device: 16})
			if err != nil {
				t.Fatal(err)
			}
			var got capture.Capture
			var rc cache.Receipt
			_, err = ops.Collect(budget.WithContext(t.Context(), b), ops.CollectRequest{
				Devices: []device.Device{d}, Dialer: peer, Probes: p, Dimensions: []evidence.Dimension{"routes"}, Snapshots: st,
				OnCapture: func(_ context.Context, _ device.Device, c capture.Capture) error { got = c; return nil },
				OnReceipt: func(r cache.Receipt) { rc = r },
			})
			if len(got.Outputs) != tc.count || b.Remaining(d.Mgmt) != 0 || peer.calls != 2 {
				t.Fatalf("count=%d budget=%d calls=%d err=%v", len(got.Outputs), b.Remaining(d.Mgmt), peer.calls, err)
			}
			if tc.mutate != nil {
				if rc.Failure != failure.CodeProtocol {
					t.Errorf("failure=%s", rc.Failure)
				}
				return
			}
			if err != nil || rc.Failure != "" || rc.Identity != cache.IdentityMatched || len(rc.Dimensions) != 1 || len(rc.Dimensions[0].Commands) != 2 ||
				got.Outputs[0].CollectionID == got.Outputs[1].CollectionID || got.Outputs[1].CollectionID != rc.Dimensions[0].Commands[1].CollectionID {
				t.Fatalf("lost dependent proof: %+v err=%v", rc, err)
			}
		})
	}
}

type configPeer struct {
	*identityPeer
	reply capture.Capture
}

func (s *configPeer) ConfigCapture(context.Context) (string, capture.Capture, error) {
	return "config", s.reply, nil
}

func TestCaptureConfigBindsOneGuardedExchange(t *testing.T) {
	t.Parallel()
	d := devices(1)[0]
	p := &configPeer{identityPeer: &identityPeer{identity: cache.IdentityMatched}}
	for _, status := range []cache.IdentityStatus{"", cache.IdentityUnavailable, cache.IdentityMismatch} {
		p.reply.Outputs = append(p.reply.Outputs, capture.Output{Command: "guard", RecordedAt: t0, Raw: "ok", Identity: status})
	}
	text, got, err := ops.CaptureConfigFor(t.Context(), d, p)
	if err != nil || text == "" || len(got.Outputs) != 3 || got.Host != d.Mgmt || got.Outputs[0].Identity != cache.IdentityMatched ||
		got.Outputs[1].Identity != cache.IdentityUnavailable || got.Outputs[2].Identity != cache.IdentityMismatch ||
		got.Outputs[0].CollectionID == "" || got.Outputs[0].CollectionID != got.Outputs[2].CollectionID || p.reply.Outputs[0].CollectionID != "" {
		t.Fatalf("unexpected config proof: count=%d err=%v", len(got.Outputs), err)
	}
	b, err := budget.New(budget.Limits{Device: 3})
	if err != nil {
		t.Fatal(err)
	}
	text, got, err = ops.CaptureConfigFor(budget.WithContext(t.Context(), b), d, p)
	if text != "" || failure.Primary(err) != failure.CodeLimit || len(got.Outputs) != 1 {
		t.Fatalf("budget ignored: count=%d err=%v", len(got.Outputs), err)
	}
	p.reply.DeviceKey = "other"
	text, got, err = ops.CaptureConfigFor(t.Context(), d, p)
	if text != "" || failure.Primary(err) != failure.CodeProtocol || !got.Empty() {
		t.Fatalf("wrong member accepted: %v", err)
	}
}
