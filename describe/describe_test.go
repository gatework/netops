package describe_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/describe"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/neighbor"
)

func TestNeighborDrift(t *testing.T) {
	t.Parallel()
	profile := describe.Profile{Platform: "lab", Syntax: describe.Syntax{Enter: "start", Leave: "done", Interface: "port ", Exit: "back", Set: "label ", Clear: "clear"}}
	before := describe.Model{Platform: profile.Platform, Syntax: profile.Syntax, Ports: map[string]describe.Port{"p1": {Name: "P1"}}, Neighbors: []neighbor.Neighbor{
		{LocalPort: "P1", System: "peer", Port: "p2", Protocol: neighbor.LLDP, ChassisID: "box"},
		{LocalPort: "P3", System: "other", Port: "p4", Protocol: neighbor.LLDP},
	}}
	a, err := (describe.Policy{}).Audit(before)
	if err != nil {
		t.Fatal(err)
	}
	ch, ok := a.Change()
	if !ok || len(ch.Items) != 1 || len(a.Unverified()) != 1 {
		t.Fatalf("audit: %+v", a)
	}
	codec, err := change.NewCodec(describe.Fingerprint, describe.Decoder(func(string) (describe.Profile, error) { return profile, nil }))
	if err != nil {
		t.Fatal(err)
	}
	dev := device.Device{Platform: "lab", ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}
	plan, err := codec.NewPlan(change.Meta{ID: "test", Created: time.Now()}, dev, before, ch)
	if err != nil {
		t.Fatal(err)
	}
	env, err := plan.Envelope()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = codec.Decode(wire)
	if err != nil {
		t.Fatal(err)
	}
	shuffled := before
	shuffled.Neighbors = slices.Clone(before.Neighbors)
	slices.Reverse(shuffled.Neighbors)
	if got, err := plan.Precheck(shuffled); err != nil || got != change.Ready {
		t.Fatalf("shuffled: %v %v", got, err)
	}
	changed := slices.Clone(before.Neighbors)
	changed[0].System, changed[0].Port = changed[0].Port, changed[0].System
	for _, ns := range [][]neighbor.Neighbor{nil, changed, append(slices.Clone(before.Neighbors), before.Neighbors[0])} {
		live := before
		live.Neighbors = ns
		if _, err := plan.Precheck(live); !errors.Is(err, change.ErrDrifted) {
			t.Fatalf("drift missed: %v", err)
		}
		live.Ports = maps.Clone(live.Ports)
		live.Ports["p1"] = describe.Port{Name: "P1", Description: ch.Items[0].Description}
		if _, err := plan.Verify(before, live); !errors.Is(err, change.ErrUnverified) {
			t.Fatalf("topology changed during apply: %v", err)
		}
	}
}

func TestUntrustedPortCannotProduceRollback(t *testing.T) {
	t.Parallel()
	p := describe.Profile{Platform: "lab", Syntax: describe.Syntax{Enter: "edit", Leave: "end", Interface: "port ", Exit: "exit", Set: "label ", Clear: "unset"}}
	ch := p.Change(describe.Item{Interface: "P1", Description: "uplink"})
	for _, port := range []describe.Port{{Name: "P2"}, {Name: "P1", Description: "x; reset"}, {Name: "P1", Description: "x\nreset"}} {
		m := describe.Model{Platform: p.Platform, Syntax: p.Syntax, Ports: map[string]describe.Port{"p1": port}, Neighbors: []neighbor.Neighbor{{LocalPort: "P1", Port: "P2", System: "peer"}}}
		if _, err := ch.Render(m); !errors.Is(err, describe.ErrInvalid) {
			t.Errorf("unsafe rollback accepted: %v", err)
		}
		a, err := (describe.Policy{}).Audit(m)
		if err != nil || len(a.Unverified()) != 1 {
			t.Fatalf("invalid port verified: %v %v", a, err)
		}
		if _, ok := a.Change(); ok {
			t.Fatal("unsafe change proposed")
		}
	}
}
