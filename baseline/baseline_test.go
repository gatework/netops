package baseline_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/baseline"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/drift"
	"github.com/gatework/netops/v2/parse"
)

const profile = `
default:
  settings:
    ntp.servers: {values: [192.0.2.1]}
  rules:
    - id: no-telnet
      title: telnet disabled
      forbid: ['^telnet server enable']
    - id: iface-desc
      title: interfaces described
      section: ['^interface ']
      require: ['^description ']
roles:
  leaf:
    settings:
      ntp.servers: {values: [192.0.2.9], exclusive: true}
`

func TestProfile(t *testing.T) {
	t.Parallel()
	p, err := baseline.Decode([]byte(profile))
	if err != nil {
		t.Fatal(err)
	}
	leaf := device.Device{ID: "l1", Mgmt: netip.MustParseAddr("192.0.2.10"), Role: "leaf"}
	r, err := p.Resolve(leaf)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Settings()["ntp.servers"]; !got.Exclusive || got.Values[0] != "192.0.2.9" {
		t.Errorf("role layer not applied: %+v", got)
	}
	doc, _ := config.Parse(t.Context(), "telnet server enable\ninterface Eth1\n shutdown\ninterface Eth2\n description up\n", config.Dialect{}, parse.Limits{})
	vs := r.CheckConfig(doc)
	if len(vs) != 2 || vs[0].Rule != "iface-desc" || vs[0].Kind != drift.KindMissing || vs[1].Kind != drift.KindUnexpected {
		t.Errorf("violations %+v", vs)
	}
	if _, err := baseline.Decode([]byte("default:\n  rules:\n    - id: x\n      forbid: ['(']\n")); err == nil {
		t.Error("bad pattern accepted")
	}
}

func ExampleDerive() {
	l := baseline.Derive(map[string]map[string][]string{
		"sw1": {"ntp.servers": {"192.0.2.1"}},
		"sw2": {"ntp.servers": {"192.0.2.1"}},
		"sw3": {"ntp.servers": {"198.51.100.7"}},
	}, 0.6)
	fmt.Println(l.Settings["ntp.servers"].Values)
	// Output: [192.0.2.1]
}

func TestProfileRoundTrip(t *testing.T) {
	t.Parallel()
	p, err := baseline.Decode([]byte(profile))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var q baseline.Profile
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	doc, err := config.Parse(t.Context(), "telnet server enable\\n", config.Dialect{}, parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := q.Resolve(device.Device{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.CheckConfig(doc)) != 1 {
		t.Error("lost compiled rules")
	}
	if _, err := (baseline.Profile{}).Resolve(device.Device{}); err == nil {
		t.Error("uncompiled profile accepted")
	}
	if _, err := baseline.Decode([]byte(profile + "\\n---\\n{}")); err == nil {
		t.Fatal("accepted multiple profiles")
	}
}
